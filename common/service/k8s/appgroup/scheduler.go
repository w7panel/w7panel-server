package appgroup

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strconv"
	"time"

	addon "github.com/w7panel/w7panel/k8s/pkg/apis/addon/v1alpha1"
	api "github.com/w7panel/w7panel/k8s/pkg/apis/appgroup/v1alpha1"
	bootstrap "github.com/w7panel/w7panel/k8s/pkg/apis/bootstrapinstallation/v1alpha1"
	install "github.com/w7panel/w7panel/k8s/pkg/apis/zpkinstall/v1alpha1"
	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	apiequality "k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	corev1helpers "k8s.io/component-helpers/scheduling/corev1"
	"k8s.io/component-helpers/scheduling/corev1/nodeaffinity"
	"k8s.io/klog/v2"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
)

const desiredReplicasAnnotation = "w7panel.com/desired-replicas"

// HasSchedulingAnnotations 判断当前层是否指定了归属或显式跳过归组。
func HasSchedulingAnnotations(a map[string]string) bool {
	return a[api.GroupNameKey] != "" || a[api.SkipAppGroupScheduling] == "true" || a["meta.helm.sh/release-name"] != ""
}

// ApplicationMetadata 供准入只解码应用自身和模板的元数据，与完整对象共用归属规则。
type ApplicationMetadata struct {
	metav1.PartialObjectMetadata
	Spec struct {
		Template metav1.PartialObjectMetadata `json:"template"`
	} `json:"spec"`
}

// 应用列表用工作负载顶层标签归组。Pod、安装任务和附属资源上的同名标签不授予调度归属。
func applicationGroupLabel(obj metav1.Object) string {
	switch v := obj.(type) {
	case *appsv1.Deployment, *appsv1.StatefulSet, *appsv1.DaemonSet, *ApplicationMetadata:
	case *K8sResourceEvent:
		if v.Kind != "Deployment" && v.Kind != "StatefulSet" && v.Kind != "DaemonSet" {
			return ""
		}
	case *unstructured.Unstructured:
		switch v.GetKind() {
		case "Deployment", "StatefulSet", "DaemonSet":
		default:
			return ""
		}
	default:
		return ""
	}
	return obj.GetLabels()[api.GroupNameKey]
}

// SchedulingAnnotations 优先使用工作负载自身的归属，缺省时再看 Job 和 Pod 模板。
func SchedulingAnnotations(obj metav1.Object) map[string]string {
	annotations := obj.GetAnnotations()
	if HasSchedulingAnnotations(annotations) || applicationGroupLabel(obj) != "" {
		return annotations
	}
	switch v := obj.(type) {
	case *ApplicationMetadata:
		return v.Spec.Template.Annotations
	case *appsv1.Deployment:
		return v.Spec.Template.Annotations
	case *appsv1.StatefulSet:
		return v.Spec.Template.Annotations
	case *appsv1.DaemonSet:
		return v.Spec.Template.Annotations
	case *batchv1.Job:
		return v.Spec.Template.Annotations
	case *batchv1.CronJob:
		job := &v.Spec.JobTemplate
		if HasSchedulingAnnotations(job.Annotations) {
			return job.Annotations
		}
		return job.Spec.Template.Annotations
	case *unstructured.Unstructured:
		// 安装停启使用动态对象，与调度器读取相同的模板。
		switch v.GetKind() {
		case "CronJob":
			job, _, _ := unstructured.NestedStringMap(v.Object, "spec", "jobTemplate", "metadata", "annotations")
			if HasSchedulingAnnotations(job) {
				return job
			}
			template, _, _ := unstructured.NestedStringMap(v.Object, "spec", "jobTemplate", "spec", "template", "metadata", "annotations")
			return template
		case "Deployment", "StatefulSet", "DaemonSet", "Job":
			template, _, _ := unstructured.NestedStringMap(v.Object, "spec", "template", "metadata", "annotations")
			return template
		}
	}
	return annotations
}

