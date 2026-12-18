package appgroup

import (
	"fmt"
	"log/slog"
	"strings"
	"time"

	helmservice "github.com/w7panel/w7panel/common/service/helm"
	zpktypes "github.com/w7panel/w7panel/common/service/k8s/zpk/types"
	appv1 "github.com/w7panel/w7panel/k8s/pkg/apis/appgroup/v1alpha1"
	v1alpha1Lister "github.com/w7panel/w7panel/k8s/pkg/client/appgroup/listers/appgroup/v1alpha1"
	"helm.sh/helm/v3/pkg/release"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
)

type HelmWorkload struct {
	appGroupLister v1alpha1Lister.AppGroupLister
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
	groups := map[string]*appv1.AppGroup{}
	list, err := h.appGroupLister.List(labels.Set{appv1.NamespaceLabel: "default"}.AsSelector())
	if err != nil {
		return err
	}
	for _, r := range list {
		groups[r.Name] = r.LogicalCopy()
	}
	for _, release := range releases {
		group, ok := groups[release.Name]
		if !ok {
			err := h.handleWorkload(release)
			if err != nil {
				slog.Warn("handle helm workload error", "err", err)
			}
		} else if version := childPanelImageVersion(release); version != "" && group.Status.Install.Version != version && release.Info.Status == "deployed" {
			updated := group.DeepCopy()
			if updated.Spec.Install != nil && updated.Spec.Install.Version == updated.Status.Install.Version {
				updated.Spec.Install.Version = version
			}
			updated.Status.Install.Version = version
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
			h.queue.AddAfter(event, time.Minute)
			hasApp = true
		}

	}
	return hasApp, nil
}

// Rebuild the AppGroup from the stored Helm release.
func (h *HelmWorkload) releaseToAppGroup(release *release.Release) *appv1.AppGroup {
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
	group.Status = appv1.AppGroupStatus{
		Install: appv1.InstallStatus{Version: version, Phase: appv1.StatusDeployed},
		Runtime: appv1.RuntimeStatus{Items: []appv1.AppGroupItemStatus{}, Ready: true},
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

// HandleSecret 在 Helm 发布记录变化时同步应用组。
func (d *WorkloadManager) HandleSecret(secret *corev1.Secret, delete bool) error {
	if secret == nil {
		return fmt.Errorf("secret is nil")
	}
	if secret.Type != HELM_SECRET_TYPE {
		return nil
	}
	if delete {
		slog.Debug("delete secret", slog.String("name", secret.Name))
		return nil
	}
	if secret.Namespace != "default" {
		return nil
	}
	err := d.helmworkload.Sync()
	if err != nil {
		slog.Error("helm sync error", "error", err)
		return err
	}
	return nil
}

func helmReleaseMatchesUpgrade(group *appv1.AppGroup, info *release.Release) bool {
	return info != nil && info.Info != nil && info.Info.Status == release.StatusDeployed && info.Chart != nil && info.Chart.Metadata != nil && info.Chart.Metadata.AppVersion == group.Spec.Installation().Version
}
