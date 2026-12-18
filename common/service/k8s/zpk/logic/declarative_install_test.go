package logic

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/w7panel/w7panel/common/service/k8s"
	"github.com/w7panel/w7panel/common/service/k8s/zpk/logic/types"
	"k8s.io/client-go/rest"
)

func TestDeclarativeInstallUsesSharedWorkflow(t *testing.T) {
	var userReads, permissionReads atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/apis/w7panel.com/v1alpha1/users/alice":
			userReads.Add(1)
			fmt.Fprint(w, `{"apiVersion":"w7panel.com/v1alpha1","kind":"User","metadata":{"name":"alice","uid":"original"},"spec":{"permissionName":"normal"}}`)
			return
		case "/apis/w7panel.com/v1alpha1/permissions/normal":
			permissionReads.Add(1)
			fmt.Fprint(w, `{"apiVersion":"w7panel.com/v1alpha1","kind":"Permission","metadata":{"name":"normal"}}`)
			return
		}
		w.WriteHeader(404)
		fmt.Fprint(w, `{"kind":"Status","apiVersion":"v1","reason":"NotFound","code":404}`)
	}))
	defer server.Close()
	sdk, err := k8s.NewForRestConfig(&rest.Config{Host: server.URL}, "target")
	if err != nil {
		t.Fatal(err)
	}
	manifest := HelmManifestApp(&HelmMemory{Identifie: "desktop", ChartName: "chart", Version: "1.0.0"})
	manifest.Application.Once = true
	manifest.Platform.StartParams = []types.StartParams{{Name: "ACCOUNT", ValuesText: "%USERNAME%"}}
	NewManifestSingleton().Put("declared-app", &manifest)
	for _, tc := range []struct {
		name, release, version string
		fail                   bool
	}{
		{"valid", "desktop", "1.0.0", false},
		{"missing root rejected", "desktop", "1.0.0", true},
		{"source owns version selection", "desktop", "2.0.0", false},
		{"singleton name is resolved by ZPK", "other", "1.0.0", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			called := false
			userReads.Store(0)
			permissionReads.Store(0)
			options := []types.InstallOption{{Identifie: "desktop", Replicas: 2}}
			if tc.fail {
				options = nil
			}
			_, err := ExecuteInstall(InstallRequest{Namespace: "target", ReleaseName: tc.release, RepoUrl: "memory://declared-app", TargetUsername: "untrusted", InstallOptions: options}, InstallExecution{
				SDK: sdk, User: &InstallUser{Name: "alice", UID: "original"}, TargetVersion: tc.version,
				RootAnnotations: map[string]string{"w7panel.com/addon-record": "source"},
				install: func(pack types.Package, name, ns string) error {
					called = true
					if name != "desktop" || ns != "target" || pack.Root.Replicas != 2 || pack.Root.GetAnnotations()["w7panel.com/addon-record"] != "source" || pack.Root.GetKey("ACCOUNT").ValuesText != "alice" || pack.Root.ServiceAccountName != "default" || pack.Root.RealToken != "" || pack.Root.K8sToken != nil || pack.Root.BuildImageSuccessUrl != "" {
						t.Fatalf("explicit options or identity lost: %#v", pack.Root)
					}
					return nil
				},
			})
			if userReads.Load() != 1 || permissionReads.Load() != 1 {
				t.Fatalf("identity resolved repeatedly: user=%d permission=%d", userReads.Load(), permissionReads.Load())
			}
			if (err != nil) != tc.fail || called == tc.fail {
				t.Fatalf("called=%v err=%v", called, err)
			}
		})
	}
}

func TestResolveInstallIdentityBinding(t *testing.T) {
	if identity, err := resolveInstallIdentity(context.Background(), nil, "", "", ""); err != nil || identity != (installIdentity{}) {
		t.Fatalf("anonymous install: %v %v", identity, err)
	}
	if _, err := resolveInstallIdentity(context.Background(), nil, "", "", "123"); err == nil {
		t.Fatal("buyer without user accepted")
	}
	for _, tc := range []struct {
		name, uid, buyer, cloudID, openid string
		fail                              bool
	}{
		{"bound user", "original", "", "", "", false},
		{"recreated user", "replacement", "123", "123", "openid", true},
		{"wrong buyer", "original", "456", "123", "openid", true},
		{"missing cloud binding", "original", "123", "123", "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch r.URL.Path {
				case "/apis/w7panel.com/v1alpha1/users/alice":
					fmt.Fprintf(w, `{"apiVersion":"w7panel.com/v1alpha1","kind":"User","metadata":{"name":"alice","uid":%q},"spec":{"cloudId":%q,"cloudOpenid":%q,"permissionName":"normal"}}`, tc.uid, tc.cloudID, tc.openid)
				case "/apis/w7panel.com/v1alpha1/permissions/normal":
					fmt.Fprint(w, `{"apiVersion":"w7panel.com/v1alpha1","kind":"Permission","metadata":{"name":"normal"}}`)
				default:
					t.Errorf("unexpected request %s", r.URL.Path)
					w.WriteHeader(404)
				}
			}))
			defer server.Close()
			sdk, err := k8s.NewForRestConfig(&rest.Config{Host: server.URL}, "target")
			if err != nil {
				t.Fatal(err)
			}
			identity, err := resolveInstallIdentity(context.Background(), sdk, "alice", "original", tc.buyer)
			if (err != nil) != tc.fail {
				t.Fatalf("identity=%v err=%v", identity, err)
			}
			if !tc.fail && (identity.Username != "alice" || identity.ServiceAccountName != "normal" || identity.CloudAccessToken != "") {
				t.Fatal(identity)
			}
		})
	}
}

