package zpk_test

import (
	"maps"
	"strings"
	"testing"

	"github.com/w7panel/w7panel/common/service/k8s/appgroup"
	zpk "github.com/w7panel/w7panel/common/service/k8s/zpk"
	logictype "github.com/w7panel/w7panel/common/service/k8s/zpk/logic/types"
	api "github.com/w7panel/w7panel/k8s/pkg/apis/appgroup/v1alpha1"
)

func TestToAppGroupInitializesManifestTypeLabel(t *testing.T) {
	app := &logictype.PackageApp{
		ManifestPackage: &logictype.ManifestPackage{Manifest: logictype.Manifest{
			Application: logictype.Application{Identifie: "demo-plugin", Type: "app-plugin"},
		}},
		InstallOption: &logictype.InstallOption{ReleaseName: "demo-plugin", Namespace: "default"},
	}

	group := zpk.ToAppGroup(app, nil)
	if got := group.Annotations[api.AddonTypeLabel]; got != "" {
		t.Fatalf("manifest type annotation = %q, want absent", got)
	}
	if got := group.Labels["w7panel.com/addon-type"]; got != "app-plugin" {
		t.Fatalf("manifest type label = %q, want app-plugin", got)
	}
}

func TestToAppGroupDefaultDomain(t *testing.T) {
	app := &logictype.PackageApp{
		ManifestPackage: &logictype.ManifestPackage{Manifest: logictype.Manifest{Application: logictype.Application{Identifie: "shop"}}},
		InstallOption:   &logictype.InstallOption{ReleaseName: "shop", Namespace: "default", IngressHost: "shop.test", IngressForceHttps: true},
	}
	group := zpk.ToAppGroup(app, nil).ClusterCopy()
	if group.GetDefaultDomain() != "https://shop.test" || group.Status.Network.Domains == nil || len(group.GetDomains()) != 0 {
		t.Fatalf("unexpected initial network status: %+v", group.Status.Network)
	}
	app.DomainGroups = []logictype.DomainBinding{{Param: "DOMAIN_URL", Host: "store.test", AutoSSL: true}}
	withJob := zpk.ToAppGroup(app, &api.InstallJobRef{Namespace: "default", Name: "shop-helm"}).ClusterCopy()
	if withJob.GetDefaultDomain() != "https://store.test" || len(withJob.GetDomains()) != 0 {
		t.Fatalf("unexpected network status for installation Job: %+v", withJob.Status.Network)
	}
	for _, annotations := range []map[string]string{group.Annotations, app.GetAnnotations()} {
		for _, key := range []string{"w7panel.com/domains", "w7panel.com/default-domain"} {
			if _, ok := annotations[key]; ok {
				t.Fatalf("legacy annotation %s", key)
			}
		}
	}
}

