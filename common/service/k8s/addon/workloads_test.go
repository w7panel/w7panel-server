package addon

import (
	"context"
	"testing"

	appgroupv1 "github.com/w7panel/w7panel/k8s/pkg/apis/appgroup/v1alpha1"
	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func TestSetDisabledStopsAndRestoresApplicationWorkloads(t *testing.T) {
	ctx := context.Background()
	scheme := runtime.NewScheme()
	if err := appsv1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := batchv1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	three := int32(3)
	deployment := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: "default"}, Spec: appsv1.DeploymentSpec{Replicas: &three}}
	job := &batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: "init", Namespace: "default"}}
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(deployment, job).Build()
	group := &appgroupv1.AppGroup{Status: appgroupv1.AppGroupStatus{DeployItems: []appgroupv1.DeployItem{{ResourceList: []appgroupv1.ResourceInfo{
		{Name: "web", Namespace: "default", Kind: "Deployment"},
		{Name: "init", Namespace: "default", Kind: "Job"},
	}}}}}
	if err := SetDisabled(ctx, c, group, true); err != nil {
		t.Fatal(err)
	}
	got := &appsv1.Deployment{}
	key := types.NamespacedName{Namespace: "default", Name: "web"}
	if err := c.Get(ctx, key, got); err != nil {
		t.Fatal(err)
	}
	if *got.Spec.Replicas != 0 || got.Annotations[savedReplicas] != "3" {
		t.Fatalf("deployment not paused: %+v", got)
	}
	if err := c.Get(ctx, types.NamespacedName{Namespace: "default", Name: "init"}, &batchv1.Job{}); err == nil {
		t.Fatal("job was not removed")
	}
	if err := SetDisabled(ctx, c, group, false); err != nil {
		t.Fatal(err)
	}
	if err := c.Get(ctx, key, got); err != nil {
		t.Fatal(err)
	}
	if *got.Spec.Replicas != 3 || got.Annotations[savedReplicas] != "" {
		t.Fatalf("deployment not restored: %+v", got)
	}
}
