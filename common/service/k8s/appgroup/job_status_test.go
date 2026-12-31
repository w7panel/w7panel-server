package appgroup

import (
	"testing"

	appv1 "github.com/w7panel/w7panel/k8s/pkg/apis/appgroup/v1alpha1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	batchv1lister "k8s.io/client-go/listers/batch/v1"
	"k8s.io/client-go/tools/cache"
)

func TestJobDeployStatusUsesTerminalCondition(t *testing.T) {
	zero, one := int32(0), int32(1)
	for _, tt := range []struct {
		name   string
		limit  *int32
		status batchv1.JobStatus
		want   string
	}{
		{"new no retry", &zero, batchv1.JobStatus{}, appv1.StatusPendingInstall},
		{"running no retry", &zero, batchv1.JobStatus{Active: 1}, appv1.StatusPendingInstall},
		{"retry active", &one, batchv1.JobStatus{Failed: 1, Active: 1}, appv1.StatusPendingInstall},
		{"waiting retry", &one, batchv1.JobStatus{Failed: 1}, appv1.StatusPendingInstall},
		{"default limit", nil, batchv1.JobStatus{}, appv1.StatusPendingInstall},
		{"false failure", &one, batchv1.JobStatus{Failed: 2, Conditions: []batchv1.JobCondition{{Type: batchv1.JobFailed, Status: corev1.ConditionFalse}}}, appv1.StatusPendingInstall},
		{"terminal failure", &one, batchv1.JobStatus{Failed: 2, Conditions: []batchv1.JobCondition{{Type: batchv1.JobFailed, Status: corev1.ConditionTrue}}}, appv1.StatusFailed},
		{"deadline failure", nil, batchv1.JobStatus{Conditions: []batchv1.JobCondition{{Type: batchv1.JobFailed, Status: corev1.ConditionTrue, Reason: "DeadlineExceeded"}}}, appv1.StatusFailed},
		{"retry success", &one, batchv1.JobStatus{Failed: 1, Succeeded: 1}, appv1.StatusDeployed},
	} {
		t.Run(tt.name, func(t *testing.T) {
			job := &JobWrapper{Job: &batchv1.Job{Spec: batchv1.JobSpec{BackoffLimit: tt.limit}, Status: tt.status}}
			if got := job.DeployStatus(); got != tt.want {
				t.Fatalf("got %s want %s", got, tt.want)
			}
		})
	}
}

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