// SchedulingGroupName 仅在发布和资源同空间时按 Helm 发布名匹配。
func SchedulingGroupName(namespace string, obj metav1.Object) string {
	annotations := SchedulingAnnotations(obj)
	if name := annotations[api.GroupNameKey]; name != "" {
		return name
	}
	release := annotations["meta.helm.sh/release-name"]
	if annotations[api.SkipAppGroupScheduling] == "true" {
		return ""
	}
	if release == "" {
		return applicationGroupLabel(obj)
	}
	if owner := annotations["meta.helm.sh/release-namespace"]; owner != "" && owner != namespace {
		return ""
	}
	if groupName := obj.GetLabels()[api.GroupNameKey]; groupName != "" {
		return groupName
	}
	return api.ClusterName(namespace, release)
}

func schedulingObjectGroup(obj client.Object) string {
	switch obj.(type) {
	case *appsv1.Deployment, *appsv1.StatefulSet, *appsv1.DaemonSet, *batchv1.Job, *batchv1.CronJob, *corev1.Pod:
		return SchedulingGroupName(obj.GetNamespace(), obj)
	default:
		// 附属资源仍按显式绑定管理，不能因发布同名而扩大清理范围。
		return obj.GetAnnotations()[api.GroupNameKey]
	}
}

type groupedResource struct {
	object               client.Object
	kind, apiVersion     string
	template             corev1.PodTemplateSpec
	desired, admitted    int32
	desiredSuspend       bool
	invalid              bool
	nodes, admittedNodes []string
	phase                string
}

type Reconciler struct {
	client.Client
	liveReader client.Reader
}

// 历史 Pod 可能没有分组注解，也可能还留着旧组名。按已关联的 UID 从 informer 索引反查，
// 退出时也能触发系统盘和 DaemonSet 节点名额回收，无需轮询所有分组。
const schedulingPodUIDIndex = "status.scheduling.podUID"

func schedulingPodUIDs(obj client.Object) []string {
	group := obj.(*api.AppGroup)
	if group.Status.Scheduling == nil || !QuotaEnabled(group) {
		return nil
	}
	var ids []string
	for _, item := range group.Status.Scheduling.Items {
		if item.Kind == "Pod" && item.UID != "" {
			ids = append(ids, item.UID)
		}
	}
	return ids
}

func groupsForLegacyPod(ctx context.Context, cache client.Reader, pod *corev1.Pod) []reconcile.Request {
	if pod.UID == "" {
		return nil
	}
	groups := &api.AppGroupList{}
	if err := cache.List(ctx, groups, client.MatchingFields{schedulingPodUIDIndex: string(pod.UID)}); err != nil {
		return nil
	}
	var requests []reconcile.Request
	for i := range groups.Items {
		group := &groups.Items[i]
		if group.CheckNamespace(pod.Namespace) == nil {
			requests = append(requests, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(group)})
		}
	}
	return requests
}