func TestAppGroupApplicationAndRuntimeMetadata(t *testing.T) {
	app := &logictype.PackageApp{
		ManifestPackage: &logictype.ManifestPackage{ZpkUrl: "https://example.test/info/demo", Ticket: "fixture", Manifest: logictype.Manifest{
			Application: logictype.Application{Identifie: "demo_app", Type: "docker", Icon: "demo.svg", Annotation: map[string]string{
				api.CoreAppLabel: "true", api.DenyDeleteLabel: "true",
				"w7.cc/ticket": "override", "w7panel.com/addon-record": "untrusted", "example.org/custom": "custom",
				"w7panel.com/image_version": "8.2|8.3", "w7panel.com/nginx-gateway": "true",
				"w7panel.com/version": "declared", "w7.cc/custom": "legacy", "title": "declared",
				"w7.cc/zpk-url": "declared", "w7panel.com/icon": "declared",
				"meta.helm.sh/release-name": "override", api.TicketAnnotation: "override",
				api.ParentLabel: "parent", api.AttributeAnnotation: `["extra"]`,
			}},
		}},
		InstallOption: &logictype.InstallOption{ReleaseName: "demo", Namespace: "default", InstallId: "session",
			Suffix: "abc", UserName: "alice", ServiceAccountName: "demo-runtime", IngressSeletorName: "main"},
	}
	app.ManifestPackage.Version.Name = "1.2.3"
	if err := app.Manifest.Version.UnmarshalJSON([]byte("2")); err != nil {
		t.Fatal(err)
	}
	app.Manifest.Application.FrontType = []string{"thirdparty_cd"}
	app.Manifest.Bindings = []logictype.Bindings{{Name: "admin"}, {Name: "normal"}}
	app.Manifest.Platform.Container.Ports = []logictype.Ports{{Name: "http", Port: 8080}}
	app.Manifest.Platform.StartParams = []logictype.StartParams{{Name: "SITE", ValuesText: "demo"}}
	app.Manifest.Platform.Container.Image = "nginx:alpine"
	group := zpk.ToAppGroup(app, nil)
	if group.Spec.Info.Icon != "demo.svg" || group.Spec.Installation().ZpkUrl != app.ZpkUrl || group.Spec.Identifie != "demo-app" {
		t.Fatalf("missing spec: %+v", group.Spec)
	}
	wantLabels := map[string]string{
		"app.kubernetes.io/name":           "demo-app",
		"app.kubernetes.io/instance":       "demo",
		"app.kubernetes.io/version":        "1.2.3",
		"app.kubernetes.io/created-by":     "zpk",
		"app.kubernetes.io/managed-by":     "Helm",
		"app.kubernetes.io/managed-by-sub": "w7panel",
		api.IdentifieLabel:                 "demo-app", api.AddonTypeLabel: "docker",
		api.CoreAppLabel: "true", api.DenyDeleteLabel: "true",
	}
	if !maps.Equal(group.Labels, wantLabels) {
		t.Fatalf("labels: %v", group.Labels)
	}
	wantAnnotations := map[string]string{
		"example.org/custom": "custom",
		"w7.cc/custom":       "legacy", "title": "declared",
		"w7.cc/zpk-url":                  "declared",
		api.AttributeAnnotation:          `["extra"]`,
		"addon.w7panel.com/ticket":       "fixture",
		"meta.helm.sh/release-name":      "demo",
		"meta.helm.sh/release-namespace": "default",
	}
	if group.Status.Install.ID != "session" {
		t.Fatalf("wrong attempt ID: %q", group.Status.Install.ID)
	}
	if !maps.Equal(group.Annotations, wantAnnotations) {
		t.Fatal("unexpected AppGroup annotation set")
	}
	for _, key := range []string{"core-app", "deny-delete"} {
		if group.Labels[api.MetadataPrefix+key] != "true" || group.Labels[api.AddonPrefix+key] != "" || app.GetAnnotations()[api.AddonPrefix+key] != "" || app.GetAnnotations()[api.MetadataPrefix+key] != "" || app.GetAnnotations()["w7.cc/"+key] != "" {
			t.Fatal(key)
		}
	}
	if _, ok := app.GetPodAnnotations()["example.org/custom"]; ok {
		t.Fatal("application extension leaked onto Pod")
	}
}

func TestAppGroupAnnotationOwnership(t *testing.T) {
	source := map[string]string{
		api.AddonParentAnnotation: "suite", api.AddonPrefix + "custom": "extension",
		"w7panel.com/custom": "value", "example.org/title": "custom title", "example.org/empty": "",
		"app.w7panel.com/inject-root-ca": "true",
		"w7panel.com/install-id":         "untrusted", api.TicketAnnotation: "untrusted", api.ParentRootAnnotation: "true",
		api.PanelInstallURLAnnotation: "untrusted", api.NotifyInstalledAnnotation: "true",
		"w7panel.com/ticket": "untrusted", "w7panel.com/panel-install-url": "untrusted", "w7panel.com/notify-installed": "true",
		"w7.cc/ticket": "untrusted", "w7.cc/panel-install-url": "untrusted", "w7.cc/notify-installed": "true",
		"w7panel.com/default-domain": "untrusted", "w7.cc/uninstall-crds": "untrusted",
	}
	app := &logictype.PackageApp{
		ManifestPackage: &logictype.ManifestPackage{Manifest: logictype.Manifest{
			Application: logictype.Application{Identifie: "demo", Annotation: source},
		}},
		InstallOption: &logictype.InstallOption{ReleaseName: "demo", Namespace: "tenant"},
	}
	app.Manifest.Platform.Container.Image = "nginx:alpine"
	group := zpk.ToAppGroup(app, nil)
	want := map[string]string{
		api.AddonPrefix + "custom": "extension", "example.org/title": "custom title", "example.org/empty": "",
		"meta.helm.sh/release-name": "demo", "meta.helm.sh/release-namespace": "tenant",
	}
	if !maps.Equal(group.Annotations, want) {
		t.Fatal("unexpected AppGroup annotations")
	}
	for key := range app.GetChartAnnotations() {
		if strings.HasPrefix(key, api.AddonPrefix) {
			t.Fatalf("application extension copied to Helm metadata: %s", key)
		}
	}
	app.Ticket, app.PanelUrl = "fixture", "https://panel.example.test"
	group = zpk.ToAppGroup(app, nil)
	want["addon.w7panel.com/ticket"] = app.Ticket
	want["addon.w7panel.com/panel-install-url"] = app.PanelUrl
	if !maps.Equal(group.Annotations, want) || !appgroup.NeedNotifyInstalled(group) {
		t.Fatal("only the installer may supply the ticket, URL and notification state")
	}
	for _, a := range []map[string]string{app.GetAnnotations(), app.GetServiceAnnotations(), app.GetPodAnnotations()} {
		for _, key := range []string{api.TicketAnnotation, api.PanelInstallURLAnnotation, api.NotifyInstalledAnnotation} {
			if _, found := a[key]; found {
				t.Fatalf("AppGroup callback key leaked onto another resource: %s", key)
			}
		}
	}
	group.Annotations["w7panel.com/custom"] = "changed"
	if source["w7panel.com/custom"] != "value" || source[api.TicketAnnotation] != "untrusted" {
		t.Fatal("AppGroup metadata mutated the manifest")
	}
}

