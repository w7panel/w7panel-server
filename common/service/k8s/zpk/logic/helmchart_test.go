package logic

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/w7panel/w7panel/common/service/k8s/zpk/logic/types"
)

func TestHelmInstallJobDomainURL(t *testing.T) {
	tests := []struct {
		name        string
		moduleName  string
		ingressHost string
		envValue    string
		want        string
	}{
		{
			name:        "unbound domain uses ingress host",
			ingressHost: "site.example.test",
			envValue:    "ignored.example.test",
			want:        "site.example.test",
		},
		{
			name:       "module domain uses resolved start param",
			moduleName: "test-environment",
			envValue:   "environment.example.test",
			want:       "environment.example.test",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			manifestPackage := &types.ManifestPackage{Manifest: types.Manifest{
				Application: types.Application{
					Identifie: "test-trd",
					Name:      "test tradition",
					Type:      "tradition",
				},
				Platform: types.Platform{
					StartParams: []types.StartParams{
						{Name: "DOMAIN_URL", ValuesText: "%DOMAIN_URL%", ModuleName: tt.moduleName},
					},
				},
			}}
			packageApp := types.NewPackageApp(manifestPackage, &types.InstallOption{
				ReleaseName: "test-trd-example",
				Namespace:   "default",
				InstallId:   "test",
				IngressHost: tt.ingressHost,
				EnvKv: []types.EnvKv{
					{Name: "DOMAIN_URL", Value: tt.envValue},
				},
			})

			job := toHelmInstallJob(packageApp, nil)
			command := job.Spec.Template.Spec.Containers[0].Command[2]
			if !strings.Contains(command, "--set "+shellQuote("DOMAIN_URL="+tt.want)) {
				t.Fatalf("helm command DOMAIN_URL mismatch: %s", command)
			}
		})
	}
}

// Exercise the actual install Job: root and child values must remain independent.
func TestHelmInstallJobChildDomainAndPVC(t *testing.T) {
	for _, appType := range []string{"tradition", "helm"} {
		for _, domain := range []string{"w7bot.fan.b2.sz.w7.com", "https://api.example.test/path"} {
			t.Run(appType+"/"+domain, func(t *testing.T) {
				makeApp := func(id, module, value, pvc string) *types.PackageApp {
					return types.NewPackageApp(&types.ManifestPackage{Manifest: types.Manifest{
						Application: types.Application{Identifie: id, Name: id, Type: appType},
						Platform: types.Platform{StartParams: []types.StartParams{
							{Name: "DOMAIN_URL", ValuesText: "%DOMAIN_URL%", ModuleName: module},
							{Name: "PVC_NAME", ValuesText: "%PVC_NAME%", ModuleName: module},
						}},
					}}, &types.InstallOption{ReleaseName: "botagent", Namespace: "default", IngressHost: "own.example.test", PvcName: pvc,
						EnvKv: []types.EnvKv{{Name: "DOMAIN_URL", Value: value}, {Name: "PVC_NAME", Value: "default-volume"}},
					})
				}
				root := makeApp("botagent", "sysbox", "dependency.example.test", "default-volume")
				// Match the reported request: PVC_NAME is supplied through envKv, pvcname is empty.
				child := makeApp("w7panel_seller", "botagent", domain, "")
				child.Parent = root
				job := toHelmInstallJob(root, []*types.PackageApp{child})
				command := job.Spec.Template.Spec.Containers[0].Command[2]
				for _, value := range []string{"DOMAIN_URL=dependency.example.test", "w7panel-seller.DOMAIN_URL=" + domain, "w7panel-seller.PVC_NAME=default-volume"} {
					if !strings.Contains(command, "--set "+shellQuote(value)) {
						t.Fatalf("missing Helm value %q in command: %s", value, command)
					}
				}
				if strings.Contains(command, "w7panel-seller.DOMAIN_URL=own.example.test") {
					t.Fatal("child dependency domain overwritten by ingress")
				}
			})
		}
	}
}

// Installation and upgrade must submit one bundled Chart while retaining child values.
func TestHelmPackageJobUsesSingleBundledChart(t *testing.T) {
	for _, shellType := range []types.ShellType{types.ShellInstall, types.ShellUpgrade} {
		t.Run(string(shellType), func(t *testing.T) {
			makeApp := func(id string) *types.PackageApp {
				return types.NewPackageApp(&types.ManifestPackage{Manifest: types.Manifest{
					Application: types.Application{Identifie: id, Name: id, Type: "helm"},
					Platform: types.Platform{StartParams: []types.StartParams{
						{Name: "CUSTOM_VALUE", ValuesText: "%CUSTOM_VALUE%"},
					}},
				}}, &types.InstallOption{ReleaseName: "bundle-test", Namespace: "default", InstallId: "test", Replicas: 1,
					EnvKv: []types.EnvKv{{Name: "CUSTOM_VALUE", Value: id}},
				})
			}
			root, child := makeApp("main"), makeApp("child_app")
			child.Parent = root
			installer := &Install{pk: types.Package{Root: root, Children: []*types.PackageApp{child}}}
			item, jobs, err := installer.createHelmPackageJob(shellType)
			if err != nil {
				t.Fatal(err)
			}
			if len(jobs) != 1 {
				t.Fatalf("expected one bundled install job and log entry, got %d jobs", len(jobs))
			}
			installerJob := jobs[0]
			if installerJob.Labels["w7panel.com/group-name"] != "bundle-test" ||
				installerJob.Labels["w7panel.com/helm-install"] != "true" ||
				installerJob.Labels["w7panel.com/appgroup-namespace"] != "default" ||
				installerJob.Annotations["w7panel.com/skip-appgroup-scheduling"] != "true" ||
				installerJob.Spec.Template.Annotations["w7panel.com/skip-appgroup-scheduling"] != "true" {
				t.Fatal("the bundled installer must identify its application without joining its queue")
			}
			command := jobs[0].Spec.Template.Spec.Containers[0].Command[2]
			if !strings.Contains(command, "--set 'child-app.CUSTOM_VALUE=child_app'") {
				t.Fatalf("missing child Helm values: %s", command)
			}
			if item == nil || item.Namespace != jobs[0].Namespace || item.Name != jobs[0].Name {
				t.Fatal("installation progress must reference the root package job")
			}
		})
	}
}

