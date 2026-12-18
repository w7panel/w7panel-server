package appgroup

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"sort"
	"time"

	api "github.com/w7panel/w7panel/k8s/pkg/apis/appgroup/v1alpha1"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const pods corev1.ResourceName = "pods"

const rootfsSizeAnnotation = "sysrunc.io/rootfs-disk-size"
const rootfsVolumeAnnotation = "sysrunc.io/rootfs-disk-volume"

// 一轮调度共用一份已分配量和卷记录，逐项准入时继续累加。
type groupUsage struct {
	allocated corev1.ResourceList
	charged   corev1.ResourceList // 本轮准入基数加已放行的新增需求
	actual    corev1.ResourceList
	volumes   map[string]struct{}
	pods      []corev1.Pod
}

func (r *Reconciler) collectUsage(ctx context.Context, group *api.AppGroup, resources []*groupedResource) (*groupUsage, error) {
	var groupPods []corev1.Pod
	if QueueingEnabled(group) {
		list := &corev1.PodList{}
		if err := r.List(ctx, list, client.InNamespace(group.Namespace)); err != nil {
			return nil, err
		}
		for i := range list.Items {
			pod := &list.Items[i]
			if SchedulingGroupName(group.Namespace, pod) == group.Name {
				groupPods = append(groupPods, *pod)
			}
		}
		// 保持条目顺序稳定，避免仅因 informer 返回顺序不同反复写状态。
		sort.Slice(groupPods, func(i, j int) bool { return groupPods[i].Name < groupPods[j].Name })
		retainDaemonNodes(resources, groupPods)
	}
	occupied, err := r.occupiedByController(ctx, groupPods)
	if err != nil {
		return nil, err
	}
	volumes := map[string]struct{}{}
	allocated := corev1.ResourceList{}
	for _, entry := range resources {
		if entry.admitted == 0 {
			continue
		}
		amount, err := entry.demand(entry.admitted, volumes)
		if err != nil {
			return nil, err
		}
		addResources(allocated, amount)
		// 同一个控制器的模板和实际 Pod 只取较大值。不同控制器的名额不能相互抵消。
		uid := entry.object.GetUID()
		maxResources(amount, occupied[uid])
		occupied[uid] = amount
	}
	actualUsed := corev1.ResourceList{}
	covered := group.Spec.SchedulingPolicy().ResourceLimits.CoveredResources
	needsMetrics := slices.Contains(covered, corev1.ResourceCPU) || slices.Contains(covered, corev1.ResourceMemory)
	if needsMetrics && r.podUsage != nil && slices.ContainsFunc(groupPods, activePod) {
		metricsContext, cancel := context.WithTimeout(ctx, 10*time.Second)
		metrics, err := r.podUsage(metricsContext, group.Namespace)
		cancel()
		if err != nil {
			actualUsed = nil
		} else {
			for _, pod := range groupPods {
				if !activePod(pod) {
					continue
				}
				values := metrics[pod.Name]
				// Pending Pod 可能还没有指标，运行中的 Pod 缺少受限指标时不能按零处理。
				if pod.Status.Phase == corev1.PodRunning && slices.ContainsFunc(covered, func(name corev1.ResourceName) bool {
					_, ok := values[name]
					return !ok && (name == corev1.ResourceCPU || name == corev1.ResourceMemory)
				}) {
					actualUsed = nil
					break
				}
				addResources(actualUsed, values)
			}
		}
	}
	diskUsed, err := podSystemDiskUsage(groupPods)
	if err != nil {
		return nil, err
	}
	if current := allocated[corev1.ResourceEphemeralStorage]; diskUsed.Cmp(current) > 0 {
		allocated[corev1.ResourceEphemeralStorage] = diskUsed
	}

	charged := corev1.ResourceList{}
	for _, amount := range occupied {
		addResources(charged, amount)
	}
	// 系统盘已按共享卷去重。CPU 和内存再与组内实耗取较大值。
	maxResources(charged, allocated)
	maxResources(charged, actualUsed)
	return &groupUsage{allocated: allocated, charged: charged, actual: actualUsed, volumes: volumes, pods: groupPods}, nil
}

func maxResources(dst, src corev1.ResourceList) {
	for name, value := range src {
		if value.Cmp(dst[name]) > 0 {
			dst[name] = value.DeepCopy()
		}
	}
}

