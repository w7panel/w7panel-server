package appgroup

import (
	"maps"
	"sort"
	"strings"

	"github.com/samber/lo"
	appv1 "github.com/w7panel/w7panel/k8s/pkg/apis/appgroup/v1alpha1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func CreateAppGroup(name string, namespace string) *appv1.AppGroup {
	// 创建 AppGroup 对象
	appGroup := &appv1.AppGroup{
		TypeMeta: metav1.TypeMeta{
			Kind:       "AppGroup",
			APIVersion: "w7panel.com/v1alpha1",
		},
		ObjectMeta: metav1.ObjectMeta{
			Name:       name,
			Namespace:  namespace,
			Finalizers: []string{appGroupFinalizer},
		},
	}
	return appGroup
}

type appgroupWrapper struct {
	*appv1.AppGroup
	changed       bool
	exists        bool
	deleteEnabled bool
	parent        *appgroupWrapper
}

func NewAppGroupWrapper(ag *appv1.AppGroup, exists bool) *appgroupWrapper {
	return &appgroupWrapper{
		AppGroup: ag,
		exists:   exists,
	}
}

func (g *appgroupWrapper) SetParent(parent *appgroupWrapper) {
	g.parent = parent
}

func (g *appgroupWrapper) FixDeployItem(item appv1.AppGroupItemStatus) {
	for in, v1 := range g.Status.Install.Items {
		for i, v := range v1.Resources {
			if itemNamespace(v.Namespace, g.Namespace) == itemNamespace(item.Namespace, g.Namespace) && v.Name == item.Name && v.Kind == item.Kind && v.ApiVersion == item.ApiVersion {
				if v.Phase != item.DeployStatus && v.Phase != appv1.StatusDeployed && item.DeployStatus != appv1.StatusUnknown {
					g.Status.Install.Items[in].Resources[i].Phase = item.DeployStatus
					g.changed = true
				}
			}
		}
	}
	if g.changed || !g.exists {
		g.AppGroup.ComputeStatus()
	}

	if g.parent != nil {
		g.parent.FixDeployItem(item)
	}
}

func (g *appgroupWrapper) MarkDeletedJobUnknown(item appv1.AppGroupItemStatus) {
	for in, deploy := range g.Status.Install.Items {
		for i, resource := range deploy.Resources {
			if itemNamespace(resource.Namespace, g.Namespace) == itemNamespace(item.Namespace, g.Namespace) && resource.Name == item.Name && resource.Kind == "Job" && resource.ApiVersion == item.ApiVersion && resource.Phase == appv1.StatusDeploying {
				g.Status.Install.Items[in].Resources[i].Phase = appv1.StatusUnknown
				g.changed = true
			}
		}
	}
	if g.changed {
		g.AppGroup.ComputeStatus()
	}
	if g.parent != nil {
		g.parent.MarkDeletedJobUnknown(item)
	}
}

func (g *appgroupWrapper) SyncStatusItem(item appv1.AppGroupItemStatus) {
	g.upsertStatusItem(item)
	g.AppGroup.ComputeStatus()
	if g.parent != nil {
		g.parent.SyncStatusItem(item)
	}
}

func (g *appgroupWrapper) RemoveSyncedStatusItem(item appv1.AppGroupItemStatus) {
	g.removeStatusItem(item)
	g.AppGroup.ComputeStatus()
	if g.parent != nil {
		g.parent.RemoveSyncedStatusItem(item)
	}
}

func (g *appgroupWrapper) upsertStatusItem(item appv1.AppGroupItemStatus) {
	if g.Status.Runtime.Items == nil {
		g.Status.Runtime.Items = []appv1.AppGroupItemStatus{}
	}
	for i, v := range g.Status.Runtime.Items {
		if itemNamespace(v.Namespace, g.Namespace) == itemNamespace(item.Namespace, g.Namespace) && v.Name == item.Name && v.Kind == item.Kind && v.ApiVersion == item.ApiVersion {
			if v != item {
				g.Status.Runtime.Items[i] = item
				g.changed = true
			}
			// 即使状态相同，也要保证同名资源排在前面。
			g.prioritizeNamedItems()
			return
		}
	}
	g.Status.Runtime.Items = append(g.Status.Runtime.Items, item)
	g.prioritizeNamedItems()
	g.changed = true
}

func (g *appgroupWrapper) removeStatusItem(item appv1.AppGroupItemStatus) {
	if !g.HasItem(item) {
		return
	}
	g.changed = true
	g.Status.Runtime.Items = lo.Reject(g.Status.Runtime.Items, func(i appv1.AppGroupItemStatus, _ int) bool {
		return itemNamespace(i.Namespace, g.Namespace) == itemNamespace(item.Namespace, g.Namespace) && i.Name == item.Name && i.Kind == item.Kind && i.ApiVersion == item.ApiVersion
	})
}

func (g *appgroupWrapper) RemoveStatusItem(item appv1.AppGroupItemStatus) {
	g.removeStatusItem(item)
	// 安装记录也移除
	for in, v1 := range g.Status.Install.Items {
		contains := lo.ContainsBy(v1.Resources, func(i appv1.ResourceInfo) bool {
			return itemNamespace(i.Namespace, g.Namespace) == itemNamespace(item.Namespace, g.Namespace) && i.Name == item.Name && i.Kind == item.Kind && i.ApiVersion == item.ApiVersion
		})
		if contains {
			g.changed = true
			g.Status.Install.Items[in].Resources = lo.Reject(v1.Resources, func(i appv1.ResourceInfo, _ int) bool {
				return itemNamespace(i.Namespace, g.Namespace) == itemNamespace(item.Namespace, g.Namespace) && i.Name == item.Name && i.Kind == item.Kind && i.ApiVersion == item.ApiVersion
			})
		}

	}
	g.deleteEnabled = true
	g.AppGroup.ComputeStatus()
	if g.parent != nil {
		g.parent.RemoveStatusItem(item)
	}
}

func (g *appgroupWrapper) DelHelmItem() {
	g.changed = true
	g.Status.Runtime.Items = lo.Reject(g.Status.Runtime.Items, func(i appv1.AppGroupItemStatus, _ int) bool {
		return i.IsHelmWorkLoad
	})
}

func (g *appgroupWrapper) HasItem(item appv1.AppGroupItemStatus) bool {
	contains := lo.ContainsBy(g.Status.Runtime.Items, func(i appv1.AppGroupItemStatus) bool {
		return itemNamespace(i.Namespace, g.Namespace) == itemNamespace(item.Namespace, g.Namespace) && i.Name == item.Name && i.Kind == item.Kind && i.ApiVersion == item.ApiVersion
	})
	return contains
}

func (g *appgroupWrapper) IsEmpty() bool {
	return g.Status.Runtime.Items == nil || len(g.Status.Runtime.Items) == 0
}

func (g *appgroupWrapper) IsChange() bool {
	return g.changed || (g.parent != nil && g.parent.IsChange())
}

func (g *appgroupWrapper) IsExists() bool {
	return g.exists
}

func (g *appgroupWrapper) IsDeleteEnabled() bool {
	return g.deleteEnabled
}

// Keep the group's namesake first without changing the relative order of other items.
func (g *appgroupWrapper) prioritizeNamedItems() {
	if g.Name == "" {
		return
	}
	less := func(i, j int) bool {
		return g.Status.Runtime.Items[i].Name == g.Name && g.Status.Runtime.Items[j].Name != g.Name
	}
	if !sort.SliceIsSorted(g.Status.Runtime.Items, less) {
		sort.SliceStable(g.Status.Runtime.Items, less)
		g.changed = true
	}
}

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
