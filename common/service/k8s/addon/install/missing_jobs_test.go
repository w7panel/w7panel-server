package install

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	groupapi "github.com/w7panel/w7panel/k8s/pkg/apis/appgroup/v1alpha1"
	bootstrap "github.com/w7panel/w7panel/k8s/pkg/apis/bootstrapinstallation/v1alpha1"
	installapi "github.com/w7panel/w7panel/k8s/pkg/apis/zpkinstall/v1alpha1"
	batchv1 "k8s.io/api/batch/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

type jobLookupInstaller struct {
	fakeArtifactInstaller
	reader client.Reader
}

func (i *jobLookupInstaller) Lookup(ctx context.Context, item *bootstrap.BootstrapInstallation) (*installedArtifact, error) {
	return lookupArtifact(ctx, i.reader, item)
}

func TestResubmitAfterMissingInstallJob(t *testing.T) {
	for _, tc := range []struct {
		name, version     string
		generation        int64
		jobExists, submit bool
	}{
		{"timed out update", "1.0.35", 20, false, true},
		{"exhausted initial install", "", 20, false, true},
		{"same update", "1.0.35", 11, false, false},
		{"same initial install", "", 11, false, false},
		{"job still exists", "1.0.35", 20, true, false},
		{"initial job still exists", "", 20, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			scheme := bootstrapTestScheme(t)
			require.NoError(t, installapi.AddToScheme(scheme))
			require.NoError(t, batchv1.AddToScheme(scheme))
			task := &installapi.Install{
				ObjectMeta: metav1.ObjectMeta{
					Name: "w7panel-seller", Namespace: "default", Generation: tc.generation,
					UID: "install-uid", Finalizers: []string{bootstrap.InstallationFinalizer},
				},
				Spec: installapi.ZpkInstallSpec{RepoURL: "https://example.test/seller", ReleaseName: "w7panel-seller", UpdatePolicy: "Manual", MaxRetries: 2},
			}
			old := metav1.NewTime(time.Now().Add(-time.Hour))
			task.Status.Phase = bootstrap.BootstrapPhaseFailed
			task.Status.ObservedGeneration = 11
			task.Status.InstallID = "old-id"
			task.Status.InstalledVersion = tc.version
			task.Status.CompletedAt = &old
			if tc.version != "" {
				task.Status.Reason = "UpdateTimedOut"
				task.Status.StartedAt = &old
			} else {
				task.Status.RetryCount = task.Spec.MaxRetries
			}
			task.Status.AppGroup = bootstrap.ArtifactAppGroupStatus{Name: task.Name, Namespace: task.Namespace}
			job := groupapi.ResourceInfo{Kind: "Job", ApiVersion: "batch/v1", Namespace: "default", Name: "seller-helm-old", Phase: groupapi.StatusUnknown}
			group := (&groupapi.AppGroup{ObjectMeta: metav1.ObjectMeta{Namespace: task.Namespace, Name: task.Name}}).ClusterCopy()
			group.Status.Install = groupapi.InstallStatus{
				Version: tc.version, Phase: groupapi.StatusUnknown,
				Items: []groupapi.DeployItem{{Phase: groupapi.StatusUnknown, Resources: []groupapi.ResourceInfo{job}}},
			}
			builder := fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(task).WithObjects(task, group)
			if tc.jobExists {
				builder.WithObjects(&batchv1.Job{ObjectMeta: metav1.ObjectMeta{Namespace: job.Namespace, Name: job.Name}})
			}
			c := builder.Build()
			executor := &jobLookupInstaller{reader: c}
			executor.update = &artifactUpdate{Version: "1.0.36"}
			r := &InstallationReconciler{Client: c, kind: installRecord, installer: executor, slots: newLeaseSlots(c, "default")}
			req := ctrl.Request{NamespacedName: client.ObjectKeyFromObject(task)}
			for range 2 {
				_, err := r.Reconcile(ctx, req)
				require.NoError(t, err)
			}
			current, err := r.loadRecord(ctx, req.NamespacedName)
			require.NoError(t, err)
			require.Zero(t, executor.uninstallCalls)
			require.Zero(t, executor.installCalls)
			st := current.Status
			require.Equal(t, tc.version, st.InstalledVersion)
			if !tc.submit {
				require.Zero(t, executor.upgradeCalls)
				require.Equal(t, bootstrap.BootstrapPhaseFailed, st.Phase)
				require.Equal(t, int64(11), st.ObservedGeneration)
				require.Equal(t, "old-id", st.InstallID)
				return
			}
			require.Equal(t, 1, executor.upgradeCalls)
			require.Equal(t, 1, executor.forceCalls)
			require.Equal(t, bootstrap.BootstrapPhaseInstalling, st.Phase)
			require.Equal(t, tc.generation, st.ObservedGeneration)
			require.NotEmpty(t, st.InstallID)
			require.NotEqual(t, "old-id", st.InstallID)
			require.NotNil(t, st.StartedAt)
			require.True(t, st.StartedAt.After(old.Time))
			require.Nil(t, st.CompletedAt)
			require.Zero(t, st.RetryCount)
		})
	}
}

func TestMissingInstallJobsRequiresConfirmedAbsence(t *testing.T) {
	item := validInstallation()
	item.Spec.Target.Namespace = "tenant"
	item.Generation = 2
	item.Status.ObservedGeneration = 1
	item.Status.Phase = bootstrap.BootstrapPhaseFailed
	job := groupapi.ResourceInfo{Kind: "Job", ApiVersion: "batch/v1", Namespace: "default", Name: "missing", Phase: groupapi.StatusUnknown}
	status := groupapi.InstallStatus{Phase: groupapi.StatusUnknown, Items: []groupapi.DeployItem{{Resources: []groupapi.ResourceInfo{job}}}}
	scheme := bootstrapTestScheme(t)
	// No Job scheme registered: a lookup error must not count as a 404.
	missing, err := missingInstallJobs(t.Context(), fake.NewClientBuilder().WithScheme(scheme).Build(), item, status)
	require.Error(t, err)
	require.False(t, missing)
	require.NoError(t, batchv1.AddToScheme(scheme))
	reader := fake.NewClientBuilder().WithScheme(scheme).WithObjects(&batchv1.Job{ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "live"}}).Build()
	live := job
	live.Name = "live"
	for _, resources := range [][]groupapi.ResourceInfo{nil, {job, live}, {job, {Kind: "Deployment", Phase: groupapi.StatusDeploying}}} {
		status.Items[0].Resources = resources
		missing, err = missingInstallJobs(t.Context(), reader, item, status)
		require.NoError(t, err)
		require.False(t, missing)
	}

	// Slot contention leaves the new generation pending. Submission failure
	// consumes a retry in the same generation, without losing the recovery path.
	status.Items[0].Resources = []groupapi.ResourceInfo{job}
	item.Status.Phase = bootstrap.BootstrapPhasePending
	missing, err = missingInstallJobs(t.Context(), reader, item, status)
	require.NoError(t, err)
	require.True(t, missing)
	item.Status.ObservedGeneration = item.Generation
	item.Status.Reason = "ConfigurationChanged"
	missing, err = missingInstallJobs(t.Context(), reader, item, status)
	require.NoError(t, err)
	require.True(t, missing)
	item.Status.Phase = bootstrap.BootstrapPhaseFailed
	missing, err = missingInstallJobs(t.Context(), reader, item, status)
	require.NoError(t, err)
	require.False(t, missing)
}
