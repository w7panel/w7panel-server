package appgroup

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/w7panel/w7panel/common/service/k8s"
	appv1 "github.com/w7panel/w7panel/k8s/pkg/apis/appgroup/v1alpha1"
	clientset "github.com/w7panel/w7panel/k8s/pkg/client/appgroup/clientset/versioned"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/rest"
)

func TestSyncDependencyLabelsReconcilesIndexes(t *testing.T) {
	group := &appv1.AppGroup{
		ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{
			"w7panel.com/depends.appgroup.old-release": "true",
			"w7panel.com/identifie":                    "plugin",
		}},
		Spec: appv1.AppGroupSpec{Dependencies: []appv1.AppGroupDependency{{Name: "tradition-release"}}},
	}

	if err := SyncDependencyLabels(group); err != nil {
		t.Fatal(err)
	}
	if group.Labels["w7panel.com/depends.appgroup.tradition-release"] != "true" {
		t.Fatalf("dependency label was not created: %#v", group.Labels)
	}
	if _, exists := group.Labels["w7panel.com/depends.appgroup.old-release"]; exists {
		t.Fatalf("stale dependency label was not removed: %#v", group.Labels)
	}
	if group.Labels["w7panel.com/identifie"] != "plugin" {
		t.Fatalf("unrelated label was modified: %#v", group.Labels)
	}
}

func TestApplicationTypeReadsAddonLabel(t *testing.T) {
	group := &appv1.AppGroup{ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{appv1.AddonTypeLabel: "app-plugin"}}}
	if got := ApplicationType(group); got != "app-plugin" {
		t.Fatalf("ApplicationType() = %q", got)
	}
}

func TestResolveDependenciesUsesTargetMetadata(t *testing.T) {
	target := &appv1.AppGroup{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "tradition-release",
			Namespace: "default",
			Labels:    map[string]string{appv1.AddonTypeLabel: "tradition"},
		},
		Spec: appv1.AppGroupSpec{Identifie: "tradition-php82"},
	}
	references := []DependencyReference{
		{Name: target.Name},
		{Name: target.Name},
	}

	dependencies, err := resolveDependencies("default", references, func(namespace, name string) (*appv1.AppGroup, error) {
		if namespace != target.Namespace || name != target.Name {
			t.Fatalf("unexpected lookup %s/%s", namespace, name)
		}
		return target, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(dependencies) != 1 {
		t.Fatalf("dependencies = %#v", dependencies)
	}
	dependency := dependencies[0]
	if dependency.Namespace != "default" || dependency.Name != "tradition-release" || dependency.Identifie != "tradition-php82" || dependency.ApplicationType != "tradition" {
		t.Fatalf("dependency metadata was not resolved: %#v", dependency)
	}
}

func TestResolveDependenciesRejectsMissingTarget(t *testing.T) {
	_, err := resolveDependencies("default", []DependencyReference{{
		Name:      "missing-release",
		Identifie: "missing-app",
	}}, func(namespace, name string) (*appv1.AppGroup, error) {
		return nil, errors.New("not found")
	})
	if err == nil {
		t.Fatal("expected missing dependency to fail")
	}
}

func TestAppGroupIdentifieSingleQuery(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if selector := r.URL.Query().Get("labelSelector"); selector != "w7panel.com/identifie=demo,w7panel.com/namespace=default" {
			t.Errorf("selector=%q", selector)
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"apiVersion":"w7panel.com/v1alpha1","kind":"AppGroupList","items":[]}`)
	}))
	defer server.Close()
	client, err := clientset.NewForConfig(&rest.Config{Host: server.URL})
	if err != nil {
		t.Fatal(err)
	}
	api := &AppGroupApi{sdk: &k8s.Sdk{Ctx: context.Background()}, clientset: client}
	if _, err = api.GetAppGroupListByIdentifie("default", "demo"); err != nil {
		t.Fatal(err)
	}
	if requests.Load() != 1 {
		t.Fatalf("expected one request, got %d", requests.Load())
	}
}
