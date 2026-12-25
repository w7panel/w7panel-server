package microapp

import (
	"context"
	"testing"

	appgroupv1 "github.com/w7panel/w7panel/k8s/pkg/apis/appgroup/v1alpha1"
	microappv1 "github.com/w7panel/w7panel/k8s/pkg/apis/microapp/v1alpha1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func TestMicroAppControllerReconcilesDependencyLabels(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := appgroupv1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := microappv1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	group := &appgroupv1.AppGroup{
		ObjectMeta: metav1.ObjectMeta{Name: "plugin-release", Namespace: "default"},
		Spec: appgroupv1.AppGroupSpec{Dependencies: []appgroupv1.AppGroupDependency{
			{Name: "tradition-release"},
		}},
	}
	item := &microappv1.MicroApp{ObjectMeta: metav1.ObjectMeta{
		Name:      "plugin-market",
		Namespace: "default",
		Labels: map[string]string{
			resourceGroupLabel:                     group.Name,
			"w7panel.com/depends.appgroup.old-app": "true",
			"w7panel.com/depends.appgroup.other":   "true",
			"w7panel.com/depends.appgroup.stale":   "true",
			"example.org/keep":                     "yes",
			"w7.cc/depends-legacy":                 "true",
			"w7panel.com/depends-legacy":           "true",
		},
	}}
	resourceClient := fake.NewClientBuilder().WithScheme(scheme).WithObjects(group.ClusterCopy(), item).Build()
	reconciler := &MicroAppController{Client: resourceClient}
	request := ctrl.Request{NamespacedName: types.NamespacedName{Namespace: item.Namespace, Name: item.Name}}

	if _, err := reconciler.Reconcile(context.Background(), request); err != nil {
		t.Fatal(err)
	}
	updated := &microappv1.MicroApp{}
	if err := resourceClient.Get(context.Background(), request.NamespacedName, updated); err != nil {
		t.Fatal(err)
	}
	if updated.Labels["w7panel.com/depends.appgroup.tradition-release"] != "true" {
		t.Fatalf("dependency label was not synchronized: %#v", updated.Labels)
	}
	for _, key := range []string{"w7panel.com/depends.appgroup.old-app", "w7panel.com/depends.appgroup.other", "w7panel.com/depends.appgroup.stale"} {
		if _, exists := updated.Labels[key]; exists {
			t.Fatalf("stale dependency label %s was not removed", key)
		}
	}
	if updated.Labels[resourceGroupLabel] != group.Name || updated.Labels["example.org/keep"] != "yes" {
		t.Fatalf("unrelated labels changed: %v", updated.Labels)
	}
	if changed, err := syncDependencyLabels(updated, group); err != nil || changed {
		t.Fatalf("second sync changed=%v err=%v", changed, err)
	}
	group.Labels = map[string]string{appgroupv1.ResourceTypeLabel: "batch"}
	group.Spec.Dependencies = nil
	if changed, err := syncDependencyLabels(updated, group); err != nil || !changed || len(updated.Labels) != 4 ||
		updated.Labels["w7.cc/depends-legacy"] != "true" || updated.Labels["w7panel.com/depends-legacy"] != "true" {
		t.Fatalf("clearing dependencies: labels=%v err=%v", updated.Labels, err)
	}
}

func TestMicroAppControllerSkipsDeletingMicroApp(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := appgroupv1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := microappv1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	now := metav1.Now()
	item := &microappv1.MicroApp{ObjectMeta: metav1.ObjectMeta{
		Name:              "deleting-market",
		Namespace:         "default",
		DeletionTimestamp: &now,
		Finalizers:        []string{"test.w7.cc/finalizer"},
		Labels: map[string]string{
			resourceGroupLabel:                         "plugin-release",
			"w7panel.com/depends.appgroup.old-release": "true",
		},
	}}
	resourceClient := fake.NewClientBuilder().WithScheme(scheme).WithObjects(item).Build()
	reconciler := &MicroAppController{Client: resourceClient}
	request := ctrl.Request{NamespacedName: types.NamespacedName{Namespace: item.Namespace, Name: item.Name}}

	if _, err := reconciler.Reconcile(context.Background(), request); err != nil {
		t.Fatal(err)
	}
	updated := &microappv1.MicroApp{}
	if err := resourceClient.Get(context.Background(), request.NamespacedName, updated); err != nil {
		t.Fatal(err)
	}
	if updated.Labels["w7panel.com/depends.appgroup.old-release"] != "true" {
		t.Fatalf("deleting MicroApp was modified: %#v", updated.Labels)
	}
}
