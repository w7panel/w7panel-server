package logic

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/w7panel/w7panel/common/service/k8s"
	"github.com/w7panel/w7panel/common/service/k8s/zpk/logic/types"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/client-go/rest"
)

func TestExecuteInstallSharedPreparation(t *testing.T) {
	var denyAppGroup atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if denyAppGroup.Load() && strings.Contains(r.URL.Path, "/appgroups/") {
			w.WriteHeader(http.StatusForbidden)
			w.Write([]byte(`{"kind":"Status","apiVersion":"v1","status":"Failure","reason":"Forbidden","code":403}`))
			return
		}
		switch r.URL.Path {
		case "/api":
			w.Write([]byte(`{"kind":"APIVersions","apiVersion":"v1","versions":["v1"]}`))
		case "/apis":
			w.Write([]byte(`{"kind":"APIGroupList","apiVersion":"v1","groups":[{"name":"w7panel.w7.com","versions":[{"groupVersion":"w7panel.w7.com/v1alpha1","version":"v1alpha1"}],"preferredVersion":{"groupVersion":"w7panel.w7.com/v1alpha1","version":"v1alpha1"}}]}`))
		case "/apis/w7panel.w7.com/v1alpha1":
			w.Write([]byte(`{"kind":"APIResourceList","apiVersion":"v1","groupVersion":"w7panel.w7.com/v1alpha1","resources":[{"name":"appgroups","kind":"AppGroup","namespaced":true,"verbs":["get"]}]}`))
		case "/api/v1":
			w.Write([]byte(`{"kind":"APIResourceList","apiVersion":"v1","groupVersion":"v1","resources":[{"name":"namespaces","kind":"Namespace","namespaced":false,"verbs":["get","create"]}]}`))
		case "/api/v1/namespaces":
			if r.Method != "POST" {
				t.Errorf("unexpected method: %s", r.Method)
			}
			w.WriteHeader(201)
			w.Write([]byte(`{"apiVersion":"v1","kind":"Namespace","metadata":{"name":"target"}}`))
		default:
			w.WriteHeader(404)
			w.Write([]byte(`{"kind":"Status","apiVersion":"v1","status":"Failure","reason":"NotFound","code":404}`))
		}
	}))
	defer server.Close()
	sdk, err := k8s.NewForRestConfig(&rest.Config{Host: server.URL}, "target")
	if err != nil {
		t.Fatal(err)
	}
	for _, helm := range []bool{false, true} {
		t.Run(map[bool]string{false: "zpk", true: "helm"}[helm], func(t *testing.T) {
			manifest := HelmManifestApp(&HelmMemory{Identifie: "shared-app", ChartName: "app", Version: "1.0.0"})
			wantName, wantNamespace := "my-app", "target"
			if !helm {
				manifest.Application.Type = "app"
			} else {
				manifest.Application.Once = true
				manifest.Platform.Container.Env = []types.Env{{Name: "HELM_NAMESPACE", Value: "helm-ns"}}
				wantName, wantNamespace = "shared-app", "target"
			}
			NewManifestSingleton().Put("shared-test", &manifest)
			called := false
			request := InstallRequest{Namespace: "target", RepoUrl: "memory://shared-test", ReleaseName: "My_APP", IngressHost: "HTTPS://EXAMPLE.COM/",
				IsTrandition: true, ZipUrl: "https://example.com/code.zip", InstallOptions: []types.InstallOption{{Identifie: "shared-app", Replicas: 1}}}
			result, err := ExecuteInstall(request, InstallExecution{SDK: sdk, InstallID: "fixed", install: func(p types.Package, name, ns string) error {
				called = true
				if name != wantName || ns != wantNamespace || p.Root.InstallId != "fixed" || p.Root.IngressHost != "example.com" || p.Root.ZipUrl != request.ZipUrl {
					t.Fatalf("unexpected package: name=%s ns=%s", name, ns)
				}
				if p.Root.BuildImageSuccessUrl != "" || p.Root.K8sToken != nil {
					t.Fatal("CRD inherited HTTP context")
				}
				return nil
			}})
			if err != nil || !called || result.ReleaseName != wantName || result.Namespace != wantNamespace || result.InstallID != "fixed" {
				t.Fatalf("%+v %v", result, err)
			}
		})
	}
	denyAppGroup.Store(true)
	called := false
	_, err = ExecuteInstall(InstallRequest{Namespace: "target", RepoUrl: "memory://shared-test", ReleaseName: "My_APP"},
		InstallExecution{SDK: sdk, install: func(types.Package, string, string) error { called = true; return nil }})
	if !apierrors.IsForbidden(err) || called {
		t.Fatalf("AppGroup lookup error did not stop install: %v, called=%v", err, called)
	}
}

func TestExecuteInstallRejectsMissingSDK(t *testing.T) {
	if _, err := ExecuteInstall(InstallRequest{}, InstallExecution{}); err == nil {
		t.Fatal("missing SDK accepted")
	}
}

