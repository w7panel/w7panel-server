package appgroup

import (
	"log/slog"
	"strings"
	"time"

	helmservice "github.com/w7panel/w7panel/common/service/helm"
	zpktypes "github.com/w7panel/w7panel/common/service/k8s/zpk/types"
	appv1 "github.com/w7panel/w7panel/k8s/pkg/apis/appgroup/v1alpha1"
	v1alpha1Types "github.com/w7panel/w7panel/k8s/pkg/apis/appgroup/v1alpha1"
	"github.com/w7panel/w7panel/k8s/pkg/client/appgroup/listers/appgroup/v1alpha1"
	v1alpha1Lister "github.com/w7panel/w7panel/k8s/pkg/client/appgroup/listers/appgroup/v1alpha1"
	"helm.sh/helm/v3/pkg/release"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	labels "k8s.io/apimachinery/pkg/labels"
)

type HelmWorkload struct {
	appGroupLister v1alpha1.AppGroupLister
	helmApi        *helmservice.Helm
	groupApi       *AppGroupApi
	queue          *EventQueue
}

func NewHelmWorkload(helm *helmservice.Helm, appGroupLister v1alpha1Lister.AppGroupLister, queue *EventQueue, groupApi *AppGroupApi) *HelmWorkload {
	if appGroupLister == nil {
		slog.Error("app group lister is nil")
		panic("app group lister is nil")
	}
	return &HelmWorkload{
		appGroupLister: appGroupLister,
		helmApi:        helm,
		queue:          queue,
		groupApi:       groupApi,
	}
}

func (h *HelmWorkload) Sync() error {

	releases, err := h.helmApi.ListRaw("default", "")
	if err != nil {
		return err
	}
	groups := map[string]*v1alpha1Types.AppGroup{}
	releasesMap := map[string]*release.Release{}
	list, err := h.appGroupLister.List(labels.Set{appv1.NamespaceLabel: "default"}.AsSelector())
	if err != nil {
		return err
	}
	for _, release := range releases {
		releasesMap[release.Name] = release
	}
	//relase 没有的，需要删除appgroup
	for _, r := range list {
		groups[r.Name] = r.LogicalCopy()
		// helm卸载会触发helm workloadmanager eventqueue 删除事件，这里不处理了
		// if _, ok := releasesMap[r.Name]; !ok {
		// 	group, err := h.appGroupLister.AppGroups(r.Namespace).Get(r.Name)
		// 	if err != nil {
		// 		slog.Warn("get app group error", "err", err)
		// 		continue
		// 	}
		// 	if group.Spec.Installation().Type == "helm" || group.Spec.Installation().Type == "zpk" {
		// 		if group.Status.Items == nil || len(r.Status.Items) == 0 {
		// 			err := h.groupApi.DeleteAppGroup(r.Namespace, group.Name)
		// 			if err != nil {
		// 				slog.Warn("delete app group error", "err", err)
		// 			}
		// 		}
		// 	}
		// }
	}
	//release 有的，但是appgroup 没有的，需要创建appgroup
	for _, release := range releases {
		group, ok := groups[release.Name]
		if !ok {
			err := h.handleWorkload(release)
			if err != nil {
				slog.Warn("handle helm workload error", "err", err)
			}
		} else if version := childPanelImageVersion(release); version != "" && group.Status.Version != version && release.Info.Status == "deployed" {
			updated := group.DeepCopy()
			if updated.Spec.Install != nil && updated.Spec.Install.Version == updated.Status.Version {
				updated.Spec.Install.Version = version
			}
			updated.Status.Version = version
			if _, err := h.groupApi.UpdateAppGroup(updated.Namespace, updated); err != nil {
				slog.Warn("sync child panel version", "err", err)
			}
		}
	}

	return nil
}

func (h *HelmWorkload) handleWorkload(release *release.Release) error {
	if release.Info.Status != "deployed" {
		return nil
	}
	group := h.releaseToAppGroup(release)
	_, err := h.groupApi.CreateGroup(group.Namespace, group)
	if err != nil {
		slog.Error("create appgroup error", "err", err)
	}
	h.resourceToQueue(release)
	return nil
}