func TestAppGroupExtensionAttributesAreOpaque(t *testing.T) {
	const raw = `[ "extra", "deny-delete", "extra" ]`
	source := map[string]string{api.AttributeAnnotation: raw, api.CoreAppLabel: "true", "addon.w7panel.com/official-app": "true", api.DenyDeleteLabel: "false", "w7.cc/deny-delete": "true"}
	labels, annotations := map[string]string{}, map[string]string{}
	api.SetAppAttributes(source, labels, annotations)
	if len(labels) != 1 || labels[api.CoreAppLabel] != "true" || len(annotations) != 1 || annotations[api.AttributeAnnotation] != raw {
		t.Fatalf("labels=%v annotations=%v", labels, annotations)
	}
}

func TestResourceAnnotations(t *testing.T) {
	app := &logictype.PackageApp{
		ManifestPackage: &logictype.ManifestPackage{Ticket: "private", ZpkUrl: "https://repo.test", Manifest: logictype.Manifest{
			Application: logictype.Application{Identifie: "demo", Type: "docker", Name: "Demo", Annotation: map[string]string{
				api.CoreAppLabel: "true", api.AttributeAnnotation: "[]", api.ParentLabel: "suite", "example.org/custom": "keep",
			}},
		}},
		InstallOption: &logictype.InstallOption{ReleaseName: "demo", Namespace: "default", Annotations: map[string]string{api.DenyDeleteLabel: "true", "example.org/installer": "keep"}},
	}
	deployment := zpk.ToDeployment(app)
	for _, key := range []string{"identifie", "group-name"} {
		labels := deployment.Spec.Template.Labels
		if labels["w7panel.com/"+key] == "" || labels["w7panel.com/"+key] != labels["w7.cc/"+key] || deployment.Labels["w7.cc/"+key] != "" || deployment.Spec.Selector.MatchLabels["w7.cc/"+key] != "" {
			t.Errorf("invalid Pod scheduling labels for %s", key)
		}
	}
	for _, resource := range []map[string]string{deployment.Annotations, zpk.ToService(app).Annotations, zpk.ToLoadBalancerService(app).Annotations} {
		if _, ok := resource["addon.w7panel.com/start-params"]; !ok {
			t.Error("missing workload start parameters")
		}
		if resource["w7panel.com/title"] != "Demo" || resource["addon.w7panel.com/manifest-type"] != "docker" || resource["example.org/custom"] != "" || resource["example.org/installer"] != "keep" {
			t.Fatal("missing resource metadata")
		}
		for _, key := range []string{api.AttributeAnnotation, api.CoreAppLabel, api.DenyDeleteLabel, api.ParentLabel, api.TicketAnnotation, "w7panel.com/deploy-title", "w7.cc/start-params", "w7panel.com/start-params", "w7.cc/title", "w7.cc/ticket", "w7.cc/ports", "w7.cc/zpk-url", "w7panel.com/ports"} {
			if _, ok := resource[key]; ok {
				t.Errorf("unexpected resource annotation %s", key)
			}
		}
	}
	for _, service := range []map[string]string{zpk.ToService(app).Annotations, zpk.ToLoadBalancerService(app).Annotations} {
		if service["meta.helm.sh/release-name"] != "demo" || service["meta.helm.sh/release-namespace"] != "default" {
			t.Fatal("missing Service release ownership")
		}
		for _, name := range []string{"domains", "default-domain", "ingress-config", "ingress-domains", "shells"} {
			if _, ok := service[api.MetadataPrefix+name]; ok {
				t.Errorf("unexpected Service runtime annotation %s", name)
			}
		}
	}
}