// SetupScheduler registers the AppGroup scheduling controller and its resource watches.
func SetupScheduler(mgr ctrl.Manager) error {
	if err := api.AddToScheme(mgr.GetScheme()); err != nil {
		return err
	}
	if err := mgr.GetFieldIndexer().IndexField(context.Background(), &api.AppGroup{}, schedulingPodUIDIndex, schedulingPodUIDs); err != nil {
		return err
	}
	r := &Reconciler{Client: mgr.GetClient(), liveReader: mgr.GetAPIReader()}
	toGroup := handler.EnqueueRequestsFromMapFunc(func(ctx context.Context, object client.Object) []reconcile.Request {
		switch record := object.(type) {
		case *install.Install:
			key := InstallationGroupKey(record.Namespace, record.Spec.ReleaseName, record.Status.AppGroup)
			return []reconcile.Request{{NamespacedName: key}}
		case *bootstrap.BootstrapInstall:
			key := InstallationGroupKey(record.Spec.Target.Namespace, record.Spec.Target.ReleaseName, record.Status.AppGroup)
			return []reconcile.Request{{NamespacedName: key}}
		}
		if pod, ok := object.(*corev1.Pod); ok && metav1.GetControllerOfNoCopy(pod) != nil {
			if requests := groupsForLegacyPod(ctx, mgr.GetCache(), pod); len(requests) > 0 {
				return requests
			}
		}
		name := schedulingObjectGroup(object)
		if name == "" {
			return nil
		}
		key := client.ObjectKey{Name: name}
		if _, pod := object.(*corev1.Pod); pod {
			// 这里只读调度器已有的 informer。无配额组不因 Pod 状态变化扫描所有资源。
			group := &api.AppGroup{}
			if err := r.Get(ctx, key, group); apierrors.IsNotFound(err) || err == nil && !QuotaEnabled(group) {
				return nil
			}
		}
		return []reconcile.Request{{NamespacedName: key}}
	})
	return ctrl.NewControllerManagedBy(mgr).
		For(&api.AppGroup{}).
		Watches(&install.Install{}, toGroup).
		Watches(&bootstrap.BootstrapInstall{}, toGroup).
		Watches(&api.Workload{}, toGroup).
		Watches(&batchv1.Job{}, toGroup).
		Watches(&batchv1.CronJob{}, toGroup).
		Watches(&appsv1.Deployment{}, toGroup).
		Watches(&appsv1.StatefulSet{}, toGroup).
		Watches(&appsv1.DaemonSet{}, toGroup).
		Watches(&corev1.Service{}, toGroup).
		Watches(&networkingv1.Ingress{}, toGroup).
		Watches(&corev1.ConfigMap{}, toGroup).
		Watches(&corev1.Secret{}, toGroup).
		Watches(&corev1.PersistentVolumeClaim{}, toGroup).
		Watches(&corev1.Pod{}, toGroup).
		Watches(&corev1.Node{}, handler.EnqueueRequestsFromMapFunc(r.groupsForNode), builder.WithPredicates(predicate.Funcs{UpdateFunc: daemonNodeChanged})).
		Complete(r)
}

// 过滤心跳、容量及镜像列表等不影响选点的节点更新。
func daemonNodeChanged(e event.UpdateEvent) bool {
	old, current := e.ObjectOld.(*corev1.Node), e.ObjectNew.(*corev1.Node)
	return nodeReady(old) != nodeReady(current) || old.Spec.Unschedulable != current.Spec.Unschedulable ||
		!maps.Equal(old.Labels, current.Labels) || !apiequality.Semantic.DeepEqual(old.Spec.Taints, current.Spec.Taints)
}

func (r *Reconciler) groupsForNode(ctx context.Context, _ client.Object) []reconcile.Request {
	groups := &api.AppGroupList{}
	if err := r.List(ctx, groups); err != nil {
		return nil
	}
	requests := make([]reconcile.Request, 0, len(groups.Items))
	for _, group := range groups.Items {
		// A new DaemonSet already enqueues its group through its own watch.
		status := group.Status.Scheduling
		if QuotaEnabled(&group) && status != nil && slices.ContainsFunc(status.Items, func(item api.AppGroupItem) bool {
			return item.Kind == "DaemonSet"
		}) {
			requests = append(requests, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(&group)})
		}
	}
	return requests
}

// QuotaEnabled 只看已勾选的资源。关闭排队仍需核算用量并限制 Pod。
func QuotaEnabled(group *api.AppGroup) bool {
	return len(group.Spec.SchedulingPolicy().ResourceLimits.CoveredResources) > 0
}

// QueueingEnabled 仅决定新任务在额度不足时能否等待。
func QueueingEnabled(group *api.AppGroup) bool {
	return QuotaEnabled(group) && group.Spec.SchedulingPolicy().QueueingStrategy != "Disabled"
}

