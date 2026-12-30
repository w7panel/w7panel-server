package appgroup

import (
	"fmt"
	"log/slog"
	"reflect"
	"slices"
	"strings"

	appv1 "github.com/w7panel/w7panel/k8s/pkg/apis/appgroup/v1alpha1"
	"k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	appsv1lister "k8s.io/client-go/listers/apps/v1"
	networkingv1lister "k8s.io/client-go/listers/networking/v1"
)

type appGroupResourceTrackedScanner struct {
	APIVersion string
	Kind       string
	Get        func(namespace, name string) (metav1.Object, error)
	List       func(namespace string, selector labels.Selector) ([]metav1.Object, error)
	ItemStatus func(evt *K8sResourceEvent, obj metav1.Object) appv1.AppGroupItemStatus
	SyncGroup  func(evt *K8sResourceEvent, group *appgroupWrapper) error
}

type AppGroupItemResourceTracked struct {
	scanners []appGroupResourceTrackedScanner
}

func NewAppGroupItemResourceTracked() *AppGroupItemResourceTracked {
	return &AppGroupItemResourceTracked{}
}

func (d *AppGroupItemResourceTracked) RegisterScanner(scanner appGroupResourceTrackedScanner) {
	if scanner.Kind == "" || scanner.APIVersion == "" || scanner.Get == nil || scanner.List == nil {
		return
	}
	for i, existing := range d.scanners {
		if existing.Kind == scanner.Kind {
			d.scanners[i] = scanner
			return
		}
	}
	d.scanners = append(d.scanners, scanner)
}

func (d *AppGroupItemResourceTracked) RegisterWorkloads(deployment appsv1lister.DeploymentLister, statefulSet appsv1lister.StatefulSetLister, daemonSet appsv1lister.DaemonSetLister) {
	d.RegisterDeployment(deployment)
	d.RegisterStatefulSet(statefulSet)
	d.RegisterDaemonSet(daemonSet)
}

func (d *AppGroupItemResourceTracked) RegisterDeployment(lister appsv1lister.DeploymentLister) {
	if lister == nil {
		return
	}
	d.RegisterScanner(appGroupResourceTrackedScanner{
		APIVersion: "apps/v1",
		Kind:       "Deployment",
		Get: func(namespace, name string) (metav1.Object, error) {
			return lister.Deployments(namespace).Get(name)
		},
		List: func(namespace string, selector labels.Selector) ([]metav1.Object, error) {
			items, err := lister.Deployments(namespace).List(selector)
			if err != nil {
				return nil, err
			}
			result := make([]metav1.Object, 0, len(items))
			for _, item := range items {
				result = append(result, item)
			}
			return result, nil
		},
		ItemStatus: workloadAppGroupResourceTrackedItemStatus,
	})
}

func (d *AppGroupItemResourceTracked) RegisterStatefulSet(lister appsv1lister.StatefulSetLister) {
	if lister == nil {
		return
	}
	d.RegisterScanner(appGroupResourceTrackedScanner{
		APIVersion: "apps/v1",
		Kind:       "StatefulSet",
		Get: func(namespace, name string) (metav1.Object, error) {
			return lister.StatefulSets(namespace).Get(name)
		},
		List: func(namespace string, selector labels.Selector) ([]metav1.Object, error) {
			items, err := lister.StatefulSets(namespace).List(selector)
			if err != nil {
				return nil, err
			}
			result := make([]metav1.Object, 0, len(items))
			for _, item := range items {
				result = append(result, item)
			}
			return result, nil
		},
		ItemStatus: workloadAppGroupResourceTrackedItemStatus,
	})
}

func (d *AppGroupItemResourceTracked) RegisterDaemonSet(lister appsv1lister.DaemonSetLister) {
	if lister == nil {
		return
	}
	d.RegisterScanner(appGroupResourceTrackedScanner{
		APIVersion: "apps/v1",
		Kind:       "DaemonSet",
		Get: func(namespace, name string) (metav1.Object, error) {
			return lister.DaemonSets(namespace).Get(name)
		},
		List: func(namespace string, selector labels.Selector) ([]metav1.Object, error) {
			items, err := lister.DaemonSets(namespace).List(selector)
			if err != nil {
				return nil, err
			}
			result := make([]metav1.Object, 0, len(items))
			for _, item := range items {
				result = append(result, item)
			}
			return result, nil
		},
		ItemStatus: workloadAppGroupResourceTrackedItemStatus,
	})
}

