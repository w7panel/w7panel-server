package jobgroup

import (
	"fmt"

	api "github.com/w7panel/w7panel/k8s/pkg/apis/jobgroup/v1alpha1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
)

const pods corev1.ResourceName = "pods"

func podResources(template corev1.PodTemplateSpec) (corev1.ResourceList, error) {
	result := corev1.ResourceList{pods: *resource.NewQuantity(1, resource.DecimalSI)}
	for _, container := range template.Spec.Containers {
		addResources(result, container.Resources.Limits)
	}
	initMax := corev1.ResourceList{}
	for _, container := range template.Spec.InitContainers {
		for name, value := range container.Resources.Limits {
			if old, ok := initMax[name]; !ok || value.Cmp(old) > 0 {
				initMax[name] = value.DeepCopy()
			}
		}
	}
	for name, value := range initMax {
		if current := result[name]; current.Cmp(value) < 0 {
			result[name] = value
		}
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
	return result, nil
}

func addResources(dst, src corev1.ResourceList) {
	for name, value := range src {
		sum := dst[name]
		sum.Add(value)
		dst[name] = sum
	}
}

func demand(podSets []api.PodSet) (corev1.ResourceList, error) {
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
			amount.Mul(int64(set.Replicas))
			addResources(total, corev1.ResourceList{name: amount})
		}
	}
	return total, nil
}

func quota(group api.ResourceLimit) (corev1.ResourceList, error) {
	for name, value := range group.Resources {
		if value.Sign() <= 0 {
			return nil, fmt.Errorf("quota %s must be positive", name)
		}
	}
	for _, name := range group.CoveredResources {
		if _, ok := group.Resources[name]; !ok {
			return nil, fmt.Errorf("missing quota %s", name)
		}
	}
	return group.Resources, nil
}

func fits(groups []api.ResourceLimit, used, next corev1.ResourceList) (bool, error) {
	for _, group := range groups {
		limit, err := quota(group)
		if err != nil {
			return false, err
		}
		for _, name := range group.CoveredResources {
			value := next[name]
			if value.Sign() <= 0 {
				return false, fmt.Errorf("pod resource %s is required", name)
			}
			remaining := limit[name].DeepCopy()
			remaining.Sub(used[name])
			if value.Cmp(remaining) > 0 {
				return false, nil
			}
		}
	}
	return true, nil
}

func ValidateTemplate(group *api.JobGroup, template corev1.PodTemplateSpec) error {
	values, err := podResources(template)
	if err != nil {
		return err
	}
	for _, rule := range group.Spec.ResourceLimits {
		if _, err := quota(rule); err != nil {
			return err
		}
		for _, name := range rule.CoveredResources {
			value := values[name]
			if value.Sign() <= 0 {
				return fmt.Errorf("pod resource %s is required", name)
			}
		}
	}
	return nil
}

func ValidateGroup(group *api.JobGroup) error {
	if group.Spec.PlacementStrategy != "" && group.Spec.PlacementStrategy != "binpack" && group.Spec.PlacementStrategy != "spread" {
		return fmt.Errorf("unsupported placementStrategy %q", group.Spec.PlacementStrategy)
	}
	for _, rule := range group.Spec.ResourceLimits {
		if len(rule.CoveredResources) == 0 || len(rule.Resources) == 0 {
			return fmt.Errorf("resource limit requires coveredResources and resources")
		}
		if _, err := quota(rule); err != nil {
			return err
		}
	}
	if group.Name == "image-build" {
		if !QueueingEnabled(group) {
			return fmt.Errorf("image-build requires queueing")
		}
		if group.Spec.QueueingStrategy != "StrictFIFO" || len(group.Spec.ResourceLimits) != 1 || len(group.Spec.ResourceLimits[0].CoveredResources) != 1 || group.Spec.ResourceLimits[0].CoveredResources[0] != pods || len(group.Spec.ResourceLimits[0].Resources) != 1 {
			return fmt.Errorf("image-build requires StrictFIFO and a single pods quota")
		}
	}
	return nil
}