func TestExecuteInstallRejectsInvalidUserBeforeLoadingArtifact(t *testing.T) {
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		t.Errorf("unexpected request %s", r.URL.Path)
		w.WriteHeader(500)
	}))
	defer server.Close()
	sdk, err := k8s.NewForRestConfig(&rest.Config{Host: server.URL}, "target")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		user  *InstallUser
		buyer string
	}{
		{&InstallUser{Name: "alice"}, ""}, {&InstallUser{}, "123"}, {&InstallUser{UID: "original"}, ""},
	} {
		_, err := ExecuteInstall(InstallRequest{RepoUrl: server.URL, Namespace: "target", ReleaseName: "app", BuyerConsoleUID: tc.buyer}, InstallExecution{SDK: sdk, User: tc.user})
		var auth *InstallAuthorizationError
		if !errors.As(err, &auth) {
			t.Fatalf("want safe authorization error, got %v", err)
		}
	}
	if requests != 0 {
		t.Fatal("invalid identity performed network requests")
	}
}

func TestShouldUpdateArtifact(t *testing.T) {
	tests := []struct {
		name      string
		target    string
		installed string
		available string
		want      bool
	}{
		{name: "latest advances", target: "latest", installed: "1.0.0", available: "2.0.0", want: true},
		{name: "latest does not downgrade", installed: "2.0.0", available: "1.0.0", want: false},
		{name: "latest same version", target: "latest", installed: "2.0.0", available: "v2.0.0", want: false},
		{name: "fixed version differs", target: "1.0.0", installed: "2.0.0", available: "1.0.0", want: true},
		{name: "fixed version same", target: "2.0.0", installed: "2.0.0", available: "2.0.0", want: false},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := shouldUpdateArtifact(test.target, test.installed, test.available); got != test.want {
				t.Fatalf("shouldUpdateArtifact(%q, %q, %q) = %v, want %v", test.target, test.installed, test.available, got, test.want)
			}
		})
	}
}

func TestExecuteInstallOwnsUpdateDecision(t *testing.T) {
	for _, tc := range []struct {
		name, current, target, candidate string
		unchanged, reapply               bool
	}{
		{"same version configuration", "2.0.0", "2.0.0", "2.0.0", false, true},
		{"same version configuration", "2.0.0", "2.0.0", "2.0.0", false, true},
		{"latest advances", "1.0.0", "latest", "2.0.0", false, false},
		{"latest equal", "2.0.0", "latest", "2.0.0", true, false},
		{"latest older", "2.0.0", "", "1.0.0", true, false},
		{"fixed rollback", "3.0.0", "2.0.0", "2.0.0", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sourceReads, installCalls := 0, 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch r.URL.Path {
				case "/api":
					fmt.Fprint(w, `{"kind":"APIVersions","apiVersion":"v1","versions":["v1"]}`)
				case "/apis":
					fmt.Fprint(w, `{"kind":"APIGroupList","apiVersion":"v1","groups":[{"name":"w7panel.com","versions":[{"groupVersion":"w7panel.com/v1alpha1","version":"v1alpha1"}],"preferredVersion":{"groupVersion":"w7panel.com/v1alpha1","version":"v1alpha1"}}]}`)
				case "/apis/w7panel.com/v1alpha1":
					fmt.Fprint(w, `{"kind":"APIResourceList","apiVersion":"v1","groupVersion":"w7panel.com/v1alpha1","resources":[{"name":"appgroups","kind":"AppGroup","namespaced":false,"verbs":["get"]}]}`)
				case "/api/v1":
					fmt.Fprint(w, `{"kind":"APIResourceList","apiVersion":"v1","groupVersion":"v1","resources":[]}`)
				case "/apis/w7panel.com/v1alpha1/appgroups/target.demo":
					fmt.Fprintf(w, `{"apiVersion":"w7panel.com/v1alpha1","kind":"AppGroup","metadata":{"name":"target.demo","labels":{"w7panel.com/namespace":"target","w7panel.com/resource-type":"batch"}},"status":{"install":{"version":%q}}}`, tc.current)
				case "/artifact":
					sourceReads++
					if r.URL.Query().Get("is_upgrade") != "1" || r.URL.Query().Get("cur_version") != tc.current {
						t.Errorf("missing update context: %s", r.URL.RawQuery)
					}
					wantTarget := tc.target
					if wantTarget == "latest" {
						wantTarget = ""
					}
					if r.URL.Query().Get("version") != wantTarget {
						t.Errorf("target query = %q", r.URL.Query().Get("version"))
					}
					fmt.Fprintf(w, `{"data":{"manifest":"application:\n  identifie: demo\n  type: app\nplatform:\n  depends:\n    - identifie: required\n      required: true\n","version":{"name":%q},"install_formulas":[{"name":"required","required":true}]}}`, tc.candidate)
				default:
					w.WriteHeader(404)
					fmt.Fprint(w, `{"kind":"Status","apiVersion":"v1","reason":"NotFound","code":404}`)
				}
			}))
			defer server.Close()
			sdk, err := k8s.NewForRestConfig(&rest.Config{Host: server.URL}, "target")
			if err != nil {
				t.Fatal(err)
			}
			execute := UpdateInstall
			if tc.reapply {
				execute = ExecuteInstall
			}
			result, err := execute(InstallRequest{RepoUrl: server.URL + "/artifact", ReleaseName: "demo", Namespace: "target", InstallOptions: []types.InstallOption{{Identifie: "demo", Replicas: 1}}}, InstallExecution{
				SDK: sdk, User: &InstallUser{}, TargetVersion: tc.target,
				install: func(pack types.Package, _ string, _ string) error {
					if pack.Root.ManifestPackage.Children["required"] == nil {
						t.Fatal("fixture did not declare required child")
					}
					if len(pack.Children) != 0 {
						t.Fatal("missing child option was automatically supplied")
					}
					installCalls++
					return nil
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			if result.Unchanged != tc.unchanged || result.Version != tc.candidate || sourceReads != 1 {
				t.Fatalf("result=%+v loads=%d", result, sourceReads)
			}
			wantCalls := 1
			if tc.unchanged {
				wantCalls = 0
			}
			if installCalls != wantCalls {
				t.Fatalf("install calls=%d want %d", installCalls, wantCalls)
			}
		})
	}
}