func (r *Reconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	group := &api.AppGroup{}
	if err := r.Get(ctx, req.NamespacedName, group); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	storedKey := client.ObjectKeyFromObject(group)
	group = group.LogicalCopy()
	if group.Namespace == "" {
		return ctrl.Result{}, nil
	}
	if storedKey != client.ObjectKeyFromObject(group.ClusterCopy()) {
		return ctrl.Result{}, fmt.Errorf("inconsistent AppGroup name on %s", storedKey.Name)
	}
	// Only the application controller finalizes the group after both cleanups.
	if group.DeletionTimestamp != nil {
		return ctrl.Result{}, nil
	}
	resources, err := grouped(ctx, r.Client, group, false)
	if err != nil {
		return ctrl.Result{}, err
	}
	// An application with no scheduling configuration or bindings needs no Workload.
	if len(resources) == 0 && group.Spec.Scheduling == nil && group.Status.Scheduling == nil {
		return ctrl.Result{}, nil
	}
	if group.Status.Scheduling == nil {
		group.Status.Scheduling = &api.SchedulingStatus{}
	}
	if !slices.Contains(group.Finalizers, api.Finalizer) {
		base := group.DeepCopy()
		group.Finalizers = append(group.Finalizers, api.Finalizer)
		stored := group.ClusterCopy()
		if err := r.Patch(ctx, stored, client.MergeFromWithOptions(base.ClusterCopy(), client.MergeFromWithOptimisticLock{})); err != nil {
			return ctrl.Result{}, err
		}
		group.ResourceVersion = stored.ResourceVersion
	}

	if r.liveReader != nil {
		changed, err := r.repairLegacyResume(ctx, group, resources)
		if err != nil {
			return ctrl.Result{}, err
		}
		if changed {
			return ctrl.Result{RequeueAfter: time.Second}, nil
		}
	}
	if err := r.prepareResources(ctx, group, resources); err != nil {
		return ctrl.Result{}, err
	}
	usage, err := collectUsage(ctx, r.Client, group, resources)
	if err != nil {
		return ctrl.Result{}, err
	}
	beforeReservations := group.Annotations[templateReservationsKey]
	usage.reservations, err = readReservations(group)
	if err != nil {
		return ctrl.Result{}, err
	}
	if err := usage.reservations.settle(group, resources); err != nil {
		return ctrl.Result{}, err
	}
	if err := r.admitResources(group, resources, usage); err != nil {
		return ctrl.Result{}, err
	}

	// 依次持久化准入结果和聚合 Workload，确认缓存可见后再调整副本或恢复 Job。
	itemsChanged, err := r.syncSchedulingStatus(ctx, group, resources, usage, beforeReservations != group.Annotations[templateReservationsKey])
	if err != nil {
		return ctrl.Result{}, err
	}
	if itemsChanged {
		return ctrl.Result{RequeueAfter: time.Second}, nil
	}
	workloadChanged, err := r.syncWorkload(ctx, storedKey, group, resources)
	if err != nil {
		return ctrl.Result{}, err
	}
	if workloadChanged {
		return ctrl.Result{RequeueAfter: time.Second}, nil
	}
	result, err := r.applySchedule(ctx, group, resources)
	// 配额随资源事件重新计算。只有未落地的预留需要在到期时唤醒调度器。
	if err == nil && result.RequeueAfter == 0 {
		for _, change := range usage.reservations {
			delay := max(time.Second, time.Until(time.Unix(change.Expires, 0)))
			if result.RequeueAfter == 0 || delay < result.RequeueAfter {
				result.RequeueAfter = delay
			}
		}
	}
	return result, err
}

// HasAssociatedResources reads the same resource kinds as cleanup. Callers
// checking whether a build queue is empty must use an uncached API reader.
func HasAssociatedResources(ctx context.Context, reader client.Reader, group *api.AppGroup) (bool, error) {
	resources, err := grouped(ctx, reader, group, true)
	return len(resources) != 0, err
}