func TestReleaseMetadata(t *testing.T) {
	pkg := &types.ManifestPackage{ZpkUrl: "https://example.org/zpk", Manifest: types.Manifest{Application: types.Application{
		Identifie: "my_demo", Name: "Demo", Type: "docker", Icon: "https://example.org/icon",
		Annotation: map[string]string{"w7panel.com/core-app": "true", "addon.w7panel.com/deny-delete": "true"},
	}}}
	pkg.Version.Name = "1.2.3"
	pack := types.NewPackage(pkg, []types.InstallOption{{Identifie: "my_demo"}}, "my-demo-test", "id", "default", "", "", "")
	meta := pack.PackageChartMetadata
	if meta.Icon != pkg.Manifest.Application.Icon || meta.AppVersion != "1.2.3" || meta.Home != pkg.ZpkUrl {
		t.Fatal("missing native chart fields")
	}
	want := map[string]string{"w7panel.com/title": "Demo", "w7panel.com/identifie": "my-demo", "w7panel.com/addon-type": "docker", "w7panel.com/source": "zpk", "w7panel.com/core-app": "true", "w7panel.com/static-url": "/ui/microapp/my-demo-test/index.html"}
	if len(meta.Annotations) != len(want) {
		t.Fatal(meta.Annotations)
	}
	for key, value := range want {
		if meta.Annotations[key] != value {
			t.Errorf("missing %s", key)
		}
	}
	labels := releaseLabels(pack.Root)
	if len(labels) != 2 || labels["w7panel.com/identifie"] != "my-demo" || labels["w7panel.com/source"] != "zpk" {
		t.Fatal(labels)
	}
	cmd := toHelmInstallJob(pack.Root, nil).Spec.Template.Spec.Containers[0].Command[2]
	if strings.Count(cmd, " --labels ") != 2 || !strings.Contains(cmd, "--labels w7panel.com/identifie='my-demo'") || !strings.Contains(cmd, "--labels w7panel.com/source='zpk'") {
		t.Fatal("incorrect helmgo release labels")
	}
}

func TestConsoleDeployMenuMetadata(t *testing.T) {
	const uri = "deploy://console/123/456"
	const manifest = `{"application":{"name":"Demo","identifie":"demo","front_type":["thirdparty_cd","console"]},"bindings":[{"name":"founder","support":"thirdparty_cd"},{"name":"normal","support":"thirdparty_cd"}]}`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/config2" || r.URL.Query().Get("url") != uri {
			t.Error("unexpected console request")
			http.NotFound(w, r)
			return
		}
		if err := json.NewEncoder(w).Encode(map[string]any{"code": 200, "data": map[string]string{"manifest": manifest}}); err != nil {
			t.Error(err)
		}
	}))
	defer server.Close()
	repo := NewRepo(uri, "", "")
	repo.baseConsoleUrl = server.URL + "/"
	pack, err := repo.Load()
	if err != nil {
		t.Fatal(err)
	}
	if !repo.IsConsole || pack.HelmUrl != "" || len(pack.Manifest.Application.FrontType) != 2 {
		t.Fatal("expected a direct console manifest")
	}
	app := types.NewPackageApp(pack, &types.InstallOption{Namespace: "default", ReleaseName: "demo"})
	var bindings []types.Bindings
	if err := json.Unmarshal([]byte(app.GetAnnotations()["w7panel.com/bindings"]), &bindings); err != nil || len(bindings) != 2 || bindings[0].Name != "founder" || bindings[1].Name != "normal" {
		t.Fatalf("console bindings lost: %v %v", bindings, err)
	}
	labels := app.GetLabels()
	for _, key := range []string{"w7panel.com/menu-location", "role.w7.cc/founder", "role.w7.cc/normal"} {
		if _, exists := labels[key]; exists {
			t.Errorf("unexpected menu label %q", key)
		}
	}
	if labels["w7panel.com/group-name"] != app.GetAppGroupName() || !app.SupportMicroApp() {
		t.Fatalf("console app lost its group or microapp support: %v", labels)
	}
	if app.GetServiceAnnotations()["w7panel.com/bindings"] != app.GetAnnotations()["w7panel.com/bindings"] {
		t.Fatal("console menu bindings differ between workload and Service")
	}
}
