package appgroup

import (
	"fmt"

	api "github.com/w7panel/w7panel/k8s/pkg/apis/appgroup/v1alpha1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
)

const pods corev1.ResourceName = "pods"

const rootfsSizeAnnotation = "sysrunc.io/rootfs-disk-size"
const rootfsVolumeAnnotation = "sysrunc.io/rootfs-disk-volume"

func podResources(template corev1.PodTemplateSpec) (corev1.ResourceList, error) {
	result := corev1.ResourceList{pods: *resource.NewQuantity(1, resource.DecimalSI)}
	for _, container := range template.Spec.Containers {
		addResources(result, container.Resources.Limits)
	}
	for _, container := range template.Spec.InitContainers {
		addResources(result, container.Resources.Limits)
	}
	for _, name := range []corev1.ResourceName{"ingress-bandwidth", "egress-bandwidth"} {
		if raw := template.Annotations["kubernetes.io/"+string(name)]; raw != "" {
			value, err := resource.ParseQuantity(raw)
			if err != nil {
				return nil, fmt.Errorf("invalid %s: %w", name, err)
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

// TemplateNeedsValidation compares changed templates. A removed limit only
// requires validation when the current group requires that resource.
func TemplateNeedsValidation(group *api.AppGroup, old, current corev1.PodTemplateSpec) bool {
	if old.Annotations[rootfsVolumeAnnotation] != current.Annotations[rootfsVolumeAnnotation] {
		return true
	}
	before, oldErr := podResources(old)
	after, err := podResources(current)
	if oldErr != nil || err != nil {
		return true
	}
	for name, value := range after {
		if value.Cmp(before[name]) > 0 {
			return true
		}
	}
	for _, name := range group.Spec.SchedulingPolicy().ResourceLimits.CoveredResources {
		value, next := before[name], after[name]
		if requiredResource(name, isReleaseModule(group, current)) && value.Sign() > 0 && next.Sign() <= 0 {
			return true
		}
	}
	return false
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

// A release can contain modules without a GPU or bandwidth allocation.
func isReleaseModule(group *api.AppGroup, template corev1.PodTemplateSpec) bool {
	return group.Spec.Install != nil && group.Name != "" && template.Labels[groupNameKey] == group.Name
}

func requiredResource(name corev1.ResourceName, releaseModule bool) bool {
	if releaseModule && (name == "nvidia.com/gpu" || name == "ingress-bandwidth" || name == "egress-bandwidth") {
		return false
	}
	return name != corev1.ResourceEphemeralStorage && name != corev1.ResourceCPU && name != corev1.ResourceMemory
}

func fits(limits api.ResourceLimits, used, next corev1.ResourceList, releaseModule bool) (bool, error) {
	if err := quota(limits); err != nil {
		return false, err
	}
	for _, name := range limits.CoveredResources {
		limit := limits.Resources[name]
		value := next[name]
		if value.Sign() <= 0 {
			if !requiredResource(name, releaseModule) {
				continue
			}
			// A newly enabled quota can be missing on an older queued template.
			// Keep that entry waiting without failing the entire reconciliation.
			return false, nil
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
	limits := group.Spec.SchedulingPolicy().ResourceLimits
	values, err := podResources(template)
	if err != nil {
		return err
	}
	if err := quota(limits); err != nil {
		return err
	}
	for _, name := range limits.CoveredResources {
		value := values[name]
		if value.Sign() <= 0 && requiredResource(name, isReleaseModule(group, template)) {
			return fmt.Errorf("pod resource %s is required", name)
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
