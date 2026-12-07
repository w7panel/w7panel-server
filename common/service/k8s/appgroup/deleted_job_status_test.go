package appgroup

import (
	"testing"

	appv1 "github.com/w7panel/w7panel/k8s/pkg/apis/appgroup/v1alpha1"
)

func TestDeletedJobStatusUnknown(t *testing.T) {
	job := appv1.ResourceInfo{Name: "install", ApiVersion: "batch/v1", Kind: "Job", DeployStatus: appv1.StatusDeploying}
	group := &appv1.AppGroup{}
	group.Spec.Version = "old"
	group.Spec.UpgradingVersion = "new"
	group.Status.DeployItems = []appv1.DeployItem{{ResourceList: []appv1.ResourceInfo{job}}}
	wrapper := NewAppGroupWrapper(group, true)
	wrapper.MarkDeletedJobUnknown(appv1.AppGroupItemStatus{Name: job.Name, ApiVersion: job.ApiVersion, Kind: job.Kind})
	if group.Status.DeployStatus != appv1.StatusUnknown || group.Status.DeployItems[0].ResourceList[0].DeployStatus != appv1.StatusUnknown {
		t.Fatalf("deleted job should have unknown status: %+v", group.Status)
	}
	if group.Spec.Version != "old" {
		t.Fatal("an unknown job must not promote the upgrading version")
	}
	group.Status.DeployItems[0].ResourceList[0].DeployStatus = appv1.StatusDeployed
	group.ComputeStatus()
	wrapper.MarkDeletedJobUnknown(appv1.AppGroupItemStatus{Name: job.Name, ApiVersion: job.ApiVersion, Kind: job.Kind})
	if group.Status.DeployStatus != appv1.StatusDeployed || group.Spec.Version != "new" {
		t.Fatal("deleting a completed job must preserve its successful result")
	}
}
