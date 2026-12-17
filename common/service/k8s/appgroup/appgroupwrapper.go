package appgroup

import (
	"sort"

	v1alpha1 "github.com/w7panel/w7panel/k8s/pkg/apis/appgroup/v1alpha1"

	"github.com/samber/lo"
)

type appgroupWrapper struct {
	*v1alpha1.AppGroup
	changed       bool
	exists        bool
	deleteEnabled bool
	parent        *appgroupWrapper
}

func NewAppGroupWrapper(ag *v1alpha1.AppGroup, exists bool) *appgroupWrapper {
	return &appgroupWrapper{
		AppGroup: ag,
		exists:   exists,
	}
}

func (g *appgroupWrapper) SetParent(parent *appgroupWrapper) {
	g.parent = parent
}

func (g *appgroupWrapper) FixDeployItem(item v1alpha1.AppGroupItemStatus) {
	for in, v1 := range g.Status.DeployItems {
		for i, v := range v1.ResourceList {
			if itemNamespace(v.Namespace, g.Namespace) == itemNamespace(item.Namespace, g.Namespace) && v.Name == item.Name && v.Kind == item.Kind && v.ApiVersion == item.ApiVersion {
				if v.DeployStatus != item.DeployStatus && v.DeployStatus != v1alpha1.StatusDeployed && item.DeployStatus != v1alpha1.StatusUnknown {
					g.Status.DeployItems[in].ResourceList[i].DeployStatus = item.DeployStatus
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

func (g *appgroupWrapper) MarkDeletedJobUnknown(item v1alpha1.AppGroupItemStatus) {
	for in, deploy := range g.Status.DeployItems {
		for i, resource := range deploy.ResourceList {
			if resource.Name == item.Name && resource.Kind == "Job" && resource.ApiVersion == item.ApiVersion && resource.DeployStatus == v1alpha1.StatusDeploying {
				g.Status.DeployItems[in].ResourceList[i].DeployStatus = v1alpha1.StatusUnknown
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

func (g *appgroupWrapper) SyncStatusItem(item v1alpha1.AppGroupItemStatus) {
	g.upsertStatusItem(item)
	g.AppGroup.ComputeStatus()
	if g.parent != nil {
		g.parent.SyncStatusItem(item)
	}
}

func (g *appgroupWrapper) RemoveSyncedStatusItem(item v1alpha1.AppGroupItemStatus) {
	g.removeStatusItem(item)
	g.AppGroup.ComputeStatus()
	if g.parent != nil {
		g.parent.RemoveSyncedStatusItem(item)
	}
}

func (g *appgroupWrapper) upsertStatusItem(item v1alpha1.AppGroupItemStatus) {
	if g.Status.Items == nil {
		g.Status.Items = []v1alpha1.AppGroupItemStatus{}
	}
	for i, v := range g.Status.Items {
		if itemNamespace(v.Namespace, g.Namespace) == itemNamespace(item.Namespace, g.Namespace) && v.Name == item.Name && v.Kind == item.Kind && v.ApiVersion == item.ApiVersion {
			if v != item {
				g.Status.Items[i] = item
				g.changed = true
			}
			// A migrated group may have the right contents in the old order.
			g.prioritizeNamedItems()
			return
		}
	}
	g.Status.Items = append(g.Status.Items, item)
	g.prioritizeNamedItems()
	g.changed = true
}

func (g *appgroupWrapper) removeStatusItem(item v1alpha1.AppGroupItemStatus) {
	if !g.HasItem(item) {
		return
	}
	g.changed = true
	g.Status.Items = lo.Reject(g.Status.Items, func(i v1alpha1.AppGroupItemStatus, _ int) bool {
		return itemNamespace(i.Namespace, g.Namespace) == itemNamespace(item.Namespace, g.Namespace) && i.Name == item.Name && i.Kind == item.Kind && i.ApiVersion == item.ApiVersion
	})
}

func (g *appgroupWrapper) RemoveStatusItem(item v1alpha1.AppGroupItemStatus) {
	g.removeStatusItem(item)
	// 安装记录也移除
	for in, v1 := range g.Status.DeployItems {
		contains := lo.ContainsBy(v1.ResourceList, func(i v1alpha1.ResourceInfo) bool {
			return itemNamespace(i.Namespace, g.Namespace) == itemNamespace(item.Namespace, g.Namespace) && i.Name == item.Name && i.Kind == item.Kind && i.ApiVersion == item.ApiVersion
		})
		if contains {
			g.changed = true
			g.Status.DeployItems[in].ResourceList = lo.Reject(v1.ResourceList, func(i v1alpha1.ResourceInfo, _ int) bool {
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
	g.Status.Items = lo.Reject(g.Status.Items, func(i v1alpha1.AppGroupItemStatus, _ int) bool {
		return i.IsHelmWorkLoad
	})
}

func (g *appgroupWrapper) HasItem(item v1alpha1.AppGroupItemStatus) bool {
	contains := lo.ContainsBy(g.Status.Items, func(i v1alpha1.AppGroupItemStatus) bool {
		return itemNamespace(i.Namespace, g.Namespace) == itemNamespace(item.Namespace, g.Namespace) && i.Name == item.Name && i.Kind == item.Kind && i.ApiVersion == item.ApiVersion
	})
	return contains
}

func (g *appgroupWrapper) IsEmpty() bool {
	return g.Status.Items == nil || len(g.Status.Items) == 0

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
		return g.Status.Items[i].Name == g.Name && g.Status.Items[j].Name != g.Name
	}
	if !sort.SliceIsSorted(g.Status.Items, less) {
		sort.SliceStable(g.Status.Items, less)
		g.changed = true
	}
}
