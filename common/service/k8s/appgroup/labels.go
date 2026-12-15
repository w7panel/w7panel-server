package appgroup

import (
	"maps"
	"strings"

	appv1 "github.com/w7panel/w7panel/k8s/pkg/apis/appgroup/v1alpha1"
)

// SyncDependencyLabels removes stale dependency index labels and rebuilds them
// from the desired AppGroup dependencies.
func SyncDependencyLabels(group *appv1.AppGroup) error {
	desired, err := appv1.DesiredDependencyLabels(group.Spec.Dependencies)
	if err != nil {
		return err
	}
	if group.Labels == nil {
		group.Labels = map[string]string{}
	}
	for key := range group.Labels {
		if strings.HasPrefix(key, appv1.DependencyLabelPrefix) {
			delete(group.Labels, key)
		}
	}
	for key, value := range desired {
		group.Labels[key] = value
	}
	return nil
}

// SyncAppGroupLabels reconciles all labels derived from AppGroup metadata.
// It returns true only when the resulting label set has changed.
func SyncAppGroupLabels(group *appv1.AppGroup) (bool, error) {
	if group == nil {
		return false, nil
	}
	before := maps.Clone(group.Labels)
	if err := SyncDependencyLabels(group); err != nil {
		return false, err
	}
	if group.Labels[appv1.ResourceTypeLabel] == "" {
		group.Labels[appv1.ResourceTypeLabel] = "apps"
	}
	if group.Spec.Manager == nil || group.Spec.Manager.AppGroup == "" {
		delete(group.Labels, appv1.ManagerLabel)
	} else {
		group.Labels[appv1.ManagerLabel] = group.Spec.Manager.AppGroup
	}
	return !maps.Equal(before, group.Labels), nil
}

// NeedsSyncAppGroupLabels checks whether label reconciliation is required
// without mutating the informer-owned AppGroup copy.
func NeedsSyncAppGroupLabels(group *appv1.AppGroup) (bool, error) {
	if group == nil {
		return false, nil
	}
	desiredDependencies, err := appv1.DesiredDependencyLabels(group.Spec.Dependencies)
	if err != nil {
		return false, err
	}
	for key, value := range group.Labels {
		if !strings.HasPrefix(key, appv1.DependencyLabelPrefix) {
			continue
		}
		desiredValue, exists := desiredDependencies[key]
		if !exists || desiredValue != value {
			return true, nil
		}
	}
	for key, value := range desiredDependencies {
		if group.Labels[key] != value {
			return true, nil
		}
	}
	manager := ""
	if group.Spec.Manager != nil {
		manager = group.Spec.Manager.AppGroup
	}
	return group.Labels[appv1.ResourceTypeLabel] == "" || group.Labels[appv1.ManagerLabel] != manager, nil
}