func grouped(ctx context.Context, reader client.Reader, group *api.AppGroup, checkOnly bool) ([]*groupedResource, error) {
	lists := []struct {
		kind, apiVersion string
		list             client.ObjectList
	}{
		{"Job", "batch/v1", &batchv1.JobList{}},
		{"CronJob", "batch/v1", &batchv1.CronJobList{}},
		{"Deployment", "apps/v1", &appsv1.DeploymentList{}},
		{"StatefulSet", "apps/v1", &appsv1.StatefulSetList{}},
		{"DaemonSet", "apps/v1", &appsv1.DaemonSetList{}},
		{"Service", "v1", &corev1.ServiceList{}},
		{"Ingress", "networking.k8s.io/v1", &networkingv1.IngressList{}},
		{"ConfigMap", "v1", &corev1.ConfigMapList{}},
		{"Secret", "v1", &corev1.SecretList{}},
		{"PersistentVolumeClaim", "v1", &corev1.PersistentVolumeClaimList{}},
	}
	result := []*groupedResource{}
	for _, entry := range lists {
		if err := reader.List(ctx, entry.list, client.InNamespace(group.Namespace)); err != nil {
			return nil, err
		}
		objects, err := meta.ExtractList(entry.list)
		if err != nil {
			return nil, err
		}
		for _, value := range objects {
			object := value.(client.Object)
			if schedulingObjectGroup(object) == group.GroupName() {
				result = append(result, &groupedResource{object: object, kind: entry.kind, apiVersion: entry.apiVersion})
				if checkOnly {
					return result, nil
				}
			}
		}
	}
	sort.Slice(result, func(i, j int) bool {
		a, b := result[i].object, result[j].object
		aTime, bTime := a.GetCreationTimestamp(), b.GetCreationTimestamp()
		if aTime.Equal(&bTime) {
			if result[i].kind != result[j].kind {
				return result[i].kind < result[j].kind
			}
			return a.GetName() < b.GetName()
		}
		return aTime.Before(&bTime)
	})
	return result, nil
}

func (r *Reconciler) prepareResources(ctx context.Context, group *api.AppGroup, resources []*groupedResource) error {
	var nodes *corev1.NodeList
	previous := map[string]api.AppGroupItem{}
	for _, item := range group.Status.Scheduling.Items {
		previous[item.Kind+"/"+item.Name] = item
	}
	// 仅保留已落地的副本，未执行的准入决定每轮都按当前配置重新检查。
	for _, entry := range resources {
		uid := string(entry.object.GetUID())
		old := previous[entry.kind+"/"+entry.object.GetName()]
		if old.UID != uid {
			old = api.AppGroupItem{}
		}
		var replicas *int32
		switch object := entry.object.(type) {
		case *batchv1.Job:
			if err := entry.prepareJob(object, old, QuotaEnabled(group)); err != nil {
				return err
			}
			continue
		case *appsv1.Deployment:
			entry.template, replicas = object.Spec.Template, object.Spec.Replicas
		case *appsv1.StatefulSet:
			entry.template, replicas = object.Spec.Template, object.Spec.Replicas
		case *appsv1.DaemonSet:
			base, _, err := DaemonPlacement(object)
			if err != nil {
				return err
			}
			entry.template = base
			if object.Annotations[addon.ResumeAnnotation] != "" {
				entry.phase = "Suspended"
				continue
			}
			if !QuotaEnabled(group) {
				entry.desired = object.Status.DesiredNumberScheduled
				entry.admitted = entry.desired
				continue
			}
			if nodes == nil {
				nodes = &corev1.NodeList{}
				if err := r.List(ctx, nodes); err != nil {
					return err
				}
			}
			entry.nodes = eligibleNodes(nodes.Items, entry.template.Spec)
			entry.desired = int32(len(entry.nodes))
			// 旧决定只影响选点顺序。只有实际未退出的 Pod 由 retainDaemonNodes 保留名额。
			if len(old.AdmittedNodes) > 0 {
				preferred := slices.DeleteFunc(slices.Clone(old.AdmittedNodes), func(node string) bool { return !slices.Contains(entry.nodes, node) })
				entry.nodes = append(preferred, slices.DeleteFunc(entry.nodes, func(node string) bool { return slices.Contains(preferred, node) })...)
			}
			continue
		default:
			entry.phase = "Associated"
			continue
		}
		desired, err := desiredReplicas(replicas, entry.object.GetAnnotations(), old)
		if err != nil {
			return err
		}
		entry.desired = desired
		// 停用不参与排队，恢复后仍用原目标和当前组配额判断。
		if entry.object.GetAnnotations()[addon.ResumeAnnotation] != "" {
			entry.phase = "Suspended"
			continue
		}
		// 只有主动缩容才释放名额，下调配额不收回已有副本。
		entry.admitted = min(entry.desired, ptr.Deref(replicas, 1))
	}
	return nil
}

