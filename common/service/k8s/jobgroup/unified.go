package jobgroup

import (
	"context"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"sort"
	"strconv"
	"time"

	api "github.com/w7panel/w7panel/k8s/pkg/apis/appgroup/v1alpha1"
	jobgroupapi "github.com/w7panel/w7panel/k8s/pkg/apis/jobgroup/v1alpha1"
	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	apiequality "k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	corev1helpers "k8s.io/component-helpers/scheduling/corev1"
	"k8s.io/component-helpers/scheduling/corev1/nodeaffinity"
	"k8s.io/klog/v2"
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
		if group.Labels[api.ResourceTypeLabel] != "batch" {
			continue
		}
		requests = append(requests, reconcile.Request{NamespacedName: types.NamespacedName{Namespace: group.Namespace, Name: group.Name}})
	}
	return requests
}

func (r *Reconciler) grouped(ctx context.Context, group *api.AppGroup) ([]*groupedResource, error) {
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
		if err := r.List(ctx, entry.list, client.InNamespace(group.Namespace)); err != nil {
			return nil, err
		}
		objects, err := meta.ExtractList(entry.list)
		if err != nil {
			return nil, err
		}
		for _, value := range objects {
			object := value.(client.Object)
			if object.GetAnnotations()[api.Annotation] == group.Name {
				result = append(result, &groupedResource{object: object, kind: entry.kind, apiVersion: entry.apiVersion})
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
	if group.Labels[api.ResourceTypeLabel] != "batch" {
		return ctrl.Result{}, nil
	}
	if group.Status.Scheduling == nil {
		group.Status.Scheduling = &jobgroupapi.JobGroupStatus{}
	}
	resources, err := r.grouped(ctx, group)
	if err != nil {
		return ctrl.Result{}, err
	}
	if group.DeletionTimestamp != nil {
		return r.cleanup(ctx, group, resources)
	}
	if !slices.Contains(group.Finalizers, groupFinalizer) {
		base := group.DeepCopy()
		group.Finalizers = append(group.Finalizers, groupFinalizer)
		if err := r.Patch(ctx, group, client.MergeFrom(base)); err != nil {
			return ctrl.Result{}, err
		}
	}
	if group.Status.Scheduling == nil {
		group.Status.Scheduling = &jobgroupapi.JobGroupStatus{}
	}

	oldWorkloads := &api.WorkloadList{}
	if err := r.List(ctx, oldWorkloads, client.InNamespace(group.Namespace)); err != nil {
		return ctrl.Result{}, err
	}
	legacy := map[string]*api.Workload{}
	var aggregate *api.Workload
	for i := range oldWorkloads.Items {
		item := &oldWorkloads.Items[i]
		if item.Annotations[api.Annotation] != group.Name {
			continue
		}
		if item.Name == group.Name && item.Annotations[jobUIDAnnotation] == "" {
			aggregate = item
		} else if item.Annotations[jobUIDAnnotation] != "" {
			legacy[item.Name] = item
		}
	}
	nodes := &corev1.NodeList{}
	if err := r.List(ctx, nodes); err != nil {
		return ctrl.Result{}, err
	}
	previous := map[string]api.AppGroupItem{}
	for _, item := range group.Status.Scheduling.Items {
		previous[item.Kind+"/"+item.Name] = item
	}
	for _, entry := range resources {
		switch object := entry.object.(type) {
		case *batchv1.Job:
			entry.template = object.Spec.Template
			entry.desired = jobPodSets(object)[0].Replicas
			entry.desiredSuspend = !QueueingEnabled(group) && object.Spec.Suspend != nil && *object.Spec.Suspend
			if raw, ok := object.Annotations[desiredSuspendAnnotation]; ok {
				entry.desiredSuspend, err = strconv.ParseBool(raw)
				if err != nil {
					return ctrl.Result{}, fmt.Errorf("invalid %s on Job %s: %w", desiredSuspendAnnotation, object.Name, err)
				}
			} else if old := previous[entry.kind+"/"+object.Name]; old.UID == string(object.UID) {
				entry.desiredSuspend = old.DesiredSuspend
			}
			if old := legacy[object.Name]; old != nil && old.Annotations[jobUIDAnnotation] == string(object.UID) && !active(old) {
				entry.desiredSuspend = true
			}
		case *appsv1.Deployment:
			entry.template = object.Spec.Template
			entry.desired, err = desiredReplicas(object.Spec.Replicas, object.Annotations, previous[entry.kind+"/"+object.Name], string(object.UID))
			if err != nil {
				return ctrl.Result{}, err
			}
		case *appsv1.StatefulSet:
			entry.template = object.Spec.Template
			entry.desired, err = desiredReplicas(object.Spec.Replicas, object.Annotations, previous[entry.kind+"/"+object.Name], string(object.UID))
			if err != nil {
				return ctrl.Result{}, err
			}
		case *appsv1.DaemonSet:
			entry.template = object.Spec.Template
			entry.nodes = eligibleNodes(nodes.Items, object.Spec.Template.Spec)
			entry.desired = int32(len(entry.nodes))
		default:
			entry.phase = "Associated"
			continue
		}
		old := previous[entry.kind+"/"+entry.object.GetName()]
		if old.UID == string(entry.object.GetUID()) {
			entry.admitted = old.AdmittedReplicas
			entry.admittedNodes = slices.Clone(old.AdmittedNodes)
		} else if entry.kind == "Job" {
			if item := legacy[entry.object.GetName()]; item != nil && item.Annotations[jobUIDAnnotation] == string(entry.object.GetUID()) && item.Status.Phase == "Admitted" {
				entry.admitted = entry.desired
			}
		}
		if entry.kind == "Job" && terminal(entry.object.(*batchv1.Job)) {
			entry.desired, entry.admitted = 0, 0
			entry.phase = "Finished"
		}
		if entry.kind == "DaemonSet" {
			entry.admittedNodes = slices.DeleteFunc(entry.admittedNodes, func(node string) bool { return !slices.Contains(entry.nodes, node) })
			entry.admitted = int32(len(entry.admittedNodes))
		} else if entry.admitted > entry.desired {
			entry.admitted = entry.desired
		}
	}
	volumes := map[string]struct{}{}
	used := corev1.ResourceList{}
	for _, entry := range resources {
		if entry.admitted == 0 {
			continue
		}
		amount, err := demand([]api.PodSet{{Name: entry.kind + "/" + entry.object.GetName(), Replicas: entry.admitted, Template: entry.template}}, volumes)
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
	hasAppGroup := false
	for _, pod := range pods.Items {
		if podGroupName(&pod) == group.Name && pod.Annotations[api.Annotation] != group.Name {
			err := r.Get(ctx, req.NamespacedName, &api.AppGroup{})
			if err != nil && !apierrors.IsNotFound(err) {
				return ctrl.Result{}, err
			}
			hasAppGroup = err == nil
			break
		}
	}
	for _, pod := range pods.Items {
		if podGroupName(&pod) == group.Name && (pod.Annotations[api.Annotation] == group.Name || hasAppGroup) {
			groupPods = append(groupPods, pod)
		}
	}
	actualUsed := corev1.ResourceList{}
	if len(groupPods) > 0 && r.podUsage != nil {
		metrics, err := r.podUsage(ctx, group.Namespace)
		if err != nil {
			return ctrl.Result{}, err
		}
		for _, pod := range groupPods {
			addResources(actualUsed, metrics[pod.Name])
		}
	}
	observedAllocated := corev1.ResourceList{}
	for _, pod := range groupPods {
		if pod.Annotations[api.Annotation] == group.Name || pod.DeletionTimestamp != nil || pod.Status.Phase == corev1.PodSucceeded || pod.Status.Phase == corev1.PodFailed {
			continue
		}
		amount, err := podResources(corev1.PodTemplateSpec{ObjectMeta: pod.ObjectMeta, Spec: pod.Spec})
		if err != nil {
			return ctrl.Result{}, err
		}
		addResources(observedAllocated, amount)
	}
	addResources(used, observedAllocated)
	diskUsed, err := podSystemDiskUsage(groupPods)
	if err != nil {
		return ctrl.Result{}, err
	}
	if current := used[corev1.ResourceEphemeralStorage]; diskUsed.Cmp(current) > 0 {
		used[corev1.ResourceEphemeralStorage] = diskUsed
	}
	if QueueingEnabled(group) {
		overQuota := false
		for _, name := range group.Spec.ResourceLimits.CoveredResources {
			limit := group.Spec.ResourceLimits.Resources[name]
			allocated := used[name]
			if allocated.Cmp(limit) > 0 {
				overQuota = true
			}
		}
		if overQuota {
			for _, entry := range resources {
				entry.admitted = 0
				entry.admittedNodes = nil
			}
			used = maps.Clone(observedAllocated)
			used[corev1.ResourceEphemeralStorage] = diskUsed
			volumes = map[string]struct{}{}
			for _, pod := range groupPods {
				if volume := pod.Annotations[rootfsVolumeAnnotation]; volume != "" {
					volumes[volume] = struct{}{}
				}
			}
		}
	}
	blocked := false
	if QueueingEnabled(group) {
		for _, name := range group.Spec.ResourceLimits.CoveredResources {
			limit := group.Spec.ResourceLimits.Resources[name]
			actual := actualUsed[name]
			if actual.Cmp(limit) > 0 {
				blocked = true
			}
		}
	}
	for _, entry := range resources {
		if entry.phase == "Associated" || entry.phase == "Finished" {
			continue
		}
		priority := priorityAdmission(group.Spec.ResourceLimits, entry.kind, entry.template)
		if blocked && !priority {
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
			if group.Spec.QueueingStrategy == "StrictFIFO" {
				blocked = true
			}
		} else if entry.kind == "Job" && entry.desiredSuspend {
			entry.phase = "Suspended"
		} else {
			entry.phase = "Admitted"
		}
	}
	usage := &api.ResourceUsage{Allocated: maps.Clone(used), Remaining: corev1.ResourceList{}, Pending: corev1.ResourceList{}, Used: actualUsed}
	items := make([]api.AppGroupItem, 0, len(resources))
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
				pending, err := demand([]api.PodSet{{Name: entry.kind + "/" + entry.object.GetName(), Replicas: entry.desired - entry.admitted, Template: entry.template}}, map[string]struct{}{})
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
	for _, name := range group.Spec.ResourceLimits.CoveredResources {
		limit := group.Spec.ResourceLimits.Resources[name]
		remaining := limit.DeepCopy()
		remaining.Sub(used[name])
		usage.Remaining[name] = remaining
	}
	if !reflect.DeepEqual(group.Status.Scheduling.Items, items) || group.Status.Scheduling.Ready != ready || group.Status.Scheduling.Phase != phase || !apiequality.Semantic.DeepEqual(group.Status.Scheduling.Resources, usage) {
		group.Status.Scheduling = &jobgroupapi.JobGroupStatus{Items: items, Ready: ready, Phase: phase, Resources: usage}
		if group.Status.Items == nil {
			group.Status.Items = []api.AppGroupItemStatus{}
		}
		if group.Status.DeployItems == nil {
			group.Status.DeployItems = []api.DeployItem{}
		}
		// AppGroup has no status subresource; the legacy controller also writes status through Update.
		if err := r.Update(ctx, group); err != nil {
			return ctrl.Result{}, err
		}
		return ctrl.Result{RequeueAfter: time.Second}, nil
	}
	if aggregate == nil {
		if collision := legacy[group.Name]; collision != nil {
			if err := r.Delete(ctx, collision); err != nil && !apierrors.IsNotFound(err) {
				return ctrl.Result{}, err
			}
			return ctrl.Result{RequeueAfter: time.Second}, nil
		}
		aggregate = &api.Workload{ObjectMeta: metav1.ObjectMeta{Name: group.Name, Namespace: group.Namespace, Annotations: map[string]string{api.Annotation: group.Name}}}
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
	for _, item := range legacy {
		if err := r.Delete(ctx, item); err != nil && !apierrors.IsNotFound(err) {
			return ctrl.Result{}, err
		}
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

func desiredReplicas(current *int32, annotations map[string]string, previous api.AppGroupItem, uid string) (int32, error) {
	if raw := annotations[desiredReplicasAnnotation]; raw != "" {
		value, err := strconv.ParseInt(raw, 10, 32)
		if err != nil || value < 0 {
			return 0, fmt.Errorf("invalid %s: %q", desiredReplicasAnnotation, raw)
		}
		return int32(value), nil
	}
	if previous.UID == uid {
		return previous.DesiredReplicas, nil
	}
	if current != nil {
		return *current, nil
	}
	return 1, nil
}

func (r *Reconciler) admitOne(group *api.AppGroup, entry *groupedResource, used corev1.ResourceList, volumes map[string]struct{}) (bool, error) {
	return r.admitBatch(group, entry, 1, used, volumes)
}

func (r *Reconciler) admitBatch(group *api.AppGroup, entry *groupedResource, replicas int32, used corev1.ResourceList, volumes map[string]struct{}) (bool, error) {
	if replicas < 1 {
		return true, nil
	}
	candidate := maps.Clone(volumes)
	amount, err := demand([]api.PodSet{{Name: entry.kind + "/" + entry.object.GetName(), Replicas: replicas, Template: entry.template}}, candidate)
	if err != nil {
		return false, err
	}
	if QueueingEnabled(group) && !priorityAdmission(group.Spec.ResourceLimits, entry.kind, entry.template) {
		fit, err := fits(group.Spec.ResourceLimits, used, amount)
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
		wantSuspend := entry.admitted == 0 || entry.desiredSuspend
		if err := r.suspend(ctx, object, wantSuspend); err != nil {
			return err
		}
		return r.clearDesiredAnnotation(ctx, object, desiredSuspendAnnotation)
	case *appsv1.Deployment:
		if object.Spec.Replicas == nil || *object.Spec.Replicas != entry.admitted {
			base := object.DeepCopy()
			object.Spec.Replicas = &entry.admitted
			return r.Patch(ctx, object, client.MergeFrom(base))
		}
		return r.clearDesiredAnnotation(ctx, object, desiredReplicasAnnotation)
	case *appsv1.StatefulSet:
		if object.Spec.Replicas == nil || *object.Spec.Replicas != entry.admitted {
			base := object.DeepCopy()
			object.Spec.Replicas = &entry.admitted
			return r.Patch(ctx, object, client.MergeFrom(base))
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
	return r.Patch(ctx, object, client.MergeFrom(base))
}

func (r *Reconciler) cleanup(ctx context.Context, group *api.AppGroup, resources []*groupedResource) (ctrl.Result, error) {
	if !slices.Contains(group.Finalizers, groupFinalizer) {
		return ctrl.Result{}, nil
	}
	if len(resources) > 0 {
		for _, entry := range resources {
			if entry.object.GetDeletionTimestamp() == nil {
				if err := r.Delete(ctx, entry.object, client.PropagationPolicy(metav1.DeletePropagationForeground)); err != nil && !apierrors.IsNotFound(err) {
					return ctrl.Result{}, err
				}
			}
		}
		return ctrl.Result{RequeueAfter: time.Second}, nil
	}
	workloads := &api.WorkloadList{}
	if err := r.List(ctx, workloads, client.InNamespace(group.Namespace)); err != nil {
		return ctrl.Result{}, err
	}
	found := false
	for i := range workloads.Items {
		item := &workloads.Items[i]
		if item.Annotations[api.Annotation] == group.Name {
			found = true
			if item.DeletionTimestamp == nil {
				if err := r.Delete(ctx, item); err != nil && !apierrors.IsNotFound(err) {
					return ctrl.Result{}, err
				}
			}
		}
	}
	if found {
		return ctrl.Result{RequeueAfter: time.Second}, nil
	}
	base := group.DeepCopy()
	group.Finalizers = slices.DeleteFunc(group.Finalizers, func(value string) bool { return value == groupFinalizer })
	return ctrl.Result{}, r.Patch(ctx, group, client.MergeFrom(base))
}