func TestDeclarativeResolvedNameAllowsExistingApplications(t *testing.T) {
	for _, tc := range []struct {
		name, owner, deletion string
		anonymous             bool
	}{
		{name: "unowned singleton"},
		{name: "other declaration", owner: "other"},
		{name: "same declaration", owner: "current"},
		{name: "deleting target", owner: "current", deletion: "2026-12-03T00:00:00Z"},
		{name: "HTTP compatibility", anonymous: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var actualReads atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch r.URL.Path {
				case "/api":
					fmt.Fprint(w, `{"kind":"APIVersions","apiVersion":"v1","versions":["v1"]}`)
					return
				case "/apis":
					fmt.Fprint(w, `{"kind":"APIGroupList","apiVersion":"v1","groups":[{"name":"w7panel.com","versions":[{"groupVersion":"w7panel.com/v1alpha1","version":"v1alpha1"}],"preferredVersion":{"groupVersion":"w7panel.com/v1alpha1","version":"v1alpha1"}}]}`)
					return
				case "/apis/w7panel.com/v1alpha1":
					fmt.Fprint(w, `{"kind":"APIResourceList","apiVersion":"v1","groupVersion":"w7panel.com/v1alpha1","resources":[{"name":"appgroups","kind":"AppGroup","namespaced":false,"verbs":["get"]}]}`)
					return
				}

				if r.URL.Path == "/apis/w7panel.com/v1alpha1/appgroups/target.actual" {
					actualReads.Add(1)
					deletion := ""
					if tc.deletion != "" {
						deletion = fmt.Sprintf(",\"deletionTimestamp\":%q", tc.deletion)
					}
					fmt.Fprintf(w, `{"apiVersion":"w7panel.com/v1alpha1","kind":"AppGroup","metadata":{"name":"actual","namespace":"target","annotations":{"addon.w7panel.com/owner":%q}%s},"spec":{"version":"1.0.0"}}`, tc.owner, deletion)
					return
				}
				w.WriteHeader(404)
				fmt.Fprint(w, `{"kind":"Status","apiVersion":"v1","reason":"NotFound","code":404}`)
			}))
			defer server.Close()
			sdk, err := k8s.NewForRestConfig(&rest.Config{Host: server.URL}, "target")
			if err != nil {
				t.Fatal(err)
			}
			manifest := HelmManifestApp(&HelmMemory{Identifie: "actual", ChartName: "chart", Version: "2.0.0"})
			manifest.Application.Once = true
			NewManifestSingleton().Put("resolved-owner-test", &manifest)
			called := false
			execution := InstallExecution{SDK: sdk, install: func(_ types.Package, name, namespace string) error {
				if name != "actual" || namespace != "target" {
					t.Fatalf("unexpected install target: %s/%s", namespace, name)
				}
				called = true
				return nil
			}}
			if !tc.anonymous {
				execution.RootAnnotations = map[string]string{"w7panel.com/addon-record": "source"}
			}
			_, err = ExecuteInstall(InstallRequest{Namespace: "target", ReleaseName: "requested", RepoUrl: "memory://resolved-owner-test", InstallOptions: []types.InstallOption{{Identifie: "actual", Replicas: 1}}}, execution)
			if err != nil || !called || actualReads.Load() != 0 {
				t.Fatalf("called=%v actualReads=%d err=%v", called, actualReads.Load(), err)
			}
		})
	}
}
