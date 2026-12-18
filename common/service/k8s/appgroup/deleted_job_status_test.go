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
	job := appv1.AppGroupItemStatus{Name: "install", Namespace: "default", ApiVersion: "batch/v1", Kind: "Job"}
	group := &appv1.AppGroup{}
	group.Status.Install.Version = "old"
	group.Spec.Install = &appv1.InstallSpec{Version: "new"}
	group.Status.Install.Job = &appv1.InstallJobRef{Namespace: job.Namespace, Name: job.Name}
	group.Status.Install.Phase = appv1.StatusDeploying
	wrapper := NewAppGroupWrapper(group, true)
	wrapper.MarkDeletedJobUnknown(job)
	if group.Status.Install.Phase != appv1.StatusUnknown {
		t.Fatalf("deleted job should have unknown status: %+v", group.Status)
	}
	if group.Status.Install.Version != "old" {
		t.Fatal("an unknown job must not promote the upgrading version")
	}
	job.DeployStatus = appv1.StatusDeployed
	wrapper.SyncInstallJob(job)
	group.ComputeStatus()
	wrapper.MarkDeletedJobUnknown(job)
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
	for _, tc := range []struct{ name, ns, phase string }{
		{"missing", "default", appv1.StatusUnknown}, {"running", "default", appv1.StatusDeploying}, {"missing", "team", appv1.StatusDeploying},
	} {
		group.Status.Install.Job = &appv1.InstallJobRef{Name: tc.name, Namespace: tc.ns}
		group.Status.Install.Phase = appv1.StatusDeploying
		wrapper := NewAppGroupWrapper(group, true)
		if err := manager.checkMissingInstallJob(wrapper); err != nil {
			t.Fatal(err)
		}
		if wrapper.IsChange() != (tc.phase == appv1.StatusUnknown) || group.Status.Install.Phase != tc.phase || group.Status.Install.Version != "old" {
			t.Fatalf("unexpected install result for %+v: %+v", tc, group.Status)
		}
	}
}

func TestOnlyCurrentInstallJobUpdatesPhase(t *testing.T) {
	group := CreateAppGroup("demo", "tenant")
	group.Status.Install = appv1.InstallStatus{Phase: appv1.StatusDeploying, Job: &appv1.InstallJobRef{Name: "install", Namespace: "default"}}
	wrapper := NewAppGroupWrapper(group, true)
	job := appv1.AppGroupItemStatus{Name: "install", Namespace: "default", ApiVersion: "batch/v1", Kind: "Job", DeployStatus: appv1.StatusDeployed}
	other := job
	other.Namespace = "tenant"
	wrapper.SyncInstallJob(other)
	other = job
	other.Name = "shell"
	wrapper.SyncInstallJob(other)
	other = job
	other.Kind = "Deployment"
	wrapper.SyncInstallJob(other)
	if wrapper.IsChange() {
		t.Fatal("unrelated workload completed installation")
	}
	job.DeployStatus = appv1.StatusFailed
	wrapper.SyncInstallJob(job)
	wrapper.MarkDeletedJobUnknown(job)
	if group.Status.Install.Phase != appv1.StatusFailed {
		t.Fatal("failed result lost")
	}
}
