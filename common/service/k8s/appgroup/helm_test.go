package appgroup

import (
	"testing"

	helmservice "github.com/w7panel/w7panel/common/service/helm"
	"github.com/w7panel/w7panel/common/service/k8s"
	zpktypes "github.com/w7panel/w7panel/common/service/k8s/zpk/types"
	appv1 "github.com/w7panel/w7panel/k8s/pkg/apis/appgroup/v1alpha1"
	"helm.sh/helm/v3/pkg/chart"
	"helm.sh/helm/v3/pkg/release"
)

func TestReleaseToAppGroupCopiesManifestType(t *testing.T) {
	workload := &HelmWorkload{}
	group := workload.releaseToAppGroup(&release.Release{
		Name:      "rate-limit",
		Namespace: "default",
		Chart: &chart.Chart{Metadata: &chart.Metadata{
			Annotations: map[string]string{
				"addon.w7panel.com/app-attribute": `[ "extra" ]`,
				"w7panel.com/core-app":            "true",
				"addon.w7panel.com/deny-delete":   "true",
				"addon.w7panel.com/official-app":  "true",
				appv1.IdentifieLabel:              "rate-limit-plugin",
				zpktypes.HelmSource:               "zpk",
				appv1.AddonTypeLabel:              "gateway-plugin",
			},
		}},
	})

	if got := group.Annotations[appv1.AddonTypeLabel]; got != "" {
		t.Fatalf("manifest type annotation = %q, want absent", got)
	}
	if group.Labels[appv1.DenyDeleteLabel] != "" || group.Labels["w7panel.com/core-app"] != "true" || group.Labels["addon.w7panel.com/core-app"] != "" || group.Labels["addon.w7panel.com/official-app"] != "" || group.Annotations["addon.w7panel.com/app-attribute"] != `[ "extra" ]` {
		t.Fatal(group.ObjectMeta)
	}
	if group.Labels["w7panel.com/identifie"] != "rate-limit-plugin" {
		t.Fatal(group.Labels)
	}
	if got := group.Labels["w7panel.com/addon-type"]; got != "gateway-plugin" {
		t.Fatalf("manifest type label = %q, want gateway-plugin", got)
	}
}

func TestPlainHelmReleaseNameIsNotArtifactLabel(t *testing.T) {
	group := (&HelmWorkload{}).releaseToAppGroup(&release.Release{
		Name: "same-name", Namespace: "default",
		Chart: &chart.Chart{Metadata: &chart.Metadata{}},
	})
	if _, exists := group.Labels["w7panel.com/identifie"]; exists || group.Spec.Identifie != "same-name" {
		t.Fatalf("unexpected release identity: %q, labels=%v", group.Spec.Identifie, group.Labels)
	}
}

func TestReleaseIdentifieDoesNotDependOnSource(t *testing.T) {
	for _, tc := range []struct{ source, id, want string }{
		{"", "demo", "demo"},
		{"zpk", "", ""},
		{"zpk", "  ", ""},
	} {
		group := (&HelmWorkload{}).releaseToAppGroup(&release.Release{
			Name: "demo-release", Namespace: "default",
			Chart: &chart.Chart{Metadata: &chart.Metadata{Annotations: map[string]string{
				zpktypes.HelmSource: tc.source, appv1.IdentifieLabel: tc.id,
			}}},
		})
		if got, exists := group.Labels["w7panel.com/identifie"]; got != tc.want || exists != (tc.want != "") {
			t.Fatalf("source=%q id=%q labels=%v", tc.source, tc.id, group.Labels)
		}
	}
}

