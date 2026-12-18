package appgroup

import (
	"testing"

	appv1 "github.com/w7panel/w7panel/k8s/pkg/apis/appgroup/v1alpha1"
	"helm.sh/helm/v3/pkg/chart"
	"helm.sh/helm/v3/pkg/release"
	batchv1 "k8s.io/api/batch/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	batchv1lister "k8s.io/client-go/listers/batch/v1"
	"k8s.io/client-go/tools/cache"
)

func TestDeletedJobStatusUnknown(t *testing.T) {
	job := appv1.ResourceInfo{Name: "install", ApiVersion: "batch/v1", Kind: "Job", Phase: appv1.StatusDeploying}
	group := &appv1.AppGroup{}
	group.Status.Install.Version = "old"
	group.Spec.Install = &appv1.InstallSpec{Version: "new"}
	group.Status.Install.Items = []appv1.DeployItem{{Resources: []appv1.ResourceInfo{job}}}
	wrapper := NewAppGroupWrapper(group, true)
	wrapper.MarkDeletedJobUnknown(appv1.AppGroupItemStatus{Name: job.Name, ApiVersion: job.ApiVersion, Kind: job.Kind})
	if group.Status.Install.Phase != appv1.StatusUnknown || group.Status.Install.Items[0].Resources[0].Phase != appv1.StatusUnknown {
		t.Fatalf("deleted job should have unknown status: %+v", group.Status)
	}
	if group.Status.Install.Version != "old" {
		t.Fatal("an unknown job must not promote the upgrading version")
	}
	group.Status.Install.Items[0].Resources[0].Phase = appv1.StatusDeployed
	group.ComputeStatus()
	wrapper.MarkDeletedJobUnknown(appv1.AppGroupItemStatus{Name: job.Name, ApiVersion: job.ApiVersion, Kind: job.Kind})
	if group.Status.Install.Phase != appv1.StatusDeployed || group.Status.Install.Version != "new" {
		t.Fatal("deleting a completed job must preserve its successful result")
	}
}

func TestHelmReleaseMatchesUpgrade(t *testing.T) {
	group := &appv1.AppGroup{Spec: appv1.AppGroupSpec{Install: &appv1.InstallSpec{Version: "1.1.112"}}}
	info := &release.Release{Info: &release.Info{Status: release.StatusDeployed}, Chart: &chart.Chart{Metadata: &chart.Metadata{AppVersion: "1.1.112"}}}
	if !helmReleaseMatchesUpgrade(group, info) {
		t.Fatal("deployed target release should confirm the missing install Job")
	}
	info.Info.Status = release.StatusFailed
	if helmReleaseMatchesUpgrade(group, info) {
		t.Fatal("failed release must not confirm the missing install Job")
	}
	info.Info.Status = release.StatusDeployed
	info.Chart.Metadata.AppVersion = "1.1.111"
	if helmReleaseMatchesUpgrade(group, info) || helmReleaseMatchesUpgrade(group, nil) {
		t.Fatal("a different or missing release must not confirm the missing install Job")
	}
}

func TestMissingInstallJobOnStartupBecomesUnknown(t *testing.T) {
	indexer := cache.NewIndexer(cache.MetaNamespaceKeyFunc, cache.Indexers{cache.NamespaceIndex: cache.MetaNamespaceIndexFunc})
	if err := indexer.Add(&batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: "running", Namespace: "default"}}); err != nil {
		t.Fatal(err)
	}
	if err := indexer.Add(&batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: "missing", Namespace: "team"}}); err != nil {
		t.Fatal(err)
	}
	manager := &WorkloadManager{JobLister: batchv1lister.NewJobLister(indexer)}
	group := &appv1.AppGroup{ObjectMeta: metav1.ObjectMeta{Name: "panel", Namespace: "team"}}
	group.Status.Install.Version = "old"
	group.Spec.Install = &appv1.InstallSpec{Version: "new"}
	group.Status.Install.Items = []appv1.DeployItem{{Resources: []appv1.ResourceInfo{
		{Name: "missing", Namespace: "default", ApiVersion: "batch/v1", Kind: "Job", Phase: appv1.StatusDeploying},
		{Name: "running", Namespace: "default", ApiVersion: "batch/v1", Kind: "Job", Phase: appv1.StatusDeploying},
		{Name: "missing", ApiVersion: "batch/v1", Kind: "Job", Phase: appv1.StatusDeploying},
	}}}
	wrapper := NewAppGroupWrapper(group, true)
	if err := manager.markMissingDeployJobsUnknown(wrapper); err != nil {
		t.Fatal(err)
	}
	if !wrapper.IsChange() || group.Status.Install.Phase != appv1.StatusUnknown || group.Status.Install.Items[0].Resources[0].Phase != appv1.StatusUnknown {
		t.Fatalf("missing install Job was not marked unknown: %+v", group.Status)
	}
	resources := group.Status.Install.Items[0].Resources
	if resources[1].Phase != appv1.StatusDeploying || resources[2].Phase != appv1.StatusDeploying || group.Status.Install.Version != "old" {
		t.Fatalf("running Job or installed version changed: %+v", group)
	}
}
