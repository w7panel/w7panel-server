package k8s

import (
	api "github.com/w7panel/w7panel/k8s/pkg/apis/appgroup/v1alpha1"
	corev1 "k8s.io/api/core/v1"
)

const RootCABundleInitContainerName = "w7panel-root-ca-bundle"

// 旧模板仍会创建 Pod。只在读取 Pod 时回退，显式空值和 false 都以新键为准。
func podMetadataValue(values map[string]string, prefix, name string) string {
	if value, ok := values[prefix+name]; ok {
		return value
	}
	return values["w7.cc/"+name]
}

func PodRuntimeAnnotation(pod *corev1.Pod, name string) string {
	if pod == nil {
		return ""
	}
	return podMetadataValue(pod.Annotations, api.AppPrefix, name)
}

// PodGroupLabel 只用于识别已有 Pod 的分组标签，不参与调度归属判断。
func PodGroupLabel(pod *corev1.Pod) string {
	return podMetadataValue(pod.Labels, api.MetadataPrefix, "group-name")
}