// ReplicaSetDeployment 用 UID 区分同名重建的 ReplicaSet，调度和准入共用同一归属。
func ReplicaSetDeployment(ctx context.Context, reader client.Reader, namespace string, owner *metav1.OwnerReference) (*metav1.OwnerReference, error) {
	rs := &appsv1.ReplicaSet{}
	if err := reader.Get(ctx, client.ObjectKey{Namespace: namespace, Name: owner.Name}, rs); err != nil {
		return nil, client.IgnoreNotFound(err)
	}
	parent := metav1.GetControllerOfNoCopy(rs)
	if rs.UID != owner.UID || parent == nil || parent.Kind != "Deployment" {
		return nil, nil
	}
	return parent, nil
}

// 缩容、暂停或替换时旧 Pod 尚未退出，不能把它的额度提前交给另一个控制器。
func (r *Reconciler) occupiedByController(ctx context.Context, pods []corev1.Pod) (map[types.UID]corev1.ResourceList, error) {
	occupied := map[types.UID]corev1.ResourceList{}
	parents := map[types.UID]types.UID{}
	for i := range pods {
		pod := &pods[i]
		owner := metav1.GetControllerOfNoCopy(pod)
		if owner == nil || !PodOccupiesSlot(pod) {
			continue
		}
		uid := owner.UID
		if owner.Kind == "ReplicaSet" {
			if _, seen := parents[uid]; !seen {
				parent, err := ReplicaSetDeployment(ctx, r.Client, pod.Namespace, owner)
				if err != nil {
					return nil, err
				}
				parents[uid] = uid
				if parent != nil {
					parents[uid] = parent.UID
				}
			}
			uid = parents[uid]
		}
		amount, err := podResources(corev1.PodTemplateSpec{ObjectMeta: pod.ObjectMeta, Spec: pod.Spec})
		if err != nil {
			return nil, err
		}
		delete(amount, corev1.ResourceEphemeralStorage)
		if occupied[uid] == nil {
			occupied[uid] = corev1.ResourceList{}
		}
		addResources(occupied[uid], amount)
	}
	return occupied, nil
}

// 节点被 cordon、移除标签或暂时失联时，原 Pod 可能仍在运行。
// 等它退出后再把名额分给其他节点，同一节点只保留一个名额。
func retainDaemonNodes(resources []*groupedResource, pods []corev1.Pod) {
	for _, entry := range resources {
		if entry.kind != "DaemonSet" || entry.phase == "Suspended" {
			continue
		}
		for i := range pods {
			pod := &pods[i]
			if !PodOccupiesSlot(pod) || !metav1.IsControlledBy(pod, entry.object) {
				continue
			}
			node := DaemonPodNode(pod)
			if node == "" || slices.Contains(entry.admittedNodes, node) {
				continue
			}
			entry.admittedNodes = append(entry.admittedNodes, node)
			if !slices.Contains(entry.nodes, node) {
				entry.nodes = append(entry.nodes, node)
			}
		}
		entry.desired = int32(len(entry.nodes))
		entry.admitted = int32(len(entry.admittedNodes))
	}
}

// DaemonPodNode 兼容已绑定节点和调度前 DaemonSet 控制器生成的节点亲和性。
func DaemonPodNode(pod *corev1.Pod) string {
	if pod.Spec.NodeName != "" {
		return pod.Spec.NodeName
	}
	if pod.Spec.Affinity == nil || pod.Spec.Affinity.NodeAffinity == nil || pod.Spec.Affinity.NodeAffinity.RequiredDuringSchedulingIgnoredDuringExecution == nil {
		return ""
	}
	for _, term := range pod.Spec.Affinity.NodeAffinity.RequiredDuringSchedulingIgnoredDuringExecution.NodeSelectorTerms {
		for _, field := range term.MatchFields {
			if field.Key == "metadata.name" && field.Operator == corev1.NodeSelectorOpIn && len(field.Values) == 1 {
				return field.Values[0]
			}
		}
	}
	return ""
}

// PodOccupiesSlot 包括正在终止但容器尚未退出的 Pod。
func PodOccupiesSlot(pod *corev1.Pod) bool {
	return pod.Status.Phase != corev1.PodSucceeded && pod.Status.Phase != corev1.PodFailed
}

func activePod(pod corev1.Pod) bool {
	return pod.DeletionTimestamp == nil && PodOccupiesSlot(&pod)
}

func (u *groupUsage) exceedsLimits(limits api.ResourceLimits) bool {
	for _, name := range limits.CoveredResources {
		limit := limits.Resources[name]
		charged := u.charged[name]
		missingMetrics := u.actual == nil && (name == corev1.ResourceCPU || name == corev1.ResourceMemory)
		if missingMetrics || charged.Cmp(limit) > 0 {
			return true
		}
	}
	return false
}