func TestInstallRequestWireCompatibility(t *testing.T) {
	var request InstallRequest
	if err := json.Unmarshal([]byte(`{"namespace":"ns","repoUrl":"https://repo","releaseName":"app","installOptions":[],"ingressSeletorName":"selector","ingressClass":"higress","ingressForceHttps":true,"thirdpartyCDToken":"secret","isTrandition":true,"reinstall":true}`), &request); err != nil {
		t.Fatal(err)
	}
	if request.IngressSeletorName != "selector" || request.IngressClassName != "higress" || !request.IsTrandition || !request.Reinstall || request.ThirdpartyCDToken != "secret" {
		t.Fatalf("%+v", request)
	}
	data, err := json.Marshal(InstallResult{ReleaseName: "app", InstallID: "id", Namespace: "ns"})
	if err != nil || !strings.Contains(string(data), `"installId":"id"`) {
		t.Fatalf("%s %v", data, err)
	}
	var conflict *ArtifactInstallConflictError
	if !errors.As(&ArtifactInstallConflictError{}, &conflict) {
		t.Fatal("conflict error type lost")
	}
}

func TestInstallRequestDomain(t *testing.T) {
	tests := []struct {
		name    string
		request InstallRequest
		want    string
	}{
		{
			name: "ingress host takes precedence",
			request: InstallRequest{
				IngressHost: "request.example.test",
				InstallOptions: []types.InstallOption{{EnvKv: []types.EnvKv{
					{Name: "DOMAIN_URL", Value: "dependency.example.test"},
				}}},
			},
			want: "request.example.test",
		},
		{
			name: "domain url startup parameter",
			request: InstallRequest{InstallOptions: []types.InstallOption{{EnvKv: []types.EnvKv{
				{Name: "DOMAIN_URL", Value: "https://Plugin.Example.Test/"},
			}}}},
			want: "plugin.example.test",
		},
		{
			name: "ssl domain startup parameter",
			request: InstallRequest{InstallOptions: []types.InstallOption{{EnvKv: []types.EnvKv{
				{Name: "domain_ssl_url", Value: "plugin.example.test"},
			}}}},
			want: "plugin.example.test",
		},
		{
			name: "unresolved placeholder is skipped",
			request: InstallRequest{InstallOptions: []types.InstallOption{{EnvKv: []types.EnvKv{
				{Name: "DOMAIN_URL", Value: "%DOMAIN_URL%"},
			}}}},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := installRequestDomain(tt.request); got != tt.want {
				t.Fatalf("install request domain = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestAPIExecuteInstallPreservesDeliveryNamespaceAndInstance(t *testing.T) {
	namespaceCreates := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == "POST" && r.URL.Path == "/api/v1/namespaces" {
			namespaceCreates++
			t.Error("API installation created namespace")
		}
		if r.URL.Path == "/api/v1/namespaces/target" {
			w.Write([]byte(`{"kind":"Namespace","apiVersion":"v1","metadata":{"name":"target"}}`))
			return
		}
		w.WriteHeader(404)
		w.Write([]byte(`{"kind":"Status","apiVersion":"v1","status":"Failure","reason":"NotFound","code":404}`))
	}))
	defer server.Close()
	sdk, err := k8s.NewForRestConfig(&rest.Config{Host: server.URL, BearerToken: "api-credential"}, "target")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, chartNamespace string
		once, fail           bool
	}{{"valid", "", false, false}, {"manifest namespace ignored", "other", false, false}, {"single-instance name", "", true, false}} {
		t.Run(tc.name, func(t *testing.T) {
			manifest := HelmManifestApp(&HelmMemory{Identifie: "desktop", ChartName: "chart", Version: "1.0.0"})
			manifest.Application.Once = tc.once
			manifest.Platform.StartParams = []types.StartParams{{Name: "ACCOUNT", ValuesText: "%USERNAME%"}}
			if tc.chartNamespace != "" {
				manifest.Platform.Container.Env = []types.Env{{Name: "HELM_NAMESPACE", Value: tc.chartNamespace}}
			}
			NewManifestSingleton().Put("api-restricted", &manifest)
			called := false
			_, err := ExecuteInstall(InstallRequest{TargetUsername: "alice", Namespace: "target", ReleaseName: "app-instance", RepoUrl: "memory://api-restricted", InstallOptions: []types.InstallOption{{Identifie: "desktop", Replicas: 1, UserName: "untrusted-option"}}}, InstallExecution{SDK: sdk, install: func(pack types.Package, name, namespace string) error {
				called = true
				wantName := "app-instance"
				if tc.once {
					wantName = "desktop"
				}
				if name != wantName || namespace != "target" || pack.Root.GetKey("ACCOUNT").ValuesText != "alice" || pack.Root.GetLabels()["w7.cc/create-username"] != "alice" || pack.Root.RealToken != "" {
					t.Error("delivery identity or credentials changed")
				}
				return nil
			}})
			if (err != nil) != tc.fail || called == tc.fail {
				t.Fatalf("called=%v err=%v", called, err)
			}
		})
	}
	if namespaceCreates != 0 {
		t.Fatal("namespace created")
	}
}