func (h *HelmWorkload) resourceToQueue(release *release.Release) (bool, error) {
	resourceList, err := h.helmApi.BuildResourceList([]byte(release.Manifest), false)
	if err != nil {
		slog.Error("build resource list error", "err", err)
		return false, err
	}
	hasApp := false
	for _, k := range resourceList {
		kind := k.Mapping.GroupVersionKind.Kind
		if kind == "Deployment" || kind == "StatefulSet" || kind == "DaemonSet" {
			meta := metav1.ObjectMeta{
				Name:      k.Name,
				Namespace: k.Namespace,
			}
			typemeta := metav1.TypeMeta{
				Kind:       kind,
				APIVersion: "apps/v1",
			}
			event := NewK8sResourceEvent(typemeta, meta, "update", false)
			// h.queue.AddEvent(event)
			h.queue.AddAfter(event, time.Minute)
			// w := NewWorkloadWrapper(NewWorkloadMock("apps/v1", kind, k.Name, k.Namespace, release.Name))
			// h.queue.Push(w.queueKey())
			hasApp = true
		}

	}
	return hasApp, nil
}

// Rebuild the AppGroup from the stored Helm release.
func (h *HelmWorkload) releaseToAppGroup(release *release.Release) *v1alpha1Types.AppGroup {
	meta := release.Chart.Metadata
	annotations := meta.Annotations
	addonType := strings.TrimSpace(annotations[appv1.AddonTypeLabel])
	wtype := "helm"
	if annotations[zpktypes.HelmSource] == "zpk" {
		wtype = "zpk"
	}
	title := annotations[zpktypes.HelmTitle]
	if title == "" {
		title = release.Name
	}
	version := meta.AppVersion
	if childVersion := childPanelImageVersion(release); childVersion != "" {
		version = childVersion
	}
	groupSpec := appv1.AppGroupSpec{
		Identifie: release.Name, Suffix: release.Name,
		Info: appv1.EditableInfo{Name: release.Name, Title: title, Icon: meta.Icon, Description: meta.Description},
		Install: &appv1.InstallSpec{Type: wtype, Version: version, ZpkUrl: helmservice.ChartZpkURL(meta),
			HelmConfig: &appv1.HelmConfig{ChartName: annotations[zpktypes.HelmChartName], Repository: annotations[zpktypes.HelmRepositoryURL], Version: meta.Version},
			IsHelm:     wtype == "helm" || addonType == "helm"},
	}
	group := CreateAppGroup(release.Name, release.Namespace)
	group.Spec = groupSpec
	group.Status = v1alpha1Types.AppGroupStatus{
		Version: version, DeployStatus: appv1.StatusDeployed,
		Items: []v1alpha1Types.AppGroupItemStatus{},
		Ready: true,
	}
	group.Labels = map[string]string{}
	if identifie := strings.TrimSpace(annotations[appv1.IdentifieLabel]); identifie != "" {
		group.Spec.Identifie = identifie
		group.Spec.Info.Name = identifie
		group.Labels[appv1.IdentifieLabel] = identifie
	}
	if addonType != "" {
		group.Labels[appv1.AddonTypeLabel] = addonType
	}
	if group.Annotations == nil {
		group.Annotations = map[string]string{}
	}
	appv1.SetAppAttributes(annotations, group.Labels, group.Annotations)
	return group
}

func childPanelImageVersion(release *release.Release) string {
	panel, ok := release.Config["childPanel"].(map[string]interface{})
	if !ok || panel["enabled"] != true {
		return ""
	}
	if version, _ := panel["imageTag"].(string); version != "" {
		return version
	}
	image, _ := release.Config["image"].(map[string]interface{})
	version, _ := image["tag"].(string)
	return version
}

// for _, r := range releases {
// 	element := &k8s.ReleaseElement{
