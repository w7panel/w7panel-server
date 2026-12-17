package appgroup

import (
	appv1 "github.com/w7panel/w7panel/k8s/pkg/apis/appgroup/v1alpha1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const (
	groupNameKey = "w7panel.com/group-name"
)

func getResourceGroupName(labels map[string]string) string {
	if labels == nil {
		return ""
	}
	if labels["group"] != "" {
		return labels["group"]
	}
	if labels[groupNameKey] != "" {
		return labels[groupNameKey]
	}
	if labels["w7panel.com/release-name"] != "" {
		return labels["w7panel.com/release-name"]
	}
	if labels["app.kubernetes.io/instance"] != "" {
		return labels["app.kubernetes.io/instance"]
	}
	if labels["w7panel.com/suffix"] != "" {
		return labels["w7panel.com/suffix"]
	}
	return ""
}

func getResourceGroupNames(obj metav1.Object) []string {
	if obj == nil {
		return nil
	}
	var names []string
	add := func(values ...string) {
		for _, value := range values {
			if value != "" && !containsString(names, value) {
				names = append(names, value)
			}
		}
	}
	labels := obj.GetLabels()
	if labels != nil {
		add(labels["group"], labels[groupNameKey], labels["w7panel.com/release-name"], labels["app.kubernetes.io/instance"], labels["w7panel.com/suffix"])
	}
	annotations := obj.GetAnnotations()
	if annotations != nil {
		add(annotations["meta.helm.sh/release-name"], annotations[appv1.Annotation])
	}
	return names
}

func containsString(values []string, value string) bool {
	for _, item := range values {
		if item == value {
			return true
		}
	}
	return false
}

func resourceVisibleInGroup(obj metav1.Object, groupName string) bool {
	return containsString(getResourceGroupNames(obj), groupName)
}
