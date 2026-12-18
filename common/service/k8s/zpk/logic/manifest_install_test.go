package logic

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/w7panel/w7panel/common/service/k8s"
	"github.com/w7panel/w7panel/common/service/k8s/appgroup"
	"github.com/w7panel/w7panel/common/service/k8s/zpk/logic/types"
	appv1 "github.com/w7panel/w7panel/k8s/pkg/apis/appgroup/v1alpha1"
	"k8s.io/client-go/rest"
)

func TestManifestChartWithoutInstallJob(t *testing.T) {
	app := func(name string) *types.PackageApp {
		pkg := &types.ManifestPackage{Manifest: types.Manifest{Application: types.Application{Identifie: name, Name: name, Type: "docker"}}}
		pkg.Manifest.Platform.Container.Image = "example.test/demo:1"
		return types.NewPackageApp(pkg, &types.InstallOption{Identifie: name, ReleaseName: "demo", Namespace: "tenant", InstallId: "attempt", Replicas: 1})
	}
	root, child := app("demo"), app("worker")
	child.Parent = root
	builder := NewHelmChart(types.Package{
		PackageChartMetadata: types.PackageChartMetadata{Name: "demo", ApiVersion: "v2", Version: "1.0.0"},
		Root:                 root, Children: []*types.PackageApp{child},
	}, types.ShellInstall)
	for _, nested := range []bool{false, true} {
		if nested {
			root.Parent = app("parent")
		}
		group, chart, err := builder.ToHelmChartWithGroup()
		if err != nil {
			t.Fatal(err)
		}
		if group.Status.Install.ID != "attempt" || group.Status.Install.Job != nil || group.Status.Install.Phase != "deploying" {
			t.Fatalf("unexpected direct install status: %+v", group.Status.Install)
		}
		names := map[string]bool{}
		for _, file := range chart.Templates {
			if strings.HasSuffix(file.Name, "-deployment.yaml") {
				names[file.Name] = true
			}
		}
		if !names["templates/demo-deployment.yaml"] || names["templates/worker-deployment.yaml"] == nested {
			t.Fatalf("nested=%v unexpected deployments %v", nested, names)
		}
	}
}

func TestFinishInstall(t *testing.T) {
	failure := errors.New("helm failed")
	for _, tc := range []struct {
		name           string
		result         error
		stale          bool
		phase, version string
	}{
		{"success", nil, false, appv1.StatusDeployed, "2"},
		{"failure", failure, false, appv1.StatusFailed, "1"},
		{"superseded", nil, true, appv1.StatusDeploying, "1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			attempt := appgroup.CreateAppGroup("demo", "tenant")
			attempt.Spec.Install = &appv1.InstallSpec{Version: "2"}
			attempt.Status.Install = appv1.InstallStatus{ID: "attempt", Phase: appv1.StatusDeploying, Version: "1"}
			saved := attempt.ClusterCopy()
			if tc.stale {
				saved.Status.Install.ID = "next"
			}
			writes := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				if r.Method == http.MethodPut {
					writes++
					if writes == 1 {
						saved.Status.Runtime.Ready = true
						w.WriteHeader(http.StatusConflict)
						w.Write([]byte(`{"kind":"Status","apiVersion":"v1","status":"Failure","reason":"Conflict","code":409}`))
						return
					}
					saved = &appv1.AppGroup{}
					if err := json.NewDecoder(r.Body).Decode(saved); err != nil {
						t.Error(err)
					}
				}
				json.NewEncoder(w).Encode(saved)
			}))
			defer server.Close()
			sdk, err := k8s.NewForRestConfig(&rest.Config{Host: server.URL}, "default")
			if err != nil {
				t.Fatal(err)
			}
			sdk.Ctx = t.Context()
			installer := NewInstall(sdk, types.Package{})
			if err = installer.finishInstall(attempt, tc.result); err != tc.result {
				t.Fatalf("unexpected error %v", err)
			}
			if saved.Status.Install.Phase != tc.phase || saved.Status.Install.Version != tc.version || saved.Status.Install.Job != nil ||
				(tc.stale && writes != 0) || (!tc.stale && (writes != 2 || !saved.Status.Runtime.Ready)) {
				t.Fatalf("writes=%d status=%+v", writes, saved.Status)
			}
		})
	}
}