func (u *groupUsage) reserve(limits api.ResourceLimits, entry *groupedResource, count int32) (bool, error) {
	volumes := maps.Clone(u.volumes)
	amount, err := entry.demand(count, volumes)
	if err != nil {
		return false, err
	}
	// 分组限制可能在资源入队后变更。缺少声明时仅让本次申请等待。
	if err := validateRequiredResources(limits, entry.template, amount); err != nil {
		return false, nil
	}
	fit, err := fits(limits, u.charged, amount)
	if err != nil || !fit {
		return false, err
	}
	addResources(u.allocated, amount)
	addResources(u.charged, amount)
	u.volumes = volumes
	return true, nil
}

func (entry *groupedResource) demand(replicas int32, volumes map[string]struct{}) (corev1.ResourceList, error) {
	return demand([]api.PodSet{{Name: entry.kind + "/" + entry.object.GetName(), Replicas: replicas, Template: entry.template}}, volumes)
}

func podLimits(spec *corev1.PodSpec) corev1.ResourceList {
	if spec.Resources == nil {
		return nil
	}
	return spec.Resources.Limits
}

func podResources(template corev1.PodTemplateSpec) (corev1.ResourceList, error) {
	result := corev1.ResourceList{pods: *resource.NewQuantity(1, resource.DecimalSI)}
	for _, container := range template.Spec.Containers {
		addResources(result, container.Resources.Limits)
	}
	for _, container := range template.Spec.InitContainers {
		addResources(result, container.Resources.Limits)
	}
	// Pod 上限是容器共享的总额。只覆盖已配置的维度，GPU 等仍取容器声明。
	for _, name := range []corev1.ResourceName{corev1.ResourceCPU, corev1.ResourceMemory} {
		if limit, ok := podLimits(&template.Spec)[name]; ok {
			result[name] = limit.DeepCopy()
		}
	}
	for _, name := range []corev1.ResourceName{"ingress-bandwidth", "egress-bandwidth"} {
		if raw := template.Annotations["kubernetes.io/"+string(name)]; raw != "" {
			value, err := resource.ParseQuantity(raw)
			if err != nil {
				return nil, fmt.Errorf("invalid %s: %w", name, err)
			}
			if value.Sign() < 0 {
				return nil, fmt.Errorf("negative %s: %s", name, raw)
			}
			result[name] = value
		}
	}
	delete(result, corev1.ResourceEphemeralStorage)
	if raw := template.Annotations[rootfsSizeAnnotation]; raw != "" {
		value, err := resource.ParseQuantity(raw)
		if err != nil || value.Sign() <= 0 {
			return nil, fmt.Errorf("invalid %s: %q", rootfsSizeAnnotation, raw)
		}
		result[corev1.ResourceEphemeralStorage] = value
	}
	return result, nil
}

func addResources(dst, src corev1.ResourceList) {
	for name, value := range src {
		sum := dst[name]
		sum.Add(value)
		dst[name] = sum
	}
}

func demand(podSets []api.PodSet, volumes map[string]struct{}) (corev1.ResourceList, error) {
	total := corev1.ResourceList{}
	for _, set := range podSets {
		if set.Replicas < 1 {
			return nil, fmt.Errorf("podSets.%s.replicas must be positive", set.Name)
		}
		perPod, err := podResources(set.Template)
		if err != nil {
			return nil, err
		}
		for name, value := range perPod {
			amount := value.DeepCopy()
			if name == corev1.ResourceEphemeralStorage && set.Template.Annotations[rootfsVolumeAnnotation] != "" {
				volume := set.Template.Annotations[rootfsVolumeAnnotation]
				if _, ok := volumes[volume]; ok {
					continue
				}
				volumes[volume] = struct{}{}
			} else {
				amount.Mul(int64(set.Replicas))
			}
			addResources(total, corev1.ResourceList{name: amount})
		}
	}
	return total, nil
}

func podSystemDiskUsage(podList []corev1.Pod) (resource.Quantity, error) {
	total := resource.MustParse("0")
	volumes := map[string]resource.Quantity{}
	for _, pod := range podList {
		if !activePod(pod) {
			continue
		}
		raw := pod.Annotations[rootfsSizeAnnotation]
		if raw == "" {
			continue
		}
		size, err := resource.ParseQuantity(raw)
		if err != nil || size.Sign() <= 0 {
			return total, fmt.Errorf("invalid %s on Pod %s: %q", rootfsSizeAnnotation, pod.Name, raw)
		}
		volume := pod.Annotations[rootfsVolumeAnnotation]
		if volume == "" {
			total.Add(size)
		} else if old, ok := volumes[volume]; !ok || size.Cmp(old) > 0 {
			volumes[volume] = size
		}
	}
	for _, size := range volumes {
		total.Add(size)
	}
	return total, nil
}

