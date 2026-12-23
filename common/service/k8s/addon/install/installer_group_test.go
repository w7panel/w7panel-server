package install

import (
	"context"
	"testing"

	appgroup "github.com/w7panel/w7panel/k8s/pkg/apis/appgroup/v1alpha1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func TestActualGroupNameUsesRecordedStatus(t *testing.T) {
	item := validInstallation()
	item.Spec.Target.ReleaseName = "requested-name"
	item.Spec.Target.Namespace = "tenant"
	group := &appgroup.AppGroup{ObjectMeta: metav1.ObjectMeta{Name: "singleton-name", Namespace: "tenant", Annotations: map[string]string{
		"addon.w7panel.com/owner": "another-declaration",
	}}}
	item.Status.AppGroup.Name = "tenant.singleton-name"
	item.Status.AppGroup.ReleaseName = group.Name
	item.Status.AppGroup.Namespace = group.Namespace
	c := fake.NewClientBuilder().WithScheme(bootstrapTestScheme(t)).WithObjects(group.ClusterCopy()).Build()
	found, err := findArtifactGroup(context.Background(), c, item)
	if err != nil || found == nil || found.Name != "singleton-name" {
		t.Fatalf("found=%v err=%v", found, err)
	}
	if err := uninstallArtifactGroup(context.Background(), c, item); err != nil {
		t.Fatal(err)
	}
	found, err = findArtifactGroup(context.Background(), c, item)
	if err != nil || found != nil {
		t.Fatalf("deleted target=%v err=%v", found, err)
	}
	// A recorded application name remains scoped to the target namespace.
	other := group.DeepCopy()
	other.Namespace = "other"
	other.ResourceVersion = ""
	if err := c.Create(context.Background(), other.ClusterCopy()); err != nil {
		t.Fatal(err)
	}
	found, err = findArtifactGroup(context.Background(), c, item)
	if err != nil || found != nil {
		t.Fatalf("cross-namespace target=%v err=%v", found, err)
	}
}

func TestUninstallRejectsConflictingReceiptNamespace(t *testing.T) {
	item := validInstallation()
	item.Spec.Target.Namespace = "team"
	item.Status.AppGroup.Namespace = "default"
	item.Status.AppGroup.Name = "team.shop"
	group := &appgroup.AppGroup{ObjectMeta: metav1.ObjectMeta{Name: "shop", Namespace: "team", UID: "site"}}
	c := fake.NewClientBuilder().WithScheme(bootstrapTestScheme(t)).WithObjects(group.ClusterCopy()).Build()
	if err := uninstallArtifactGroup(t.Context(), c, item); err == nil {
		t.Fatal("accepted receipt for another namespace")
	}
}