func TestShellJobsDoNotRequireScriptAnnotations(t *testing.T) {
	annotations := map[string]string{"w7.cc/shells": "[{}]", "w7panel.com/shells": "[{}]"}
	app := &logictype.PackageApp{
		ManifestPackage: &logictype.ManifestPackage{Manifest: logictype.Manifest{
			Application: logictype.Application{Identifie: "shop", Type: "docker", Annotation: annotations},
		}},
		InstallOption: &logictype.InstallOption{Namespace: "team", ReleaseName: "shop", Suffix: "abc", Annotations: annotations},
	}
	app.Manifest.Platform.Container.Image = "example.test/shop:1"
	app.Manifest.Platform.Container.Shells = []logictype.Shell{{Type: "install", Shell: "echo ready"}}
	check := func(resource string, values map[string]string) {
		t.Helper()
		for key := range annotations {
			if _, ok := values[key]; ok {
				t.Errorf("%s contains %s", resource, key)
			}
		}
	}
	check("AppGroup", zpk.ToAppGroup(app, nil).Annotations)
	check("Deployment", zpk.ToDeployment(app).Annotations)
	check("Service", zpk.ToService(app).Annotations)
	job := zpk.ToShellJob2(app, app, "install")
	if job == nil || len(job.Spec.Template.Spec.Containers) != 1 ||
		strings.Join(job.Spec.Template.Spec.Containers[0].Command, " ") != "/bin/sh -c echo ready" {
		t.Fatal("missing install command from manifest")
	}
	if job.Labels[api.GroupNameKey] != "team.shop" || job.Labels["app"] != app.GetName() ||
		job.Labels["w7panel.com/job-source"] != "appgroup" || job.Labels["w7panel.com/shell-type"] != "install" ||
		job.Labels["searchJob"] != app.GetName()+"-install" || job.Annotations[api.SkipAppGroupScheduling] != "true" {
		t.Fatal("missing install job metadata")
	}
	app.Manifest.Application.FrontType = []string{"thirdparty_cd"}
	check("MicroApp", zpk.ToMicroApp(app).Annotations)
	app.Manifest.Platform.Container.Shells = nil
	app.Manifest.Platform.Container.Image = ""
	app.Manifest.Application.Type = "helm"
	check("Helm/build", zpk.ToAppGroup(app, nil).Annotations)
}

func TestAppGroupRuntimeMetadata(t *testing.T) {
	g := &api.AppGroup{}
	g.Annotations = map[string]string{"w7panel.com/domains": `["https://old.test"]`, "w7panel.com/default-domain": "https://old.test", api.TicketAnnotation: "fixture"}
	g.Labels = map[string]string{api.AddonTypeLabel: "tradition", "w7panel.com/depends.appgroup.stale": "true"}
	g.Spec.Dependencies = []api.AppGroupDependency{{Name: "db"}}
	if g.GetDefaultDomain() != "" || len(g.GetDomains()) != 0 || !appgroup.NeedNotifyInstalled(g) {
		t.Fatal("runtime must ignore legacy domain annotations")
	}
	g.Status.Network = &api.NetworkStatus{Domains: []string{"https://new.test"}, DefaultDomain: "https://new.test"}
	if g.GetDefaultDomain() != "https://new.test" || g.GetDomains()[0] != "https://new.test" {
		t.Fatal("network status must override obsolete annotations")
	}
	g.Annotations["addon.w7panel.com/notify-installed"] = "true"
	if appgroup.NeedNotifyInstalled(g) {
		t.Fatal("duplicate notification")
	}
	if _, err := appgroup.SyncAppGroupLabels(g); err != nil {
		t.Fatal(err)
	}
	if g.Labels[api.AddonTypeLabel] != "tradition" || g.Labels["w7panel.com/depends.appgroup.db"] != "true" || g.Labels["w7panel.com/depends.appgroup.stale"] != "" {
		t.Fatal(g.Labels)
	}
	if needed, err := appgroup.NeedsSyncAppGroupLabels(g); needed || err != nil {
		t.Fatalf("not idempotent: %v", err)
	}
}