func (d *AppGroupItemResourceTracked) RegisterIngress(lister networkingv1lister.IngressLister) {
	if lister == nil {
		return
	}
	d.RegisterScanner(appGroupResourceTrackedScanner{
		APIVersion: "networking.k8s.io/v1",
		Kind:       "Ingress",
		Get: func(namespace, name string) (metav1.Object, error) {
			return lister.Ingresses(namespace).Get(name)
		},
		List: func(namespace string, selector labels.Selector) ([]metav1.Object, error) {
			items, err := lister.Ingresses(namespace).List(selector)
			if err != nil {
				return nil, err
			}
			result := make([]metav1.Object, 0, len(items))
			for _, item := range items {
				result = append(result, item)
			}
			return result, nil
		},
		SyncGroup: func(evt *K8sResourceEvent, group *appgroupWrapper) error {
			return syncAppGroupDomains(evt, group, lister)
		},
	})
}

func (d *AppGroupItemResourceTracked) GetAppGroupResourceTrackedFromRO(kind, namespace, name string) (metav1.Object, error) {
	scanner, ok := d.appGroupResourceTrackedScanner(kind)
	if !ok {
		return nil, fmt.Errorf("unknown appgroup resource tracked kind: %s", kind)
	}
	return scanner.Get(namespace, name)
}

func (d *AppGroupItemResourceTracked) handleAppGroupResourceTrackedEvent(evt *K8sResourceEvent, group *appgroupWrapper) error {
	if evt.EventType == "delete" {
		obj := &evt.ObjectMeta
		return d.HandleAppGroupResourceTracked(evt, group, obj, true)
	}
	resource, err := d.GetAppGroupResourceTrackedFromRO(evt.Kind, evt.Namespace, evt.Name)
	if err != nil {
		if errors.IsNotFound(err) {
			obj := &evt.ObjectMeta
			return d.HandleAppGroupResourceTracked(evt, group, obj, true)
		}
		slog.Error("get appgroup resource tracked from ro error", "error", err)
		return nil
	}
	return d.HandleAppGroupResourceTracked(evt, group, resource, !slices.Contains(resourceGroupKeys(resource), group.Namespace+"/"+group.GroupName()))
}

func (d *AppGroupItemResourceTracked) isAppGroupResourceTrackedKind(kind string) bool {
	_, ok := d.appGroupResourceTrackedScanner(kind)
	return ok
}

func (d *AppGroupItemResourceTracked) HandleAppGroupResourceTracked(evt *K8sResourceEvent, group *appgroupWrapper, obj metav1.Object, delete bool) error {
	scanner, _ := d.appGroupResourceTrackedScanner(evt.Kind)
	item := scannerItemStatus(scanner, evt, obj)
	return d.syncAppGroupResourceTrackedWrapper(group, item, delete)
}

func (d *AppGroupItemResourceTracked) syncAppGroupResourceTrackedWrapper(group *appgroupWrapper, item appv1.AppGroupItemStatus, delete bool) error {
	if group == nil || !group.IsExists() {
		return nil
	}
	if delete {
		group.RemoveSyncedStatusItem(item)
	} else {
		group.SyncStatusItem(item)
	}
	return nil
}

func (d *AppGroupItemResourceTracked) syncAppGroupResourceTrackedDerivedState(evt *K8sResourceEvent, group *appgroupWrapper) error {
	if evt == nil {
		return nil
	}
	scanner, ok := d.appGroupResourceTrackedScanner(evt.Kind)
	if !ok || scanner.SyncGroup == nil {
		return nil
	}
	return scanner.SyncGroup(evt, group)
}

func (d *AppGroupItemResourceTracked) syncAllAppGroupResourceTrackedDerivedState(group *appgroupWrapper) error {
	for _, scanner := range d.scanners {
		if scanner.SyncGroup == nil {
			continue
		}
		if err := scanner.SyncGroup(nil, group); err != nil {
			return err
		}
	}
	return nil
}

