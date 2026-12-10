package appgroup

import (
	"testing"

	api "github.com/w7panel/w7panel/k8s/pkg/apis/appgroup/v1alpha1"
)

func TestAppGroupResourceLabels(t *testing.T) {
	group := &api.AppGroup{}
	group.Spec.Manager = &api.ApplicationManager{AppGroup: "market", AddonURL: "https://example.test/market"}
	if changed, err := SyncAppGroupLabels(group); err != nil || !changed {
		t.Fatalf("initial labels: changed=%v err=%v", changed, err)
	}
	if group.Labels[api.ResourceTypeLabel] != "apps" || group.Labels[api.ManagerLabel] != "market" {
		t.Fatalf("labels = %v", group.Labels)
	}
	group.Labels[api.ResourceTypeLabel] = "batch"
	group.Spec.Manager = nil
	if _, err := SyncAppGroupLabels(group); err != nil || group.Labels[api.ResourceTypeLabel] != "batch" || group.Labels[api.ManagerLabel] != "" {
		t.Fatalf("batch labels = %v, err = %v", group.Labels, err)
	}
}