func TestAppGroupAnnotationRouting(t *testing.T) {
	app := &logictype.PackageApp{
		ManifestPackage: &logictype.ManifestPackage{Manifest: logictype.Manifest{
			Application: logictype.Application{Identifie: "demo", Annotation: map[string]string{
				"w7panel.com/core-app": "true", "w7panel.com/deny-delete": "true",
				"addon.w7panel.com/core-app": "false", "addon.w7panel.com/deny-delete": "false",
				"addon.w7panel.com/official-app": "true", "addon.w7panel.com/parent": "suite",
				"addon.w7panel.com/extra": "value", "addon.w7panel.com/app-attribute": `["extension"]`,
				"app.w7panel.com/feature": "yes", "app.w7panel.com/inject-root-ca": "false",
				"w7panel.com/inject-root-ca": "true", "app.w7panel.com/lxcfs": "true", "sysbox/rootfs-rw-layer": "[]",
				"w7panel.com/group-name": "foreign", "w7panel.com/skip-appgroup-scheduling": "true",
				"w7panel.com/template-reservations": "forged", "w7panel.com/uninstall-crds": "forged",
				"w7panel.com/title": "forged", "example.org/extra": "keep",
			}},
		}},
		InstallOption: &logictype.InstallOption{ReleaseName: "demo", Namespace: "tenant"},
	}
	app.Manifest.Platform.Container.Image = "nginx:alpine"
	group := zpk.ToAppGroup(app, nil)
	if group.Labels[api.DenyDeleteLabel] != "true" || group.Labels["addon.w7panel.com/official-app"] != "" || group.Labels[api.CoreAppLabel] != "true" || group.Labels["addon.w7panel.com/deny-delete"] != "" {
		t.Fatal(group.Labels)
	}
	want := map[string]string{"meta.helm.sh/release-name": "demo", "meta.helm.sh/release-namespace": "tenant", "addon.w7panel.com/extra": "value", "addon.w7panel.com/app-attribute": `["extension"]`, "example.org/extra": "keep", "addon.w7panel.com/official-app": "true"}
	if !maps.Equal(group.Annotations, want) {
		t.Fatal(group.Annotations)
	}
	deployment := zpk.ToDeployment(app)
	if !maps.Equal(deployment.Spec.Template.Annotations, map[string]string{
		"app.w7panel.com/feature": "yes", "app.w7panel.com/inject-root-ca": "false",
		"app.w7panel.com/lxcfs": "true", "sysbox/rootfs-rw-layer": "[]",
	}) {
		t.Fatal(deployment.Spec.Template.Annotations)
	}
	if deployment.Annotations["w7panel.com/title"] == "forged" || deployment.Annotations["addon.w7panel.com/extra"] != "" || deployment.Annotations["app.w7panel.com/feature"] != "" {
		t.Fatal(deployment.Annotations)
	}
}

func TestAppGroupFlagsOnlyUsePanelLabels(t *testing.T) {
	for _, name := range []string{"core-app", "deny-delete"} {
		key, old := "w7panel.com/"+name, "addon.w7panel.com/"+name
		for _, disabled := range []string{"false", ""} {
			source := map[string]string{key: disabled, old: "true"}
			labels, annotations := map[string]string{}, map[string]string{}
			api.SetAppAttributes(source, labels, annotations)
			if len(labels) != 0 || len(annotations) != 0 {
				t.Fatalf("disabled %s reappeared: %v %v", name, labels, annotations)
			}
			delete(source, key)
			api.SetAppAttributes(source, labels, annotations)
			if len(labels) != 0 || len(annotations) != 0 {
				t.Fatalf("legacy %s was used without migration: %v %v", name, labels, annotations)
			}
		}
	}
}