func TestHelmChartMetadataRecovery(t *testing.T) {
	meta := &chart.Metadata{Version: "4.1.0", AppVersion: "2.0.0", Icon: "icon", Home: "https://example.org/info", Description: "desc", Annotations: map[string]string{
		"w7panel.com/source": "zpk", "w7panel.com/addon-type": "docker", "w7panel.com/title": "demo", "w7panel.com/chart-name": "upstream", "w7panel.com/repository-url": "https://example.org/repo",
	}}
	r := &release.Release{Name: "demo", Namespace: "default", Chart: &chart.Chart{Metadata: meta}}
	h := &HelmWorkload{}
	recovered := h.releaseToAppGroup(r)
	s := recovered.Spec
	if s.Install.HelmConfig.Version != meta.Version || recovered.Status.Install.Version != meta.AppVersion {
		t.Fatal("chart and application versions must remain independent")
	}
	if s.Install.ZpkUrl != meta.Home || s.Info.Icon != meta.Icon || s.Install.Version != meta.AppVersion || s.Info.Description != meta.Description || s.Install.IsHelm || s.Install.Type != "zpk" || s.Install.HelmConfig.ChartName != "upstream" || s.Install.HelmConfig.Repository != "https://example.org/repo" {
		t.Fatal(s)
	}
	meta.Annotations = map[string]string{}
	if h.releaseToAppGroup(r).Spec.Installation().ZpkUrl != "" {
		t.Fatal("ordinary chart homepage became a ZPK URL")
	}
	meta.Annotations["w7panel.com/zpk-url"] = "explicit"
	if h.releaseToAppGroup(r).Spec.Installation().ZpkUrl != "explicit" {
		t.Fatal("lost explicit standalone address")
	}
}

func TestReleaseToAppGroupAddonMetadata(t *testing.T) {
	release := &release.Release{Name: "child", Namespace: "tenant", Chart: &chart.Chart{Metadata: &chart.Metadata{Annotations: map[string]string{
		"addon.w7panel.com/parent": "suite", "addon.w7panel.com/deny-delete": "false", "w7panel.com/deny-delete": "true",
		"addon.w7panel.com/official-app": "true", "app.w7panel.com/lxcfs": "true",
	}}}}
	group := (&HelmWorkload{}).releaseToAppGroup(release)
	if len(group.Annotations) != 0 || len(group.Labels) != 1 || group.Labels["w7panel.com/deny-delete"] != "true" {
		t.Fatal(group.ObjectMeta)
	}
}

func TestChildPanelAppGroupUsesRunningImageVersion(t *testing.T) {
	installed := &release.Release{
		Name: "child-panel", Namespace: "default",
		Chart:  &chart.Chart{Metadata: &chart.Metadata{AppVersion: "1.1.110", Annotations: map[string]string{"w7panel.com/identifie": "w7panel-offline"}}},
		Config: map[string]interface{}{"childPanel": map[string]interface{}{"enabled": true, "imageTag": "1.1.109"}},
	}
	if got := (&HelmWorkload{}).releaseToAppGroup(installed).Status.Install.Version; got != "1.1.109" {
		t.Fatalf("child panel version = %q", got)
	}
	installed.Config = map[string]interface{}{
		"childPanel": map[string]interface{}{"enabled": true},
		"image":      map[string]interface{}{"tag": "1.1.111"},
	}
	if got := (&HelmWorkload{}).releaseToAppGroup(installed).Status.Install.Version; got != "1.1.111" {
		t.Fatalf("child panel image.tag version = %q", got)
	}
	installed.Config = nil
	if got := (&HelmWorkload{}).releaseToAppGroup(installed).Status.Install.Version; got != "1.1.110" {
		t.Fatalf("regular panel version = %q", got)
	}
}

func TestHelmReleaseMatchesUpgrade(t *testing.T) {
	group := &appv1.AppGroup{Spec: appv1.AppGroupSpec{Install: &appv1.InstallSpec{Version: "1.1.112"}}}
	info := &release.Release{Info: &release.Info{Status: release.StatusDeployed}, Chart: &chart.Chart{Metadata: &chart.Metadata{AppVersion: "1.1.112"}}}
	if !helmReleaseMatchesUpgrade(group, info) {
		t.Fatal("deployed target release should confirm the missing install Job")
	}
	info.Info.Status = release.StatusFailed
	if helmReleaseMatchesUpgrade(group, info) {
		t.Fatal("failed release must not confirm the missing install Job")
	}
	info.Info.Status = release.StatusDeployed
	info.Chart.Metadata.AppVersion = "1.1.111"
	if helmReleaseMatchesUpgrade(group, info) || helmReleaseMatchesUpgrade(group, nil) {
		t.Fatal("a different or missing release must not confirm the missing install Job")
	}
}

func disabledRelease(t *testing.T) {
	sdk := k8s.NewK8sClient()
	api := helmservice.NewHelm(sdk.Sdk)

	releases, err := api.ListRaw("default", "")
	if err != nil {
		t.Errorf("error: %v", err)
	}
	for _, release := range releases {
		t.Logf("release: %v", release)
		anno := release.Chart.Metadata.Annotations
		t.Logf("annotations: %v", anno)
	}
}
