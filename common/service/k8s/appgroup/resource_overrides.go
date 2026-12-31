package appgroup

import (
	"fmt"
	"strings"

	api "github.com/w7panel/w7panel/k8s/pkg/apis/appgroup/v1alpha1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/apimachinery/pkg/util/validation"
)

func supportsPodOverride(kind string) bool {
	return kind == "Deployment" || kind == "StatefulSet" || kind == "DaemonSet"
}

// 保存时和应用模板时共用同一套字段、数量校验，避免通过组配置写入其他资源或注解。
func validateResourceOverrides(group *api.AppGroup) error {
	for target, override := range group.Spec.SchedulingPolicy().ResourceOverrides {
		parts := strings.Split(target, "/")
		if len(parts) != 3 || parts[0] != group.Namespace || len(validation.IsDNS1123Subdomain(parts[2])) != 0 {
			return fmt.Errorf("资源配置目标 %q 必须为本组命名空间/类型/名称", target)
		}
		if !supportsPodOverride(parts[1]) {
			return fmt.Errorf("不支持的资源配置目标 %q", target)
		}
		if err := ApplyPodResourceOverride(&corev1.PodTemplateSpec{}, override); err != nil {
			return fmt.Errorf("%s: %w", target, err)
		}
	}
	return nil
}

// ApplyPodResourceOverride 仅修改用户明确设置或清空的 Pod 字段，不改变容器、卷和副本。
func ApplyPodResourceOverride(template *corev1.PodTemplateSpec, override api.PodResourceOverride) error {
	resources := template.Spec.Resources
	if resources == nil {
		resources = &corev1.ResourceRequirements{}
	}
	apply := func(dst *corev1.ResourceList, fields map[string]string) error {
		for key, value := range fields {
			name := corev1.ResourceName(key)
			if name != corev1.ResourceCPU && name != corev1.ResourceMemory {
				return fmt.Errorf("不支持设置 Pod 资源 %q", key)
			}
			if value == "" {
				delete(*dst, name)
				continue
			}
			q, err := resource.ParseQuantity(value)
			if err != nil || q.Sign() < 0 {
				return fmt.Errorf("无效的 Pod 资源 %s=%q", key, value)
			}
			if *dst == nil {
				*dst = corev1.ResourceList{}
			}
			(*dst)[name] = q
		}
		return nil
	}
	if err := apply(&resources.Requests, override.Requests); err != nil {
		return err
	}
	if err := apply(&resources.Limits, override.Limits); err != nil {
		return err
	}
	if len(resources.Requests)+len(resources.Limits)+len(resources.Claims) > 0 {
		template.Spec.Resources = resources
	} else {
		template.Spec.Resources = nil
	}
	for key, value := range override.Annotations {
		switch key {
		case "kubernetes.io/ingress-bandwidth", "kubernetes.io/egress-bandwidth", rootfsSizeAnnotation:
		default:
			return fmt.Errorf("不支持设置 Pod 资源注解 %q", key)
		}
		if value == "" {
			delete(template.Annotations, key)
			continue
		}
		q, err := resource.ParseQuantity(value)
		if err != nil || q.Sign() < 0 || (key == rootfsSizeAnnotation && q.IsZero()) {
			return fmt.Errorf("无效的 Pod 资源注解 %s=%q", key, value)
		}
		if template.Annotations == nil {
			template.Annotations = map[string]string{}
		}
		template.Annotations[key] = value
	}
	return nil
}
