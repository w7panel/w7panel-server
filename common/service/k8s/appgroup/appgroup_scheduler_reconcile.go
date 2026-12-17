package appgroup

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strconv"
	"time"

	api "github.com/w7panel/w7panel/k8s/pkg/apis/appgroup/v1alpha1"
	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	apiequality "k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	corev1helpers "k8s.io/component-helpers/scheduling/corev1"
	"k8s.io/component-helpers/scheduling/corev1/nodeaffinity"
	"k8s.io/klog/v2"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
)

const groupFinalizer = api.Finalizer
const desiredReplicasAnnotation = "w7panel.com/desired-replicas"
const desiredSuspendAnnotation = "w7panel.com/desired-suspend"

type groupedResource struct {
	object               client.Object
	kind, apiVersion     string
	template             corev1.PodTemplateSpec
	desired, admitted    int32
	desiredSuspend       bool
	nodes, admittedNodes []string
	phase                string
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
		if status != nil && slices.ContainsFunc(status.Items, func(item api.AppGroupItem) bool {
			return item.Kind == "DaemonSet"
		}) {
			requests = append(requests, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(&group)})
		}
	}
	return requests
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
			if object.GetAnnotations()[api.GroupNameKey] == group.Name {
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
	resources, err := grouped(ctx, r.Client, group, group.DeletionTimestamp != nil && group.Name == "image-build")
	if err != nil {
		return ctrl.Result{}, err
	}
	if group.DeletionTimestamp != nil {
		return r.cleanup(ctx, group, resources)
	}
	// 未配置调度的制品只收集应用状态。保留显式归组的任务，清理与占用检查仍使用完整归属。
	if !SchedulesAppWorkloads(group) {
		resources = slices.DeleteFunc(resources, func(item *groupedResource) bool {
			return item.apiVersion == "apps/v1"
		})
	}
	// An application with no scheduling configuration or bindings needs no Workload.
	if len(resources) == 0 && group.Spec.Scheduling == nil && group.Status.Scheduling == nil {
		return ctrl.Result{}, nil
	}
	if group.Status.Scheduling == nil {
		group.Status.Scheduling = &api.SchedulingStatus{}
	}
	if !slices.Contains(group.Finalizers, groupFinalizer) {
		base := group.DeepCopy()
		group.Finalizers = append(group.Finalizers, groupFinalizer)
		stored := group.ClusterCopy()
		if err := r.Patch(ctx, stored, client.MergeFromWithOptions(base.ClusterCopy(), client.MergeFromWithOptimisticLock{})); err != nil {
			return ctrl.Result{}, err
		}
		group.ResourceVersion = stored.ResourceVersion
	}
	var nodes *corev1.NodeList
	previous := map[string]api.AppGroupItem{}
	for _, item := range group.Status.Scheduling.Items {
		previous[item.Kind+"/"+item.Name] = item
	}
	// Only applied replicas reserve capacity across reconciliations. A decision
	// not yet applied must still fit the current policy before it is released.
	for _, entry := range resources {
		uid := string(entry.object.GetUID())
		old := previous[entry.kind+"/"+entry.object.GetName()]
		if old.UID != uid {
			old = api.AppGroupItem{}
		}
		var replicas *int32
		switch object := entry.object.(type) {
		case *batchv1.Job:
			entry.template = object.Spec.Template
			entry.desired = ptr.Deref(object.Spec.Parallelism, 1)
			suspended := ptr.Deref(object.Spec.Suspend, false)
			if raw, ok := object.Annotations[desiredSuspendAnnotation]; ok {
				entry.desiredSuspend, err = strconv.ParseBool(raw)
				if err != nil {
					return ctrl.Result{}, fmt.Errorf("invalid %s on Job %s: %w", desiredSuspendAnnotation, object.Name, err)
				}
			} else if old.UID != "" {
				entry.desiredSuspend = old.DesiredSuspend
			} else if !QueueingEnabled(group) {
				entry.desiredSuspend = suspended
			}
			switch {
			case Terminal(object):
				entry.desired = 0
				entry.phase = "Finished"
			case entry.desiredSuspend || entry.desired == 0:
				entry.phase = "Suspended"
			case !suspended:
				entry.admitted = entry.desired
			}
			continue
		case *appsv1.Deployment:
			entry.template, replicas = object.Spec.Template, object.Spec.Replicas
		case *appsv1.StatefulSet:
			entry.template, replicas = object.Spec.Template, object.Spec.Replicas
		case *appsv1.DaemonSet:
			if nodes == nil {
				nodes = &corev1.NodeList{}
				if err := r.List(ctx, nodes); err != nil {
					return ctrl.Result{}, err
				}
			}
			entry.template = object.Spec.Template
			entry.nodes = eligibleNodes(nodes.Items, object.Spec.Template.Spec)
			entry.desired = int32(len(entry.nodes))
			entry.admittedNodes = slices.DeleteFunc(slices.Clone(old.AdmittedNodes), func(node string) bool { return !slices.Contains(entry.nodes, node) })
			entry.admitted = int32(len(entry.admittedNodes))
			continue
		default:
			entry.phase = "Associated"
			continue
		}
		entry.desired, err = desiredReplicas(replicas, entry.object.GetAnnotations(), old)
		if err != nil {
			return ctrl.Result{}, err
		}
		// A user-requested scale-down releases capacity. Quota changes and
		// another Job's parallelism never scale this workload down.
		entry.admitted = min(entry.desired, ptr.Deref(replicas, 1))
	}
	volumes := map[string]struct{}{}
	used := corev1.ResourceList{}
	for _, entry := range resources {
		if entry.admitted == 0 {
			continue
		}
		amount, err := entry.demand(entry.admitted, volumes)
		if err != nil {
			return ctrl.Result{}, err
		}
		addResources(used, amount)
	}
	pods := &corev1.PodList{}
	if err := r.List(ctx, pods, client.InNamespace(group.Namespace)); err != nil {
		return ctrl.Result{}, err
	}
	groupPods := []corev1.Pod{}
	for _, pod := range pods.Items {
		if pod.Annotations[api.GroupNameKey] == group.Name {
			groupPods = append(groupPods, pod)
		}
	}
	// List order is undefined in the informer cache. A shuffle must never
	// delay creation of Workload or the release of a suspended Job.
	sort.Slice(groupPods, func(i, j int) bool { return groupPods[i].Name < groupPods[j].Name })
	actualUsed := corev1.ResourceList{}
	isActive := func(pod corev1.Pod) bool {
		return pod.DeletionTimestamp == nil && pod.Status.Phase != corev1.PodSucceeded && pod.Status.Phase != corev1.PodFailed
	}
	if r.podUsage != nil && slices.ContainsFunc(groupPods, isActive) {
		metricsContext, cancel := context.WithTimeout(ctx, 10*time.Second)
		metrics, err := r.podUsage(metricsContext, group.Namespace)
		cancel()
		if err != nil {
			// Unknown usage must not prevent releasing existing reservations.
			actualUsed = nil
		} else {
			for _, pod := range groupPods {
				if isActive(pod) {
					addResources(actualUsed, metrics[pod.Name])
				}
			}
		}
	}
	diskUsed, err := podSystemDiskUsage(groupPods)
	if err != nil {
		return ctrl.Result{}, err
	}
	if current := used[corev1.ResourceEphemeralStorage]; diskUsed.Cmp(current) > 0 {
		used[corev1.ResourceEphemeralStorage] = diskUsed
	}
	blocked := false
	policy := group.Spec.SchedulingPolicy()
	if QueueingEnabled(group) {
		for _, name := range policy.ResourceLimits.CoveredResources {
			limit := policy.ResourceLimits.Resources[name]
			allocated, actual := used[name], actualUsed[name]
			missingMetrics := actualUsed == nil && (name == corev1.ResourceCPU || name == corev1.ResourceMemory)
			if missingMetrics || allocated.Cmp(limit) > 0 || actual.Cmp(limit) > 0 {
				blocked = true
				break
			}
		}
	}
	for _, entry := range resources {
		if entry.phase != "" {
			continue
		}
		if blocked && entry.kind != "DaemonSet" && entry.admitted < entry.desired {
			entry.phase = "Queued"
			continue
		}
		if entry.kind == "DaemonSet" {
			for _, node := range entry.nodes {
				if slices.Contains(entry.admittedNodes, node) {
					continue
				}
				fit, err := r.admitOne(group, entry, used, volumes)
				if err != nil {
					return ctrl.Result{}, err
				}
				if !fit {
					break
				}
				entry.admittedNodes = append(entry.admittedNodes, node)
				entry.admitted++
			}
		} else if entry.kind == "Job" {
			if entry.admitted == 0 {
				fit, err := r.admitBatch(group, entry, entry.desired, used, volumes)
				if err != nil {
					return ctrl.Result{}, err
				}
				if fit {
					entry.admitted = entry.desired
				}
			}
		} else {
			for entry.admitted < entry.desired {
				fit, err := r.admitOne(group, entry, used, volumes)
				if err != nil {
					return ctrl.Result{}, err
				}
				if !fit {
					break
				}
				entry.admitted++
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
	usage := &api.ResourceUsage{Allocated: maps.Clone(used), Remaining: corev1.ResourceList{}, Pending: corev1.ResourceList{}, Used: actualUsed}
	var items []api.AppGroupItem
	ready, phase := true, "Ready"
	for _, entry := range resources {
		item := api.AppGroupItem{APIVersion: entry.apiVersion, Kind: entry.kind, Name: entry.object.GetName(), UID: string(entry.object.GetUID()), Phase: entry.phase, DesiredReplicas: entry.desired, AdmittedReplicas: entry.admitted, AdmittedNodes: entry.admittedNodes, DesiredSuspend: entry.desiredSuspend}
		item.Ready = entry.phase == "Associated" || entry.phase == "Admitted" || entry.phase == "Finished"
		if entry.kind == "CronJob" {
			item.Ready = cronReady(entry.object.(*batchv1.CronJob))
		}
		ready = ready && item.Ready
		if entry.phase == "Queued" {
			phase = "Pending"
			if entry.desired > entry.admitted {
				pending, err := entry.demand(entry.desired-entry.admitted, map[string]struct{}{})
				if err != nil {
					return ctrl.Result{}, err
				}
				addResources(usage.Pending, pending)
			}
		}
		items = append(items, item)
	}
	for _, pod := range groupPods {
		items = append(items, api.AppGroupItem{APIVersion: "v1", Kind: "Pod", Name: pod.Name, UID: string(pod.UID), Phase: "Associated", Ready: true})
	}
	for _, name := range policy.ResourceLimits.CoveredResources {
		limit := policy.ResourceLimits.Resources[name]
		remaining := limit.DeepCopy()
		remaining.Sub(used[name])
		usage.Remaining[name] = remaining
	}
	itemsChanged := !apiequality.Semantic.DeepEqual(group.Status.Scheduling.Items, items)
	if itemsChanged || group.Status.Scheduling.Ready != ready || group.Status.Scheduling.Phase != phase || !apiequality.Semantic.DeepEqual(group.Status.Scheduling.Resources, usage) {
		group.Status.Scheduling = &api.SchedulingStatus{Items: items, Ready: ready, Phase: phase, Resources: usage}
		if group.Status.Items == nil {
			group.Status.Items = []api.AppGroupItemStatus{}
		}
		if group.Status.DeployItems == nil {
			group.Status.DeployItems = []api.DeployItem{}
		}
		// AppGroup has no status subresource; the legacy controller also writes status through Update.
		if err := r.Update(ctx, group.ClusterCopy()); err != nil {
			return ctrl.Result{}, err
		}
		// Only a changed admission decision needs a new cache snapshot.
		// Fluctuating usage alone must not prevent applying an existing decision.
		if itemsChanged {
			return ctrl.Result{RequeueAfter: time.Second}, nil
		}
	}
	aggregate := &api.Workload{}
	if err := r.Get(ctx, storedKey, aggregate); apierrors.IsNotFound(err) {
		aggregate = &api.Workload{ObjectMeta: metav1.ObjectMeta{
			Name: storedKey.Name, Labels: map[string]string{api.NamespaceLabel: group.Namespace},
			Annotations: map[string]string{api.GroupNameKey: group.Name},
		}}
	} else if err != nil {
		return ctrl.Result{}, err
	} else if aggregate.Labels[api.NamespaceLabel] != group.Namespace || aggregate.Annotations[api.GroupNameKey] != group.Name {
		return ctrl.Result{}, fmt.Errorf("Workload %s belongs to another AppGroup", storedKey.Name)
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
			return ctrl.Result{}, err
		}
		return ctrl.Result{RequeueAfter: time.Second}, nil
	}
	if !samePodSets(aggregate.Spec.PodSets, sets) {
		base := aggregate.DeepCopy()
		aggregate.Spec.PodSets = sets
		if err := r.Patch(ctx, aggregate, client.MergeFrom(base)); err != nil {
			return ctrl.Result{}, err
		}
		return ctrl.Result{RequeueAfter: time.Second}, nil
	}
	retryAdmission := false
	for _, entry := range resources {
		switch object := entry.object.(type) {
		case *appsv1.Deployment:
			retryAdmission = retryAdmission || object.Spec.Replicas == nil || *object.Spec.Replicas != entry.admitted
		case *appsv1.StatefulSet:
			retryAdmission = retryAdmission || object.Spec.Replicas == nil || *object.Spec.Replicas != entry.admitted
		}
		if err := r.applyAdmission(ctx, entry); err != nil {
			return ctrl.Result{}, err
		}
	}
	if retryAdmission {
		return ctrl.Result{RequeueAfter: time.Second}, nil
	}
	return ctrl.Result{RequeueAfter: 20 * time.Second}, nil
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

func (entry *groupedResource) demand(replicas int32, volumes map[string]struct{}) (corev1.ResourceList, error) {
	return demand([]api.PodSet{{Name: entry.kind + "/" + entry.object.GetName(), Replicas: replicas, Template: entry.template}}, volumes)
}

func (r *Reconciler) admitOne(group *api.AppGroup, entry *groupedResource, used corev1.ResourceList, volumes map[string]struct{}) (bool, error) {
	return r.admitBatch(group, entry, 1, used, volumes)
}

func (r *Reconciler) admitBatch(group *api.AppGroup, entry *groupedResource, replicas int32, used corev1.ResourceList, volumes map[string]struct{}) (bool, error) {
	if replicas < 1 {
		return true, nil
	}
	candidate := maps.Clone(volumes)
	amount, err := entry.demand(replicas, candidate)
	if err != nil {
		return false, err
	}
	if QueueingEnabled(group) && entry.kind != "DaemonSet" {
		fit, err := fits(group.Spec.SchedulingPolicy().ResourceLimits, used, amount, isReleaseModule(group, entry.template))
		if err != nil || !fit {
			return false, err
		}
	}
	addResources(used, amount)
	maps.Copy(volumes, candidate)
	return true, nil
}

func eligibleNodes(nodes []corev1.Node, pod corev1.PodSpec) []string {
	names := []string{}
	for i := range nodes {
		node := &nodes[i]
		if node.Spec.Unschedulable || !nodeReady(node) {
			continue
		}
		matches, err := nodeaffinity.GetRequiredNodeAffinity(&corev1.Pod{Spec: pod}).Match(node)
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

func (r *Reconciler) applyAdmission(ctx context.Context, entry *groupedResource) error {
	switch object := entry.object.(type) {
	case *batchv1.Job:
		if Terminal(object) {
			return nil
		}
		wantSuspend := entry.admitted == 0 || entry.desiredSuspend
		if err := r.suspend(ctx, object, wantSuspend); err != nil {
			return err
		}
		return r.clearDesiredAnnotation(ctx, object, desiredSuspendAnnotation)
	case *appsv1.Deployment:
		if object.Spec.Replicas == nil || *object.Spec.Replicas != entry.admitted {
			base := object.DeepCopy()
			object.Spec.Replicas = &entry.admitted
			return r.Patch(ctx, object, client.MergeFromWithOptions(base, client.MergeFromWithOptimisticLock{}))
		}
		return r.clearDesiredAnnotation(ctx, object, desiredReplicasAnnotation)
	case *appsv1.StatefulSet:
		if object.Spec.Replicas == nil || *object.Spec.Replicas != entry.admitted {
			base := object.DeepCopy()
			object.Spec.Replicas = &entry.admitted
			return r.Patch(ctx, object, client.MergeFromWithOptions(base, client.MergeFromWithOptimisticLock{}))
		}
		return r.clearDesiredAnnotation(ctx, object, desiredReplicasAnnotation)
	}
	return nil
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

func (r *Reconciler) cleanup(ctx context.Context, group *api.AppGroup, resources []*groupedResource) (ctrl.Result, error) {
	if !slices.Contains(group.Finalizers, groupFinalizer) {
		return ctrl.Result{}, nil
	}
	if len(resources) > 0 {
		// Closing the build queue never authorizes cascading deletion. Cover
		// resources created concurrently with the DELETE admission check.
		if group.Name == "image-build" {
			return ctrl.Result{RequeueAfter: 5 * time.Second}, nil
		}
		for _, entry := range resources {
			if entry.object.GetDeletionTimestamp() == nil {
				uid := entry.object.GetUID()
				if err := r.Delete(ctx, entry.object, client.Preconditions{UID: &uid}, client.PropagationPolicy(metav1.DeletePropagationForeground)); err != nil && !apierrors.IsNotFound(err) {
					return ctrl.Result{}, err
				}
			}
		}
		return ctrl.Result{RequeueAfter: time.Second}, nil
	}
	workload := &api.Workload{}
	err := r.Get(ctx, api.ClusterKey(group.Namespace, group.Name), workload)
	if err != nil && !apierrors.IsNotFound(err) {
		return ctrl.Result{}, err
	}
	if err == nil && workload.Labels[api.NamespaceLabel] == group.Namespace && workload.Annotations[api.GroupNameKey] == group.Name {
		if workload.DeletionTimestamp == nil {
			if err := r.Delete(ctx, workload, client.Preconditions{UID: &workload.UID}); err != nil && !apierrors.IsNotFound(err) {
				return ctrl.Result{}, err
			}
		}
		return ctrl.Result{RequeueAfter: time.Second}, nil
	}
	base := group.DeepCopy()
	group.Finalizers = slices.DeleteFunc(group.Finalizers, func(value string) bool { return value == groupFinalizer })
	return ctrl.Result{}, r.Patch(ctx, group.ClusterCopy(), client.MergeFromWithOptions(base.ClusterCopy(), client.MergeFromWithOptimisticLock{}))
}