func (d *AppGroupItemResourceTracked) scanAppGroupResourceTracked(wrapper *appgroupWrapper) (bool, error) {
	if wrapper == nil || len(d.scanners) == 0 {
		return false, nil
	}
	group := wrapper.AppGroup
	oldSpec := group.Spec.DeepCopy()
	oldStatus := group.Status.DeepCopy()
	seen := map[string]struct{}{}
	trackedKinds := map[string]struct{}{}
	for _, scanner := range d.scanners {
		trackedKinds[appGroupResourceTrackedKindKey(scanner.APIVersion, scanner.Kind)] = struct{}{}
		// Helm releases can own resources outside their release namespace.
		items, err := scanner.List(metav1.NamespaceAll, labels.Everything())
		if err != nil {
			return false, err
		}
		for _, item := range items {
			d.upsertScannedResource(wrapper, scanner.APIVersion, scanner.Kind, item, seen)
		}
	}
	pruneMissingAppGroupResourceTracked(wrapper, trackedKinds, seen)
	return !reflect.DeepEqual(*oldSpec, group.Spec) || !reflect.DeepEqual(*oldStatus, group.Status), nil
}

func (d *AppGroupItemResourceTracked) appGroupResourceTrackedScanner(kind string) (appGroupResourceTrackedScanner, bool) {
	for _, scanner := range d.scanners {
		if scanner.Kind == kind {
			return scanner, true
		}
	}
	return appGroupResourceTrackedScanner{}, false
}

func (d *AppGroupItemResourceTracked) upsertScannedResource(group *appgroupWrapper, apiVersion, kind string, obj metav1.Object, seen map[string]struct{}) {
	scanner, _ := d.appGroupResourceTrackedScanner(kind)
	if !slices.Contains(resourceGroupKeys(obj), group.Namespace+"/"+group.GroupName()) {
		return
	}
	key := appGroupResourceTrackedItemKey(apiVersion, kind, obj.GetNamespace()+"/"+obj.GetName())
	if _, ok := seen[key]; ok {
		return
	}
	seen[key] = struct{}{}
	group.SyncStatusItem(scannerItemStatus(scanner, &K8sResourceEvent{
		TypeMeta: metav1.TypeMeta{
			APIVersion: apiVersion,
			Kind:       kind,
		},
		ObjectMeta: metav1.ObjectMeta{
			Namespace: obj.GetNamespace(),
			Name:      obj.GetName(),
		},
	}, obj))
}

func pruneMissingAppGroupResourceTracked(group *appgroupWrapper, trackedKinds, seen map[string]struct{}) {
	for _, item := range group.Status.Runtime.Items {
		if _, tracked := trackedKinds[appGroupResourceTrackedKindKey(item.ApiVersion, item.Kind)]; tracked {
			if _, ok := seen[appGroupResourceTrackedItemKey(item.ApiVersion, item.Kind, itemNamespace(item.Namespace, group.Namespace)+"/"+item.Name)]; !ok {
				group.RemoveSyncedStatusItem(item)
				continue
			}
		}
	}
}

func appGroupResourceTrackedKindKey(apiVersion, kind string) string {
	return apiVersion + "/" + kind
}

func appGroupResourceTrackedItemKey(apiVersion, kind, name string) string {
	return appGroupResourceTrackedKindKey(apiVersion, kind) + "/" + name
}

func scannerItemStatus(scanner appGroupResourceTrackedScanner, evt *K8sResourceEvent, obj metav1.Object) appv1.AppGroupItemStatus {
	if scanner.ItemStatus != nil {
		return scanner.ItemStatus(evt, obj)
	}
	return appGroupResourceTrackedItemStatus(evt, obj)
}

func workloadAppGroupResourceTrackedItemStatus(evt *K8sResourceEvent, obj metav1.Object) appv1.AppGroupItemStatus {
	wrapper := NewWorkloadWrapper(obj)
	if wrapper == nil {
		return appGroupResourceTrackedItemStatus(evt, obj)
	}
	return wrapper.ToItemStatus()
}

func appGroupResourceTrackedItemStatus(evt *K8sResourceEvent, obj metav1.Object) appv1.AppGroupItemStatus {
	deployStatus := appv1.StatusDeployed
	return appv1.AppGroupItemStatus{
		Kind:              evt.Kind,
		ApiVersion:        evt.APIVersion,
		Name:              obj.GetName(),
		Namespace:         obj.GetNamespace(),
		Title:             resourceTitle(obj),
		Ready:             true,
		CreationTimestamp: obj.GetCreationTimestamp(),
		DeployStatus:      deployStatus,
	}
}