func quota(limits api.ResourceLimits) error {
	seen := map[corev1.ResourceName]bool{}
	for _, name := range limits.CoveredResources {
		if seen[name] {
			return fmt.Errorf("duplicate quota %s", name)
		}
		seen[name] = true
		value, ok := limits.Resources[name]
		if !ok {
			return fmt.Errorf("quota %s is required", name)
		}
		if value.Sign() <= 0 {
			return fmt.Errorf("quota %s must be positive", name)
		}
	}
	return nil
}

func fits(limits api.ResourceLimits, used, next corev1.ResourceList) (bool, error) {
	if err := quota(limits); err != nil {
		return false, err
	}
	for _, name := range limits.CoveredResources {
		limit := limits.Resources[name]
		value := next[name]
		// GPU、系统盘等按需申请，未使用的维度不占额度。
		if value.IsZero() {
			continue
		}
		remaining := limit.DeepCopy()
		remaining.Sub(used[name])
		if value.Cmp(remaining) > 0 {
			return false, nil
		}
	}
	return true, nil
}

func ValidateTemplate(group *api.AppGroup, template corev1.PodTemplateSpec) error {
	return ValidateTemplateForStart(group, template, true)
}

// 暂停或零副本可以先保存，仍检查格式以免无效的数量阻塞整组调度。
func ValidateTemplateForStart(group *api.AppGroup, template corev1.PodTemplateSpec, starting bool) error {
	amount, err := podResources(template)
	if err != nil || !starting || !QueueingEnabled(group) {
		return err
	}
	return validateRequiredResources(group.Spec.Scheduling.ResourceLimits, template, amount)
}

// CPU 和内存分别优先校验 Pod 总额，未设总额的维度仍逐容器检查。
func validateRequiredResources(limits api.ResourceLimits, template corev1.PodTemplateSpec, amount corev1.ResourceList) error {
	for _, name := range limits.CoveredResources {
		switch name {
		case corev1.ResourceCPU, corev1.ResourceMemory:
			if len(template.Spec.Containers) == 0 {
				return fmt.Errorf("Pod 模板缺少声明 resources.limits.%s 的容器", name)
			}
			if limit, ok := podLimits(&template.Spec)[name]; ok {
				if limit.Sign() <= 0 {
					return fmt.Errorf("应用组限制了 %s，Pod 模板的 spec.resources.limits.%s 必须大于 0", name, name)
				}
				continue
			}
			for _, containers := range [][]corev1.Container{template.Spec.Containers, template.Spec.InitContainers} {
				for _, container := range containers {
					if value := container.Resources.Limits[name]; value.Sign() <= 0 {
						return fmt.Errorf("应用组限制了 %s，容器 %s 必须设置大于 0 的 resources.limits.%s", name, container.Name, name)
					}
				}
			}
		case "ingress-bandwidth", "egress-bandwidth":
			key := "kubernetes.io/" + string(name)
			if value := amount[name]; template.Annotations[key] == "" || value.Sign() <= 0 {
				return fmt.Errorf("应用组限制了带宽，Pod 模板必须设置大于 0 的 %s 注解", key)
			}
		}
	}
	return nil
}

func ValidateGroup(group *api.AppGroup) error {
	policy := group.Spec.SchedulingPolicy()
	if policy.PlacementStrategy != "" && policy.PlacementStrategy != "binpack" && policy.PlacementStrategy != "spread" {
		return fmt.Errorf("unsupported placementStrategy %q", policy.PlacementStrategy)
	}
	if policy.QueueingStrategy != "" && policy.QueueingStrategy != "Disabled" && policy.QueueingStrategy != "BestEffortFIFO" && policy.QueueingStrategy != "StrictFIFO" {
		return fmt.Errorf("unsupported queueingStrategy %q", policy.QueueingStrategy)
	}
	if err := quota(policy.ResourceLimits); err != nil {
		return err
	}
	if group.Name == "image-build" {
		if !QueueingEnabled(group) {
			return fmt.Errorf("image-build requires queueing")
		}
		podLimit := policy.ResourceLimits.Resources[pods]
		if policy.QueueingStrategy != "StrictFIFO" || len(policy.ResourceLimits.CoveredResources) != 1 || policy.ResourceLimits.CoveredResources[0] != pods || podLimit.Sign() <= 0 {
			return fmt.Errorf("image-build requires StrictFIFO and a single pods quota")
		}
	}
	return nil
}