func desiredReplicas(current *int32, annotations map[string]string, previous api.AppGroupItem) (int32, error) {
	if raw := annotations[desiredReplicasAnnotation]; raw != "" {
		value, err := strconv.ParseInt(raw, 10, 32)
		if err != nil || value < 0 {
			return 0, fmt.Errorf("invalid %s: %q", desiredReplicasAnnotation, raw)
		}
		return int32(value), nil
	}
	if previous.UID != "" {
		return previous.DesiredReplicas, nil
	}
	return ptr.Deref(current, 1), nil
}

func eligibleNodes(nodes []corev1.Node, pod corev1.PodSpec) []string {
	names := []string{}
	required := nodeaffinity.GetRequiredNodeAffinity(&corev1.Pod{Spec: pod})
	for i := range nodes {
		node := &nodes[i]
		if pod.NodeName != "" && pod.NodeName != node.Name || node.Spec.Unschedulable || !nodeReady(node) {
			continue
		}
		matches, err := required.Match(node)
		if err != nil || !matches {
			continue
		}
		blocked := false
		for _, taint := range node.Spec.Taints {
			if (taint.Effect == corev1.TaintEffectNoSchedule || taint.Effect == corev1.TaintEffectNoExecute) && !corev1helpers.TolerationsTolerateTaint(klog.Background(), pod.Tolerations, &taint, false) {
				blocked = true
				break
			}
		}
		if !blocked {
			names = append(names, node.Name)
		}
	}
	sort.Strings(names)
	return names
}

func nodeReady(node *corev1.Node) bool {
	for _, condition := range node.Status.Conditions {
		if condition.Type == corev1.NodeReady {
			return condition.Status == corev1.ConditionTrue
		}
	}
	return false
}

func (r *Reconciler) admitResources(group *api.AppGroup, resources []*groupedResource, usage *groupUsage) error {
	policy := group.Spec.SchedulingPolicy()
	limited := QuotaEnabled(group)
	limits := policy.ResourceLimits
	blocked := usage.exceedsLimits(limits) || limited && usage.invalid
	for _, entry := range resources {
		if entry.phase != "" {
			continue
		}
		// Job 按并行数整批申请，其他工作负载可逐个放行。未限流时一次放行全部。
		_, changing := usage.reservations[entry.object.GetUID()]
		for !blocked && !changing && !(limited && entry.invalid) && entry.admitted < entry.desired {
			count := int32(1)
			if !limited || entry.kind == "Job" {
				count = entry.desired - entry.admitted
			}
			fit, err := usage.reserve(limits, entry, count)
			if err != nil {
				return err
			}
			if !fit {
				break
			}
			entry.admitted += count
		}
		// DaemonSet 每个副本对应一个节点，已有节点继续占用原来的名额。
		for _, node := range entry.nodes {
			if len(entry.admittedNodes) >= int(entry.admitted) {
				break
			}
			if !slices.Contains(entry.admittedNodes, node) {
				entry.admittedNodes = append(entry.admittedNodes, node)
			}
		}
		if entry.admitted < entry.desired {
			entry.phase = "Queued"
			if policy.QueueingStrategy == "StrictFIFO" {
				blocked = true
			}
		} else {
			entry.phase = "Admitted"
		}
	}
	return nil
}

