package appgroup

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"sort"

	"github.com/w7panel/w7panel/common/service/k8s"
	api "github.com/w7panel/w7panel/k8s/pkg/apis/appgroup/v1alpha1"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const pods corev1.ResourceName = "pods"

// ResourceRootfsDiskSize 是应用组持久化系统盘的容量，独立于容器本地临时存储。
const ResourceRootfsDiskSize corev1.ResourceName = "rootfs-disk-size"

const rootfsSizeAnnotation = "sysrunc.io/rootfs-disk-size"
const rootfsVolumeAnnotation = "sysrunc.io/rootfs-disk-volume"

// 一轮调度共用一份已分配量和卷记录，逐项准入时继续累加。
type groupUsage struct {
	allocated    corev1.ResourceList
	volumes      diskVolumes
	pods         []corev1.Pod
	reservations templateReservations
	invalid      bool // 已有资源的受限用量未知时只能释放名额
}

// 工作负载名只用于查找。即使名字相同，重建后的 UID 也不能继承旧控制器的 Pod。
type workloadKey struct{ kind, name string }
type workloadMembers map[workloadKey]types.UID

func (members workloadMembers) owns(ref *metav1.OwnerReference) bool {
	if ref == nil || ref.UID == "" {
		return false
	}
	version := "apps/v1"
	if ref.Kind == "Job" || ref.Kind == "CronJob" {
		version = "batch/v1"
	}
	return (ref.APIVersion == "" || ref.APIVersion == version) && members[workloadKey{ref.Kind, ref.Name}] == ref.UID
}

// 实际用量与调度共用同一条属主链。滚动更新期间新旧 ReplicaSet 都归同一个 Deployment。
func listGroupPods(ctx context.Context, reader client.Reader, group *api.AppGroup, members workloadMembers) ([]corev1.Pod, map[types.UID]types.UID, error) {
	list := &corev1.PodList{}
	if err := reader.List(ctx, list, client.InNamespace(group.Namespace)); err != nil {
		return nil, nil, err
	}
	var groupPods []corev1.Pod
	parents := map[types.UID]types.UID{}
	needSets := false
	for key := range members {
		if key.kind == "Deployment" {
			needSets = true
			break
		}
	}
	for i := range list.Items {
		pod := &list.Items[i]
		owner := metav1.GetControllerOfNoCopy(pod)
		if owner == nil {
			if SchedulingGroupName(group.Namespace, pod) == group.GroupName() {
				groupPods = append(groupPods, *pod)
			}
			continue
		}
		switch owner.Kind {
		case "ReplicaSet":
			if needSets {
				sets := &appsv1.ReplicaSetList{}
				if err := reader.List(ctx, sets, client.InNamespace(group.Namespace)); err != nil {
					return nil, nil, err
				}
				for i := range sets.Items {
					rs := &sets.Items[i]
					parent := metav1.GetControllerOfNoCopy(rs)
					if parent != nil && parent.Kind == "Deployment" && members.owns(parent) {
						members[workloadKey{"ReplicaSet", rs.Name}] = rs.UID
						parents[rs.UID] = parent.UID
					}
				}
				needSets = false
			}
		case "StatefulSet", "DaemonSet", "Job":
		default:
			continue
		}
		if members.owns(owner) {
			groupPods = append(groupPods, *pod)
		}
	}
	return groupPods, parents, nil
}