func resourceTitle(obj metav1.Object) string {
	annotations := obj.GetAnnotations()
	if annotations != nil {
		if annotations["w7panel.com/title"] != "" {
			return annotations["w7panel.com/title"]
		}
		if annotations["title"] != "" {
			return annotations["title"]
		}
	}
	return obj.GetName()
}

func itemNamespace(ns, fallback string) string {
	if ns == "" {
		return fallback
	}
	return ns
}

// Only a complete Helm ownership pair can authorize cross-namespace tracking.
func resourceGroupKeys(obj metav1.Object) []string {
	ns := obj.GetNamespace()
	a := obj.GetAnnotations()
	if explicit := a[groupNameKey]; explicit != "" && applicationGroupLabel(obj) != "" {
		return []string{ns + "/" + explicit}
	}
	if release, owner := a["meta.helm.sh/release-name"], a["meta.helm.sh/release-namespace"]; release != "" && owner != "" && owner != ns {
		name := obj.GetLabels()[groupNameKey]
		if name == "" {
			name = appv1.ClusterName(owner, release)
		}
		return []string{owner + "/" + name}
	}
	var keys []string
	for _, name := range getResourceGroupNames(obj) {
		keys = append(keys, ns+"/"+name)
	}
	return keys
}

func (d *WorkloadManager) handleAppGroupResourceTrackedEvent(evt *K8sResourceEvent, groups []*appgroupWrapper) error {
	for _, group := range groups {
		if err := d.AppGroupItemResourceTracked.handleAppGroupResourceTrackedEvent(evt, group); err != nil {
			return err
		}
		if err := d.AppGroupItemResourceTracked.syncAppGroupResourceTrackedDerivedState(evt, group); err != nil {
			return err
		}
		if group != nil && group.IsChange() {
			if _, err := d.groupApi.Persist(group); err != nil {
				return err
			}
		}
	}
	return nil
}

func (d *WorkloadManager) GetAppGroupResourceTrackedGroupWrappers(resource interface{}) []*appgroupWrapper {
	obj, ok := resource.(metav1.Object)
	if !ok {
		return nil
	}
	groupNames := resourceGroupKeys(obj)
	groups := make([]*appgroupWrapper, 0, len(groupNames))
	for _, key := range groupNames {
		ns, groupName, _ := strings.Cut(key, "/")
		group := d.groupApi.GetAppGroupWrapper(ns, groupName, appv1.AppGroupSpec{})
		if group != nil && shouldHandleAppGroupEvent(group.AppGroup) {
			groups = append(groups, group)
		}
	}
	return groups
}

const groupNameKey = appv1.GroupNameKey

func getResourceGroupName(labels map[string]string) string {
	if groupName := labels[groupNameKey]; groupName != "" {
		return groupName
	}
	return labels["group"]
}

func getResourceGroupNames(obj metav1.Object) []string {
	if obj == nil {
		return nil
	}
	name := getResourceGroupName(obj.GetLabels())
	annotations := obj.GetAnnotations()
	// Helm ownership is used only for discovering unmanaged workloads.
	if name == "" && annotations["meta.helm.sh/release-name"] != "" {
		name = appv1.ClusterName(obj.GetNamespace(), annotations["meta.helm.sh/release-name"])
	}
	// Operator-created workloads may declare their instance without a panel label.
	if name == "" && metav1.GetControllerOfNoCopy(obj) != nil {
		if instance := obj.GetLabels()["app.kubernetes.io/instance"]; instance != "" && obj.GetLabels()["app.kubernetes.io/managed-by"] != "Helm" {
			name = appv1.ClusterName(obj.GetNamespace(), instance)
		}
	}
	var names []string
	if name != "" {
		names = append(names, name)
	}
	if explicit := annotations[groupNameKey]; explicit != "" && explicit != name {
		names = append(names, explicit)
	}
	return names
}

func resourceVisibleInGroup(obj metav1.Object, groupName string) bool {
	return slices.Contains(getResourceGroupNames(obj), groupName)
}