// syncSchedulingStatus 仅在调度条目变化时要求重新读取缓存。
func (r *Reconciler) syncSchedulingStatus(ctx context.Context, group *api.AppGroup, resources []*groupedResource, current *groupUsage, reservationsChanged bool) (bool, error) {
	usage := &api.ResourceUsage{
		Allocated: maps.Clone(current.allocated),
		Remaining: corev1.ResourceList{},
		Pending:   corev1.ResourceList{},
	}
	pendingVolumes := maps.Clone(current.volumes)
	var items []api.AppGroupItem
	ready, phase := true, "Ready"
	for _, entry := range resources {
		item := api.AppGroupItem{
			APIVersion: entry.apiVersion, Kind: entry.kind,
			Name: entry.object.GetName(), UID: string(entry.object.GetUID()),
			Phase: entry.phase, DesiredSuspend: entry.desiredSuspend,
			DesiredReplicas: entry.desired, AdmittedReplicas: entry.admitted,
			AdmittedNodes: entry.admittedNodes,
		}
		item.Ready = entry.phase == "Associated" || entry.phase == "Admitted" || entry.phase == "Finished"
		if entry.kind == "CronJob" {
			item.Ready = cronReady(entry.object.(*batchv1.CronJob))
		}
		ready = ready && item.Ready
		if entry.phase == "Queued" {
			phase = "Pending"
			if entry.desired > entry.admitted {
				pending, err := entry.demand(entry.desired-entry.admitted, pendingVolumes)
				if err != nil {
					return false, err
				}
				addResources(usage.Pending, pending)
			}
		}
		items = append(items, item)
	}
	for _, pod := range current.pods {
		items = append(items, api.AppGroupItem{APIVersion: "v1", Kind: "Pod", Name: pod.Name, UID: string(pod.UID), Phase: "Associated", Ready: true})
	}
	limits := group.Spec.SchedulingPolicy().ResourceLimits
	for _, name := range limits.CoveredResources {
		remaining := limits.Resources[name].DeepCopy()
		remaining.Sub(current.allocated[name])
		usage.Remaining[name] = remaining
		if remaining.Sign() < 0 && QuotaEnabled(group) && phase == "Ready" {
			ready, phase = false, "OverQuota"
		}
	}
	if QuotaEnabled(group) && current.invalid {
		ready, phase = false, "InvalidResources"
	}
	previous := group.Status.Scheduling
	itemsChanged := !apiequality.Semantic.DeepEqual(previous.Items, items)
	if !reservationsChanged && !itemsChanged && previous.Ready == ready && previous.Phase == phase && previous.Resources != nil {
		// 忽略历史 used，避免仅为清理旧值触发写入。正常更新调度状态时自然移除。
		old := *previous.Resources
		old.Used = nil
		if apiequality.Semantic.DeepEqual(&old, usage) {
			return false, nil
		}
	}
	group.Status.Scheduling = &api.SchedulingStatus{Items: items, Ready: ready, Phase: phase, Resources: usage}
	ensureStatusLists(&group.Status)
	// AppGroup has no status subresource; the legacy controller also writes status through Update.
	if err := r.Update(ctx, group.ClusterCopy()); err != nil {
		return false, err
	}
	return itemsChanged, nil
}

