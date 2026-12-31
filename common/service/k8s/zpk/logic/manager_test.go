package logic

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/w7panel/w7panel/common/service/k8s"
	groupservice "github.com/w7panel/w7panel/common/service/k8s/appgroup"
	appgroup "github.com/w7panel/w7panel/k8s/pkg/apis/appgroup/v1alpha1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/rest"
)

func TestPersistGroupManagerAtCreationAndUpdate(t *testing.T) {
	for _, mode := range []string{"create", "update", "preserve"} {
		t.Run(mode, func(t *testing.T) {
			manager := &appgroup.ApplicationManager{AppGroup: "platform", Namespace: "founder", AddonURL: "https://example.test/platform"}
			existing := &appgroup.AppGroup{TypeMeta: metav1.TypeMeta{APIVersion: "w7panel.com/v1alpha1", Kind: "AppGroup"}, ObjectMeta: metav1.ObjectMeta{Name: "business", Namespace: "buyer", ResourceVersion: "1"}, Spec: appgroup.AppGroupSpec{Manager: manager.DeepCopy()}}
			var saved *appgroup.AppGroup
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				if r.Method == http.MethodGet && r.URL.Path == "/apis/w7panel.com/v1alpha1/appgroups/buyer.business" {
					if mode == "create" {
						w.WriteHeader(http.StatusNotFound)
						_, _ = w.Write([]byte(`{"kind":"Status","apiVersion":"v1","reason":"NotFound","code":404}`))
						return
					}
					_ = json.NewEncoder(w).Encode(existing.ClusterCopy())
					return
				}
				if (mode == "create" && r.Method == http.MethodPost && r.URL.Path == "/apis/w7panel.com/v1alpha1/appgroups") || (mode != "create" && r.Method == http.MethodPut && r.URL.Path == "/apis/w7panel.com/v1alpha1/appgroups/buyer.business") {
					saved = &appgroup.AppGroup{}
					if err := json.NewDecoder(r.Body).Decode(saved); err != nil {
						t.Error(err)
						w.WriteHeader(400)
						return
					}
					_ = json.NewEncoder(w).Encode(saved)
					return
				}
				t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
				w.WriteHeader(500)
			}))
			defer server.Close()
			sdk, err := k8s.NewForRestConfig(&rest.Config{Host: server.URL}, "buyer")
			if err != nil {
				t.Fatal(err)
			}
			api, err := groupservice.NewAppGroupApi(sdk)
			if err != nil {
				t.Fatal(err)
			}
			installer := &Install{groupApi: api, manager: manager}
			if mode == "update" {
				installer.manager = manager.DeepCopy()
				installer.manager.AppGroup = "new-platform"
				manager = installer.manager
			}
			if mode == "preserve" {
				installer.manager = nil
			}
			if err := installer.persistGroup(&appgroup.AppGroup{ObjectMeta: metav1.ObjectMeta{Name: "business", Namespace: "buyer"}}); err != nil {
				t.Fatal(err)
			}
			if saved == nil || !reflect.DeepEqual(saved.Spec.Manager, manager) {
				t.Fatalf("saved group: %#v", saved)
			}
			if saved.Labels[appgroup.ManagerLabel] != manager.AppGroup {
				t.Fatal(saved.Labels)
			}
			if len(saved.Spec.Dependencies) != 0 {
				t.Fatal("manager became deployment dependency")
			}
		})
	}
}

func TestUpdateGroupSpecPreservesEditableInfoAndVersion(t *testing.T) {
	current := &appgroup.AppGroup{Spec: appgroup.AppGroupSpec{
		Network: &appgroup.NetworkSpec{DomainTemplate: "*.shop.example"},
		Source:  "addon", Info: appgroup.EditableInfo{Title: "Mine", Icon: "my.svg"},
		Addon: &appgroup.AddonInfo{Title: "Original", RepoURL: "source"},
	}, Status: appgroup.AppGroupStatus{Install: appgroup.InstallStatus{Version: "1"}}}
	incoming := &appgroup.AppGroup{Spec: appgroup.AppGroupSpec{
		Identifie: "demo", Info: appgroup.EditableInfo{Title: "New package", Icon: "new.svg"},
		Install: &appgroup.InstallSpec{Version: "2"},
	}}
	current.Spec.Scheduling = &appgroup.SchedulingSpec{ResourceOverrides: map[string]appgroup.PodResourceOverride{
		"default/Deployment/web": {Limits: map[string]string{"memory": "1Gi"}},
	}}
	updateGroupSpec(current, incoming)
	if current.Spec.SchedulingPolicy().ResourceOverrides["default/Deployment/web"].Limits["memory"] != "1Gi" {
		t.Fatal("artifact update lost an instance resource setting")
	}
	if current.Spec.Network == nil || current.Spec.Network.DomainTemplate != "*.shop.example" ||
		current.Spec.Info.Title != "Mine" || current.Spec.Info.Icon != "my.svg" || current.Spec.Addon.Title != "New package" ||
		current.Spec.Addon.IconURL != "new.svg" || current.Spec.Addon.RepoURL != "source" ||
		current.Status.Install.Version != "1" || current.Spec.Install.Version != "2" {
		t.Fatal(current)
	}
}