func collectUsage(ctx context.Context, reader client.Reader, group *api.AppGroup, resources []*groupedResource) (*groupUsage, error) {
	var groupPods []corev1.Pod
	limits := group.Spec.SchedulingPolicy().ResourceLimits
	covered := limits.CoveredResources
	controllers := workloadMembers{}
	for _, entry := range resources {
		switch entry.kind {
		case "DaemonSet", "Job", "Deployment", "StatefulSet":
		default:
			continue
		}
		if uid := entry.object.GetUID(); uid != "" {
			controllers[workloadKey{entry.kind, entry.object.GetName()}] = uid
		}
	}
	parents := map[types.UID]types.UID{}
	invalid := false
	if QuotaEnabled(group) {
		var err error
		groupPods, parents, err = listGroupPods(ctx, reader, group, controllers)
		if err != nil {
			return nil, err
		}
		for i := range groupPods {
			pod := &groupPods[i]
			if activePod(*pod) && pod.Annotations[rootfsSizeAnnotation] != "" && cleanStoredResources(&pod.Annotations, covered, pod.Name, ResourceRootfsDiskSize) {
				invalid = true
			}
		}
		// 保持条目顺序稳定，避免仅因 informer 返回顺序不同反复写状态。
		sort.Slice(groupPods, func(i, j int) bool { return groupPods[i].Name < groupPods[j].Name })
		retainDaemonNodes(resources, groupPods)
	}
	volumes := diskVolumes{}
	privateDisks, err := privateDisksByController(groupPods, parents, volumes)
	if err != nil {
		return nil, err
	}
	allocated := corev1.ResourceList{}
	for _, entry := range resources {
		if cleanStoredQuantities(&entry.template.Annotations, covered, entry.kind+"/"+entry.object.GetName()) {
			entry.invalid = true
			if entry.admitted > 0 {
				invalid = true
			}
		}
		if entry.admitted == 0 {
			continue
		}
		amount, err := entry.demand(entry.admitted, volumes)
		if err != nil {
			return nil, err
		}
		// 计算资源只统计已准入模板，缩容时立即释放。系统盘单独处理卷交接。
		size := amount[ResourceRootfsDiskSize]
		delete(amount, ResourceRootfsDiskSize)
		addResources(allocated, amount)
		if entry.template.Annotations[rootfsVolumeAnnotation] == "" && size.Sign() > 0 {
			uid := entry.object.GetUID()
			if uid == "" {
				uid = types.UID(entry.kind + "/" + entry.object.GetName())
			}
			if size.Cmp(privateDisks[uid]) > 0 {
				privateDisks[uid] = size
			}
		}
	}
	var total resource.Quantity
	for _, size := range privateDisks {
		total.Add(size)
	}
	for _, size := range volumes {
		total.Add(size)
	}
	if !total.IsZero() {
		allocated[ResourceRootfsDiskSize] = total
	}
	return &groupUsage{allocated: allocated, volumes: volumes, pods: groupPods, invalid: invalid}, nil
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

func controllerUID(owner *metav1.OwnerReference, parents map[types.UID]types.UID) types.UID {
	if parent := parents[owner.UID]; parent != "" {
		return parent
	}
	return owner.UID
}

// 独立盘不能跨控制器抵消。未找到控制器的 Pod 仍保留自己的盘占用。
func privateDisksByController(pods []corev1.Pod, parents map[types.UID]types.UID, volumes diskVolumes) (map[types.UID]resource.Quantity, error) {
	occupied := map[types.UID]resource.Quantity{}
	for i := range pods {
		pod := &pods[i]
		raw := pod.Annotations[rootfsSizeAnnotation]
		if !activePod(*pod) || raw == "" {
			continue
		}
		size, err := resource.ParseQuantity(raw)
		if err != nil || size.Sign() <= 0 {
			return nil, fmt.Errorf("invalid %s: %q", rootfsSizeAnnotation, raw)
		}
		if volume := pod.Annotations[rootfsVolumeAnnotation]; volume != "" {
			volumes.increase(volume, size)
			continue
		}
		uid := types.UID("pod/" + pod.Name)
		if owner := metav1.GetControllerOfNoCopy(pod); owner != nil && owner.UID != "" {
			uid = controllerUID(owner, parents)
		}
		total := occupied[uid]
		total.Add(size)
		occupied[uid] = total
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
	// 多个 term 之间是 OR，不能仅凭其中一个节点名认定调度目标。
	terms := pod.Spec.Affinity.NodeAffinity.RequiredDuringSchedulingIgnoredDuringExecution.NodeSelectorTerms
	if len(terms) != 1 {
		return ""
	}
	for _, field := range terms[0].MatchFields {
		if field.Key == "metadata.name" && field.Operator == corev1.NodeSelectorOpIn && len(field.Values) == 1 {
			return field.Values[0]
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
		if allocated := u.allocated[name]; allocated.Cmp(limit) > 0 {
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
	check := amount
	if len(u.reservations) > 0 {
		check = u.reservations.total(volumes)
		addResources(check, amount)
	}
	fit, err := fits(limits, u.allocated, check)
	if err != nil || !fit {
		return false, err
	}
	addResources(u.allocated, amount)
	u.volumes = volumes
	return true, nil
}

func (entry *groupedResource) demand(replicas int32, volumes diskVolumes) (corev1.ResourceList, error) {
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
	// 系统盘只按注解计量，容器原生资源保留各自的键。
	delete(result, ResourceRootfsDiskSize)
	if raw := template.Annotations[rootfsSizeAnnotation]; raw != "" {
		value, err := resource.ParseQuantity(raw)
		if err != nil || value.Sign() <= 0 {
			return nil, fmt.Errorf("invalid %s: %q", rootfsSizeAnnotation, raw)
		}
		result[ResourceRootfsDiskSize] = value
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

// 同一共享卷只占用最大的声明，后续申请只扣新增容量。
type diskVolumes map[string]resource.Quantity

func (v diskVolumes) increase(name string, size resource.Quantity) resource.Quantity {
	previous := v[name]
	if size.Cmp(previous) <= 0 {
		return resource.Quantity{}
	}
	v[name] = size.DeepCopy()
	delta := size.DeepCopy()
	delta.Sub(previous)
	return delta
}

func demand(podSets []api.PodSet, volumes diskVolumes) (corev1.ResourceList, error) {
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
			if name == ResourceRootfsDiskSize && set.Template.Annotations[rootfsVolumeAnnotation] != "" {
				volume := set.Template.Annotations[rootfsVolumeAnnotation]
				amount = volumes.increase(volume, value)
				if amount.IsZero() {
					continue
				}
			} else {
				amount.Mul(int64(set.Replicas))
			}
			addResources(total, corev1.ResourceList{name: amount})
		}
	}
	return total, nil
}

// 历史发布可能早于分组创建。只在本次统计副本上剔除非法值，保留原对象以便修正。
// 不受限的坏值不能拖住整组，已占用的受限项未知时禁止新增准入。
func cleanStoredQuantities(annotations *map[string]string, covered []corev1.ResourceName, object string) bool {
	return cleanStoredResources(annotations, covered, object, ResourceRootfsDiskSize, "ingress-bandwidth", "egress-bandwidth")
}

func cleanStoredResources(annotations *map[string]string, covered []corev1.ResourceName, object string, dimensions ...corev1.ResourceName) bool {
	invalid := false
	for _, name := range dimensions {
		key := "kubernetes.io/" + string(name)
		if name == ResourceRootfsDiskSize {
			key = rootfsSizeAnnotation
		}
		raw := (*annotations)[key]
		if raw == "" {
			continue
		}
		q, err := resource.ParseQuantity(raw)
		if err == nil && (q.Sign() > 0 || name != ResourceRootfsDiskSize && q.IsZero()) {
			continue
		}
		slog.Warn("分组资源声明无效", "object", object, "annotation", key, "value", raw)
		*annotations = maps.Clone(*annotations)
		delete(*annotations, key)
		invalid = invalid || slices.Contains(covered, name)
	}
	return invalid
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

func fits(limits api.ResourceLimits, allocated, next corev1.ResourceList) (bool, error) {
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
		remaining.Sub(allocated[name])
		if value.Cmp(remaining) > 0 {
			return false, nil
		}
	}
	return true, nil
}

// ValidateAdmittedPod 防止旧版本 ReplicaSet 或额外注入的容器沿用更小的资源名额。
func ValidateAdmittedPod(group *api.AppGroup, template corev1.PodTemplateSpec, pod *corev1.Pod) error {
	desired, err := podResources(template)
	if err != nil {
		return err
	}
	incoming := corev1.PodTemplateSpec{ObjectMeta: pod.ObjectMeta, Spec: pod.Spec}
	actual, err := podResources(incoming)
	if err != nil {
		return err
	}
	limits := group.Spec.Scheduling.ResourceLimits
	if err := validateRequiredResources(limits, incoming, actual); err != nil {
		return err
	}
	for _, name := range limits.CoveredResources {
		value := actual[name]
		changedDisk := name == ResourceRootfsDiskSize && value.Sign() > 0 &&
			pod.Annotations[rootfsVolumeAnnotation] != template.Annotations[rootfsVolumeAnnotation]
		if value.Cmp(desired[name]) > 0 || changedDisk {
			return fmt.Errorf("Pod 的 %s 声明超出工作负载模板已申请的额度", name)
		}
	}
	return nil
}

func ValidateTemplate(group *api.AppGroup, template corev1.PodTemplateSpec) error {
	return ValidateTemplateForStart(group, template, true)
}

// 暂停或零副本可以先保存，仍检查格式以免无效的数量阻塞整组调度。
func ValidateTemplateForStart(group *api.AppGroup, template corev1.PodTemplateSpec, starting bool) error {
	amount, err := podResources(template)
	if err != nil || !starting || !QuotaEnabled(group) {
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
			// 提前拒绝确定无法通过 Pod 校验的模板，避免父控制器持续重试。
			if k8s.PodRuntimeAnnotation(&corev1.Pod{ObjectMeta: template.ObjectMeta}, "inject-root-ca") == "true" &&
				!slices.ContainsFunc(template.Spec.InitContainers, func(c corev1.Container) bool { return c.Name == k8s.RootCABundleInitContainerName }) {
				return fmt.Errorf("应用组限制了 %s，注入根证书初始化容器时请设置 Pod 级 resources.limits.%s", name, name)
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
	if group.Spec.Network != nil {
		if err := validateDomainTemplate(group.Spec.Network.DomainTemplate); err != nil {
			return err
		}
	}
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
	// 只在保存分组时校验，避免存量小数配额阻塞整组已排队任务。
	if slices.Contains(policy.ResourceLimits.CoveredResources, pods) {
		limit := policy.ResourceLimits.Resources[pods]
		if limit.CmpInt64(limit.Value()) != 0 {
			return fmt.Errorf("并发数（pods）必须为正整数")
		}
	}
	if group.Name == api.ImageBuildGroupName {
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