func (r *Reconciler) syncWorkload(ctx context.Context, storedKey client.ObjectKey, group *api.AppGroup, resources []*groupedResource) (bool, error) {
	if !QuotaEnabled(group) {
		return removeWorkload(ctx, r.Client, group)
	}
	aggregate := &api.Workload{}
	if err := r.Get(ctx, storedKey, aggregate); apierrors.IsNotFound(err) {
		aggregate = &api.Workload{ObjectMeta: metav1.ObjectMeta{
			Name: storedKey.Name, Labels: map[string]string{api.NamespaceLabel: group.Namespace},
			Annotations: map[string]string{api.GroupNameKey: group.GroupName()},
		}}
	} else if err != nil {
		return false, err
	} else if aggregate.Labels[api.NamespaceLabel] != group.Namespace || aggregate.Annotations[api.GroupNameKey] != group.GroupName() {
		return false, fmt.Errorf("Workload %s belongs to another AppGroup", storedKey.Name)
	}
	sets := []api.PodSet{}
	for _, entry := range resources {
		if entry.admitted > 0 {
			sets = append(sets, api.PodSet{Name: entry.kind + "/" + entry.object.GetName(), Replicas: entry.admitted, Template: *entry.template.DeepCopy()})
		}
	}
	if aggregate.ResourceVersion == "" {
		aggregate.Spec.PodSets = sets
		if err := r.Create(ctx, aggregate); err != nil {
			return false, err
		}
		return true, nil
	}
	if !samePodSets(aggregate.Spec.PodSets, sets) {
		base := aggregate.DeepCopy()
		aggregate.Spec.PodSets = sets
		if err := r.Patch(ctx, aggregate, client.MergeFrom(base)); err != nil {
			return false, err
		}
		return true, nil
	}
	return false, nil
}

// Workload CRD 会裁剪模板元数据。只比较持久化的 spec，避免反复写回被裁剪的字段。
func samePodSets(current, expected []api.PodSet) bool {
	if len(current) != len(expected) {
		return false
	}
	for i := range current {
		if current[i].Name != expected[i].Name || current[i].Replicas != expected[i].Replicas || !apiequality.Semantic.DeepEqual(current[i].Template.Spec, expected[i].Template.Spec) {
			return false
		}
	}
	return true
}

func (r *Reconciler) applySchedule(ctx context.Context, group *api.AppGroup, resources []*groupedResource) (ctrl.Result, error) {
	var requeue time.Duration
	for _, entry := range resources {
		var replicas **int32
		switch object := entry.object.(type) {
		case *batchv1.Job:
			if err := r.applyJobAdmission(ctx, object, entry); err != nil {
				return ctrl.Result{}, err
			}
			continue
		case *appsv1.DaemonSet:
			if err := syncDaemon(ctx, r.Client, r.liveReader, object, QuotaEnabled(group), entry.admittedNodes); err != nil {
				return ctrl.Result{}, err
			}
			continue
		case *appsv1.Deployment:
			replicas = &object.Spec.Replicas
		case *appsv1.StatefulSet:
			replicas = &object.Spec.Replicas
		default:
			continue
		}
		// 等实际副本写回并由缓存确认后，再清除本次提交的目标。
		if *replicas != nil && **replicas == entry.admitted {
			if err := r.clearDesiredAnnotation(ctx, entry.object, desiredReplicasAnnotation); err != nil {
				return ctrl.Result{}, err
			}
			continue
		}
		base := entry.object.DeepCopyObject().(client.Object)
		*replicas = &entry.admitted
		if err := r.Patch(ctx, entry.object, client.MergeFromWithOptions(base, client.MergeFromWithOptimisticLock{})); err != nil {
			return ctrl.Result{}, err
		}
		requeue = time.Second
	}
	return ctrl.Result{RequeueAfter: requeue}, nil
}

func (r *Reconciler) clearDesiredAnnotation(ctx context.Context, object client.Object, key string) error {
	if object.GetAnnotations()[key] == "" {
		return nil
	}
	base := object.DeepCopyObject().(client.Object)
	annotations := maps.Clone(object.GetAnnotations())
	delete(annotations, key)
	object.SetAnnotations(annotations)
	return r.Patch(ctx, object, client.MergeFromWithOptions(base, client.MergeFromWithOptimisticLock{}))
}
