package install

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	addon "github.com/w7panel/w7panel/k8s/pkg/apis/addon/v1alpha1"
	appgroupv1 "github.com/w7panel/w7panel/k8s/pkg/apis/appgroup/v1alpha1"
	installationv1 "github.com/w7panel/w7panel/k8s/pkg/apis/bootstrapinstallation/v1alpha1"
	installapi "github.com/w7panel/w7panel/k8s/pkg/apis/zpkinstall/v1alpha1"
	coordinationv1 "k8s.io/api/coordination/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/util/workqueue"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/event"
)

type fakeArtifactInstaller struct {
	lookupCalls    int
	installCalls   int
	installGroup   *installationv1.ArtifactAppGroupStatus
	upgradeCalls   int
	forceCalls     int
	upgradeErr     error
	uninstallCalls int
	installed      *installedArtifact
	update         *artifactUpdate
	err            error
}

func (f *fakeArtifactInstaller) Lookup(context.Context, *installationv1.BootstrapInstallation) (*installedArtifact, error) {
	f.lookupCalls++
	return f.installed, f.err
}
func (f *fakeArtifactInstaller) Install(_ context.Context, item *installationv1.BootstrapInstallation) error {
	f.installCalls++
	if f.err == nil && f.installGroup != nil {
		item.Status.AppGroup = *f.installGroup
	}
	return f.err
}
func (f *fakeArtifactInstaller) Upgrade(_ context.Context, _ *installationv1.BootstrapInstallation, force bool) (*artifactUpdate, error) {
	f.upgradeCalls++
	if force {
		f.forceCalls++
	}
	if f.upgradeErr != nil {
		return nil, f.upgradeErr
	}
	return f.update, f.err
}
func (f *fakeArtifactInstaller) Uninstall(context.Context, *installationv1.BootstrapInstallation) error {
	f.uninstallCalls++
	return f.err
}

func bootstrapTestScheme(t *testing.T) *runtime.Scheme {
	t.Helper()
	scheme := runtime.NewScheme()
	if err := installationv1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := appgroupv1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := coordinationv1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	return scheme
}

func TestLeaseSlotsLimitConcurrency(t *testing.T) {
	slots := newLeaseSlots(fake.NewClientBuilder().WithScheme(bootstrapTestScheme(t)).Build(), "default")
	ctx := context.Background()
	acquired, err := slots.acquire(ctx, bootstrapSlotScope, "operation-one", 1, time.Minute)
	if err != nil || !acquired {
		t.Fatalf("first acquire = %v, %v", acquired, err)
	}
	acquired, err = slots.acquire(ctx, bootstrapSlotScope, "operation-two", 1, time.Minute)
	if err != nil || acquired {
		t.Fatalf("second acquire = %v, %v; want busy", acquired, err)
	}
	if err := slots.release(ctx, "operation-one"); err != nil {
		t.Fatal(err)
	}
	acquired, err = slots.acquire(ctx, bootstrapSlotScope, "operation-two", 1, time.Minute)
	if err != nil || !acquired {
		t.Fatalf("acquire after release = %v, %v", acquired, err)
	}
}

func TestInstallationReconcilerInstallsDirectResource(t *testing.T) {
	item := validInstallation()
	item.Generation = 1
	item.Finalizers = []string{installationv1.InstallationFinalizer}
	installer := &fakeArtifactInstaller{}
	k8sClient := fake.NewClientBuilder().WithScheme(bootstrapTestScheme(t)).WithStatusSubresource(item).WithObjects(item).Build()
	reconciler := &InstallationReconciler{Client: k8sClient, Scheme: bootstrapTestScheme(t), installer: installer, slots: newLeaseSlots(k8sClient, "default")}
	if _, err := reconciler.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Name: item.Name}}); err != nil {
		t.Fatal(err)
	}
	if installer.installCalls != 1 {
		t.Fatalf("install calls = %d, want 1", installer.installCalls)
	}
	updated := &installationv1.BootstrapInstallation{}
	if err := k8sClient.Get(context.Background(), types.NamespacedName{Name: item.Name}, updated); err != nil {
		t.Fatal(err)
	}
	if updated.Status.Phase != installationv1.BootstrapPhaseInstalling {
		t.Fatalf("unexpected status: %#v", updated.Status)
	}
}

func TestInstallationDeletionUninstallsApplication(t *testing.T) {
	item := validInstallation()
	item.Finalizers = []string{installationv1.InstallationFinalizer}
	installer := &fakeArtifactInstaller{}
	k8sClient := fake.NewClientBuilder().WithScheme(bootstrapTestScheme(t)).WithObjects(item).Build()
	reconciler := &InstallationReconciler{Client: k8sClient, Scheme: bootstrapTestScheme(t), installer: installer, slots: newLeaseSlots(k8sClient, "default")}
	if _, err := reconciler.reconcileDeletion(context.Background(), item); err != nil {
		t.Fatal(err)
	}
	if installer.uninstallCalls != 1 {
		t.Fatalf("uninstall calls = %d, want 1", installer.uninstallCalls)
	}
	updated := &installationv1.BootstrapInstallation{}
	if err := k8sClient.Get(context.Background(), types.NamespacedName{Name: item.Name}, updated); err != nil {
		t.Fatal(err)
	}
	for _, finalizer := range updated.Finalizers {
		if finalizer == installationv1.InstallationFinalizer {
			t.Fatalf("finalizer was not removed: %v", updated.Finalizers)
		}
	}
}

func TestAvailableAppGroupWithoutUpdateMarksReady(t *testing.T) {
	item := validInstallation()
	item.Generation = 1
	item.Finalizers = []string{installationv1.InstallationFinalizer}
	item.Status.Phase = installationv1.BootstrapPhasePending
	installer := &fakeArtifactInstaller{installed: &installedArtifact{Name: "actual-release", ReleaseName: "actual-release", Namespace: "default", Identifie: "w7panel-higress", Version: "1.0.0", State: installedArtifactReady}}
	k8sClient := fake.NewClientBuilder().WithScheme(bootstrapTestScheme(t)).WithStatusSubresource(item).WithObjects(item).Build()
	reconciler := &InstallationReconciler{Client: k8sClient, Scheme: bootstrapTestScheme(t), installer: installer, slots: newLeaseSlots(k8sClient, "default")}
	result, err := reconciler.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Name: item.Name}})
	if err != nil {
		t.Fatal(err)
	}
	if installer.installCalls != 0 {
		t.Fatalf("install calls = %d, want 0", installer.installCalls)
	}
	if result.Requeue || result.RequeueAfter != updateCheckRetryInterval || installer.upgradeCalls != 1 {
		t.Fatalf("ready check result=%#v upgrades=%d", result, installer.upgradeCalls)
	}
	updated := &installationv1.BootstrapInstallation{}
	if err := k8sClient.Get(context.Background(), types.NamespacedName{Name: item.Name}, updated); err != nil {
		t.Fatal(err)
	}
	if updated.Status.AppGroup.ReleaseName != "actual-release" || updated.Status.AppGroup.Name != "actual-release" {
		t.Fatalf("unexpected AppGroup reference: %+v", updated.Status.AppGroup)
	}
	if updated.Status.Phase != installationv1.BootstrapPhaseReady || updated.Status.Message != "ZPK 未返回更新结果" {
		t.Fatalf("unexpected update-check status: %#v", updated.Status)
	}
	if installer.lookupCalls != 1 {
		t.Fatalf("lookup calls = %d, want 1", installer.lookupCalls)
	}
}

func TestCompletedUpdateMarksReady(t *testing.T) {
	item := validInstallation()
	item.Generation = 2
	item.Finalizers = []string{installationv1.InstallationFinalizer}
	item.Spec.Artifact.Version = "latest"
	item.Status.Phase = installationv1.BootstrapPhaseInstalling
	item.Status.InstalledVersion = "1.0.0"
	installer := &fakeArtifactInstaller{installed: &installedArtifact{
		Name: "w7panel-higress", Namespace: "default", Version: "2.0.0", State: installedArtifactReady,
	}}
	k8sClient := fake.NewClientBuilder().WithScheme(bootstrapTestScheme(t)).WithStatusSubresource(item).WithObjects(item).Build()
	reconciler := &InstallationReconciler{Client: k8sClient, Scheme: bootstrapTestScheme(t), installer: installer, slots: newLeaseSlots(k8sClient, "default")}

	result, err := reconciler.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Name: item.Name}})
	if err != nil {
		t.Fatal(err)
	}
	updated := &installationv1.BootstrapInstallation{}
	if err := k8sClient.Get(context.Background(), types.NamespacedName{Name: item.Name}, updated); err != nil {
		t.Fatal(err)
	}
	if installer.upgradeCalls != 0 || updated.Status.Phase != installationv1.BootstrapPhaseReady {
		t.Fatalf("unexpected completed update: upgrades=%d status=%#v", installer.upgradeCalls, updated.Status)
	}
	if result.Requeue || result.RequeueAfter != time.Second {
		t.Fatalf("new generation during update must be reconciled: %#v", result)
	}
}

func TestReadyInstallationChecksZPKVersionWhenReconciled(t *testing.T) {
	item := validInstallation()
	item.Generation = 1
	item.Finalizers = []string{installationv1.InstallationFinalizer}
	item.Spec.Artifact.Version = "latest"
	item.Status.Phase = installationv1.BootstrapPhaseReady
	item.Status.ObservedGeneration = item.Generation
	installer := &fakeArtifactInstaller{installed: &installedArtifact{
		Name: "w7panel-higress", Namespace: "default", Version: "1.0.0", State: installedArtifactReady,
	}}
	k8sClient := fake.NewClientBuilder().WithScheme(bootstrapTestScheme(t)).WithStatusSubresource(item).WithObjects(item).Build()
	reconciler := &InstallationReconciler{Client: k8sClient, Scheme: bootstrapTestScheme(t), installer: installer, slots: newLeaseSlots(k8sClient, "default")}

	result, err := reconciler.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Name: item.Name}})
	if err != nil {
		t.Fatal(err)
	}
	if installer.installCalls != 0 {
		t.Fatalf("install calls = %d, want 0", installer.installCalls)
	}
	if installer.lookupCalls != 1 || installer.upgradeCalls != 1 {
		t.Fatalf("lookups=%d upgrades=%d; want 1, 1", installer.lookupCalls, installer.upgradeCalls)
	}
	if result.Requeue || result.RequeueAfter != updateCheckRetryInterval {
		t.Fatalf("ready installation check requeue = %#v, want %s", result, updateCheckRetryInterval)
	}
}

func TestReadyInstallationUpgradesToSpecifiedVersion(t *testing.T) {
	item := validInstallation()
	item.Generation = 2
	item.Finalizers = []string{installationv1.InstallationFinalizer}
	item.Spec.Artifact.Version = "2.0.0"
	item.Spec.Strategy.MaxRetries = ptr.To[int32](0)
	item.Status.Phase = installationv1.BootstrapPhaseReady
	item.Status.ObservedGeneration = item.Generation
	installer := &fakeArtifactInstaller{
		installed: &installedArtifact{Name: "w7panel-higress", Namespace: "default", Version: "1.0.0", State: installedArtifactReady},
		update:    &artifactUpdate{Version: "2.0.0"},
	}
	k8sClient := fake.NewClientBuilder().WithScheme(bootstrapTestScheme(t)).WithStatusSubresource(item).WithObjects(item).Build()
	reconciler := &InstallationReconciler{Client: k8sClient, Scheme: bootstrapTestScheme(t), installer: installer, slots: newLeaseSlots(k8sClient, "default")}

	result, err := reconciler.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Name: item.Name}})
	if err != nil {
		t.Fatal(err)
	}
	if installer.upgradeCalls != 1 {
		t.Fatalf("upgrade calls = %d, want 1", installer.upgradeCalls)
	}
	if result.RequeueAfter != 5*time.Second {
		t.Fatalf("upgrade requeue = %s, want 5s", result.RequeueAfter)
	}
	updated := &installationv1.BootstrapInstallation{}
	if err := k8sClient.Get(context.Background(), types.NamespacedName{Name: item.Name}, updated); err != nil {
		t.Fatal(err)
	}
	if updated.Status.Phase != installationv1.BootstrapPhaseInstalling || updated.Status.InstalledVersion != "1.0.0" {
		t.Fatalf("unexpected update status: %#v", updated.Status)
	}
}

func TestUpdateAtRetryLimitWaitsForNextCheckCycle(t *testing.T) {
	item := validInstallation()
	item.Finalizers = []string{installationv1.InstallationFinalizer}
	item.Status.Phase = installationv1.BootstrapPhaseFailed
	item.Status.RetryCount = defaultMaxRetries
	completedAt := metav1.NewTime(time.Now())
	item.Status.CompletedAt = &completedAt
	installer := &fakeArtifactInstaller{
		installed: &installedArtifact{Name: "w7panel-higress", Namespace: "default", Version: "1.0.0", State: installedArtifactReady},
		update:    &artifactUpdate{Version: "2.0.0"},
	}
	k8sClient := fake.NewClientBuilder().WithScheme(bootstrapTestScheme(t)).WithStatusSubresource(item).WithObjects(item).Build()
	reconciler := &InstallationReconciler{Client: k8sClient, Scheme: bootstrapTestScheme(t), installer: installer, slots: newLeaseSlots(k8sClient, "default")}

	result, err := reconciler.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Name: item.Name}})
	if err != nil {
		t.Fatal(err)
	}
	if installer.upgradeCalls != 1 || result.Requeue || result.RequeueAfter != 5*time.Second {
		t.Fatalf("ready AppGroup upgrade result: upgrades=%d result=%#v", installer.upgradeCalls, result)
	}
}

func TestReadyInstallationAutomaticallyUpgradesToLatestVersion(t *testing.T) {
	item := validInstallation()
	item.Generation = 2
	item.Finalizers = []string{installationv1.InstallationFinalizer}
	item.Spec.Artifact.Version = "latest"
	item.Status.Phase = installationv1.BootstrapPhaseReady
	item.Status.ObservedGeneration = item.Generation
	installer := &fakeArtifactInstaller{
		installed: &installedArtifact{Name: "w7panel-higress", Namespace: "default", Version: "1.0.0", State: installedArtifactReady},
		update:    &artifactUpdate{Version: "2.0.0"},
	}
	k8sClient := fake.NewClientBuilder().WithScheme(bootstrapTestScheme(t)).WithStatusSubresource(item).WithObjects(item).Build()
	reconciler := &InstallationReconciler{Client: k8sClient, Scheme: bootstrapTestScheme(t), installer: installer, slots: newLeaseSlots(k8sClient, "default")}

	if _, err := reconciler.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Name: item.Name}}); err != nil {
		t.Fatal(err)
	}
	if installer.upgradeCalls != 1 {
		t.Fatalf("upgrade calls = %d, want 1", installer.upgradeCalls)
	}
}

func TestSameAvailableVersionDoesNotUpdate(t *testing.T) {
	item := validInstallation()
	item.Generation = 1
	item.Finalizers = []string{installationv1.InstallationFinalizer}
	item.Spec.Artifact.Version = "2.0.0"
	item.Status.Phase = installationv1.BootstrapPhaseReady
	item.Status.ObservedGeneration = item.Generation
	installer := &fakeArtifactInstaller{
		installed: &installedArtifact{Name: "w7panel-higress", Namespace: "default", Version: "2.0.0", State: installedArtifactReady},
	}
	k8sClient := fake.NewClientBuilder().WithScheme(bootstrapTestScheme(t)).WithStatusSubresource(item).WithObjects(item).Build()
	reconciler := &InstallationReconciler{Client: k8sClient, Scheme: bootstrapTestScheme(t), installer: installer, slots: newLeaseSlots(k8sClient, "default")}

	result, err := reconciler.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Name: item.Name}})
	if err != nil {
		t.Fatal(err)
	}
	if installer.upgradeCalls != 0 || result.Requeue || result.RequeueAfter != 0 {
		t.Fatalf("same version should stop without requeue: upgrades=%d result=%#v", installer.upgradeCalls, result)
	}
}

func TestFailedApplicationAtRetryLimitRemainsIdle(t *testing.T) {
	item := validInstallation()
	item.Finalizers = []string{installationv1.InstallationFinalizer}
	item.Status = installationv1.BootstrapInstallationStatus{
		Phase:      installationv1.BootstrapPhaseFailed,
		RetryCount: defaultMaxRetries,
		Message:    "AppGroup 安装失败",
	}
	installer := &fakeArtifactInstaller{installed: &installedArtifact{
		Name: "w7panel-higress", Namespace: "default", State: installedArtifactFailed,
	}}
	k8sClient := fake.NewClientBuilder().WithScheme(bootstrapTestScheme(t)).WithStatusSubresource(item).WithObjects(item).Build()
	reconciler := &InstallationReconciler{Client: k8sClient, Scheme: bootstrapTestScheme(t), installer: installer, slots: newLeaseSlots(k8sClient, "default")}

	result, err := reconciler.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Name: item.Name}})
	if err != nil {
		t.Fatal(err)
	}
	if result.Requeue || result.RequeueAfter != 0 || installer.installCalls != 0 || installer.uninstallCalls != 0 {
		t.Fatalf("unexpected terminal retry activity: result=%#v installs=%d uninstalls=%d", result, installer.installCalls, installer.uninstallCalls)
	}
}

func TestFailedApplicationRetriesAfterMaxRetriesIncreases(t *testing.T) {
	item := validInstallation()
	item.Finalizers = []string{installationv1.InstallationFinalizer}
	item.Status = installationv1.BootstrapInstallationStatus{
		Phase:      installationv1.BootstrapPhaseFailed,
		RetryCount: defaultMaxRetries,
	}
	item.Spec.Strategy.MaxRetries = ptr.To(defaultMaxRetries + 1)
	installer := &fakeArtifactInstaller{installed: &installedArtifact{
		Name: "w7panel-higress", Namespace: "default", State: installedArtifactFailed,
	}}
	k8sClient := fake.NewClientBuilder().WithScheme(bootstrapTestScheme(t)).WithStatusSubresource(item).WithObjects(item).Build()
	reconciler := &InstallationReconciler{Client: k8sClient, Scheme: bootstrapTestScheme(t), installer: installer, slots: newLeaseSlots(k8sClient, "default")}

	if _, err := reconciler.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Name: item.Name}}); err != nil {
		t.Fatal(err)
	}
	if installer.uninstallCalls != 1 {
		t.Fatalf("uninstall calls = %d, want 1", installer.uninstallCalls)
	}
	updated := &installationv1.BootstrapInstallation{}
	if err := k8sClient.Get(context.Background(), types.NamespacedName{Name: item.Name}, updated); err != nil {
		t.Fatal(err)
	}
	if updated.Status.Phase != installationv1.BootstrapPhasePending || updated.Status.RetryCount != defaultMaxRetries+1 {
		t.Fatalf("unexpected retry status: %#v", updated.Status)
	}
}

func TestFailedApplicationStaysStoppedWhenAppGroupDisappears(t *testing.T) {
	item := validInstallation()
	item.Finalizers = []string{installationv1.InstallationFinalizer}
	item.Status = installationv1.BootstrapInstallationStatus{
		Phase:      installationv1.BootstrapPhaseFailed,
		RetryCount: defaultMaxRetries,
	}
	installer := &fakeArtifactInstaller{}
	k8sClient := fake.NewClientBuilder().WithScheme(bootstrapTestScheme(t)).WithStatusSubresource(item).WithObjects(item).Build()
	reconciler := &InstallationReconciler{Client: k8sClient, Scheme: bootstrapTestScheme(t), installer: installer, slots: newLeaseSlots(k8sClient, "default")}

	if _, err := reconciler.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Name: item.Name}}); err != nil {
		t.Fatal(err)
	}
	if installer.installCalls != 0 {
		t.Fatalf("install calls = %d, want 0", installer.installCalls)
	}
}

func TestFailedApplicationIsDeletedBeforeRetry(t *testing.T) {
	item := validInstallation()
	item.Finalizers = []string{installationv1.InstallationFinalizer}
	item.Status = installationv1.BootstrapInstallationStatus{
		Phase:       installationv1.BootstrapPhaseInstalling,
		OperationID: "failed-operation",
		StartedAt:   ptr.To(metav1.Now()),
	}
	installer := &fakeArtifactInstaller{installed: &installedArtifact{
		Name: "w7panel-higress", Namespace: "default", Identifie: "w7panel-higress",
		State: installedArtifactFailed,
	}}
	k8sClient := fake.NewClientBuilder().WithScheme(bootstrapTestScheme(t)).WithStatusSubresource(item).WithObjects(item).Build()
	reconciler := &InstallationReconciler{Client: k8sClient, Scheme: bootstrapTestScheme(t), installer: installer, slots: newLeaseSlots(k8sClient, "default")}
	request := ctrl.Request{NamespacedName: types.NamespacedName{Name: item.Name}}

	if _, err := reconciler.Reconcile(context.Background(), request); err != nil {
		t.Fatal(err)
	}
	if installer.uninstallCalls != 1 {
		t.Fatalf("uninstall calls = %d, want 1", installer.uninstallCalls)
	}
	updated := &installationv1.BootstrapInstallation{}
	if err := k8sClient.Get(context.Background(), request.NamespacedName, updated); err != nil {
		t.Fatal(err)
	}
	if updated.Status.Phase != installationv1.BootstrapPhasePending || updated.Status.RetryCount != 1 {
		t.Fatalf("unexpected retry status: %#v", updated.Status)
	}

	installer.installed = nil
	if _, err := reconciler.Reconcile(context.Background(), request); err != nil {
		t.Fatal(err)
	}
	if installer.installCalls != 1 {
		t.Fatalf("install calls after cleanup = %d, want 1", installer.installCalls)
	}
}

func TestFailedExistingApplicationCanBeDeletedForRetry(t *testing.T) {
	item := validInstallation()
	item.Finalizers = []string{installationv1.InstallationFinalizer}
	installer := &fakeArtifactInstaller{installed: &installedArtifact{
		Name: "w7panel-higress", Namespace: "default", Identifie: "w7panel-higress",
		State: installedArtifactFailed,
	}}
	k8sClient := fake.NewClientBuilder().WithScheme(bootstrapTestScheme(t)).WithStatusSubresource(item).WithObjects(item).Build()
	reconciler := &InstallationReconciler{Client: k8sClient, Scheme: bootstrapTestScheme(t), installer: installer, slots: newLeaseSlots(k8sClient, "default")}
	request := ctrl.Request{NamespacedName: types.NamespacedName{Name: item.Name}}

	if _, err := reconciler.Reconcile(context.Background(), request); err != nil {
		t.Fatal(err)
	}
	if installer.uninstallCalls != 1 {
		t.Fatalf("uninstall calls = %d, want 1", installer.uninstallCalls)
	}
	updated := &installationv1.BootstrapInstallation{}
	if err := k8sClient.Get(context.Background(), request.NamespacedName, updated); err != nil {
		t.Fatal(err)
	}
	if updated.Status.Phase != installationv1.BootstrapPhasePending {
		t.Fatalf("unexpected existing application status: %#v", updated.Status)
	}
}

func TestRetryAllowsConfiguredNumberOfRetries(t *testing.T) {
	item := validInstallation()
	item.Finalizers = []string{installationv1.InstallationFinalizer}
	k8sClient := fake.NewClientBuilder().WithScheme(bootstrapTestScheme(t)).WithStatusSubresource(item).WithObjects(item).Build()
	reconciler := &InstallationReconciler{Client: k8sClient}
	settings := installationSettings(item)
	key := types.NamespacedName{Name: item.Name}

	for failure := int32(1); failure <= settings.MaxRetries; failure++ {
		current := &installationv1.BootstrapInstallation{}
		if err := k8sClient.Get(context.Background(), key, current); err != nil {
			t.Fatal(err)
		}
		if _, err := reconciler.retry(context.Background(), current, settings, errors.New("install failed")); err != nil {
			t.Fatal(err)
		}
		if err := k8sClient.Get(context.Background(), key, current); err != nil {
			t.Fatal(err)
		}
		if current.Status.Phase != installationv1.BootstrapPhasePending || current.Status.RetryCount != failure {
			t.Fatalf("failure %d status = %#v", failure, current.Status)
		}
	}

	current := &installationv1.BootstrapInstallation{}
	if err := k8sClient.Get(context.Background(), key, current); err != nil {
		t.Fatal(err)
	}
	if _, err := reconciler.retry(context.Background(), current, settings, errors.New("install failed")); err != nil {
		t.Fatal(err)
	}
	if err := k8sClient.Get(context.Background(), key, current); err != nil {
		t.Fatal(err)
	}
	if current.Status.Phase != installationv1.BootstrapPhaseFailed || current.Status.RetryCount != settings.MaxRetries {
		t.Fatalf("terminal retry status = %#v", current.Status)
	}
}

func TestInvalidInstallationDoesNotInstall(t *testing.T) {
	item := validInstallation()
	item.Finalizers = []string{installationv1.InstallationFinalizer}
	item.Spec.Artifact.Source = "http://zpk.w7.cc/info/higress"
	installer := &fakeArtifactInstaller{}
	k8sClient := fake.NewClientBuilder().WithScheme(bootstrapTestScheme(t)).WithStatusSubresource(item).WithObjects(item).Build()
	reconciler := &InstallationReconciler{Client: k8sClient, Scheme: bootstrapTestScheme(t), installer: installer, slots: newLeaseSlots(k8sClient, "default")}
	if _, err := reconciler.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Name: item.Name}}); err != nil {
		t.Fatal(err)
	}
	updated := &installationv1.BootstrapInstallation{}
	if err := k8sClient.Get(context.Background(), types.NamespacedName{Name: item.Name}, updated); err != nil {
		t.Fatal(err)
	}
	if updated.Status.Phase != installationv1.BootstrapPhaseFailed || installer.installCalls != 0 {
		t.Fatalf("unexpected invalid-resource result: status=%#v installs=%d", updated.Status, installer.installCalls)
	}

	updated.Spec.Artifact.Source = validInstallation().Spec.Artifact.Source
	if err := k8sClient.Update(context.Background(), updated); err != nil {
		t.Fatal(err)
	}
	if _, err := reconciler.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Name: item.Name}}); err != nil {
		t.Fatal(err)
	}
	if installer.installCalls != 1 {
		t.Fatalf("install calls after fixing resource = %d, want 1", installer.installCalls)
	}
}

func TestAppGroupArtifactStateUsesDeploymentStatus(t *testing.T) {
	tests := []struct {
		name  string
		group *appgroupv1.AppGroup
		want  installedArtifactState
	}{
		{name: "deployed before workloads are ready", group: &appgroupv1.AppGroup{Status: appgroupv1.AppGroupStatus{
			Install: appgroupv1.InstallStatus{Phase: appgroupv1.StatusDeployed},
			Runtime: appgroupv1.RuntimeStatus{Ready: false},
		}}, want: installedArtifactReady},
		{name: "ready", group: &appgroupv1.AppGroup{Status: appgroupv1.AppGroupStatus{
			Install: appgroupv1.InstallStatus{Phase: appgroupv1.StatusDeployed},
			Runtime: appgroupv1.RuntimeStatus{Ready: true},
		}}, want: installedArtifactReady},
		{name: "installing", group: &appgroupv1.AppGroup{Status: appgroupv1.AppGroupStatus{
			Install: appgroupv1.InstallStatus{Phase: appgroupv1.StatusDeploying},
			Runtime: appgroupv1.RuntimeStatus{Ready: true},
		}}, want: installedArtifactInstalling},
		{name: "failed", group: &appgroupv1.AppGroup{Status: appgroupv1.AppGroupStatus{Install: appgroupv1.InstallStatus{Phase: appgroupv1.StatusFailed}}}, want: installedArtifactFailed},
		{name: "deleting", group: &appgroupv1.AppGroup{ObjectMeta: metav1.ObjectMeta{DeletionTimestamp: &metav1.Time{Time: time.Now()}}, Status: appgroupv1.AppGroupStatus{
			Install: appgroupv1.InstallStatus{Phase: appgroupv1.StatusDeployed},
			Runtime: appgroupv1.RuntimeStatus{Ready: true},
		}}, want: installedArtifactDeleting},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := appGroupArtifactState(test.group); got != test.want {
				t.Fatalf("state = %q, want %q", got, test.want)
			}
		})
	}
}

func TestInstallationPersistsResolvedApplicationBeforeWaiting(t *testing.T) {
	item := validInstallation()
	item.Finalizers = []string{installationv1.InstallationFinalizer}
	item.Spec.Target.Namespace = "tenant"
	target := &installationv1.ArtifactAppGroupStatus{ReleaseName: "actual-singleton", Namespace: "tenant", Name: "tenant.actual-singleton"}
	executor := &fakeArtifactInstaller{installGroup: target}
	c := fake.NewClientBuilder().WithScheme(bootstrapTestScheme(t)).WithStatusSubresource(item).WithObjects(item).Build()
	r := &InstallationReconciler{Client: c, installer: executor, slots: newLeaseSlots(c, "default")}
	key := types.NamespacedName{Name: item.Name}
	if _, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: key}); err != nil {
		t.Fatal(err)
	}
	current := &installationv1.BootstrapInstallation{}
	if err := c.Get(context.Background(), key, current); err != nil {
		t.Fatal(err)
	}
	if current.Status.AppGroup != *target || current.Status.Phase != installationv1.BootstrapPhaseInstalling {
		t.Fatalf("resolved application was not saved while waiting: %#v", current.Status)
	}
}

func TestAppliedDigestFollowsSubmittedGeneration(t *testing.T) {
	ctx := context.Background()
	item := validInstallation()
	item.Generation = 1
	item.Finalizers = []string{installationv1.InstallationFinalizer}
	item.Status.AppliedConfigDigest = "previous"
	executor := &fakeArtifactInstaller{}
	c := fake.NewClientBuilder().WithScheme(bootstrapTestScheme(t)).WithStatusSubresource(item).WithObjects(item).Build()
	r := &InstallationReconciler{Client: c, installer: executor, slots: newLeaseSlots(c, "default")}
	req := ctrl.Request{NamespacedName: types.NamespacedName{Name: item.Name}}
	run := func() {
		t.Helper()
		if _, err := r.Reconcile(ctx, req); err != nil {
			t.Fatal(err)
		}
		if err := c.Get(ctx, req.NamespacedName, item); err != nil {
			t.Fatal(err)
		}
	}
	submitted := installConfigurationDigest(item)
	run()
	if item.Status.PendingConfigDigest != submitted || item.Status.AppliedConfigDigest != "previous" {
		t.Fatalf("premature digest: %+v", item.Status)
	}
	item.Generation++
	item.Spec.InstallOptions.HelmValues = map[string]string{"mode": "new"}
	if err := c.Update(ctx, item); err != nil {
		t.Fatal(err)
	}
	executor.installed = &installedArtifact{Name: item.Spec.Target.ReleaseName, Namespace: "default", State: installedArtifactReady, Version: "1.0.0"}
	run()
	if item.Status.AppliedConfigDigest != submitted || item.Status.PendingConfigDigest != "" || item.Status.AppliedConfigDigest == installConfigurationDigest(item) {
		t.Fatalf("incorrect completion: %+v", item.Status)
	}
	executor.upgradeErr = errors.New("submission failed")
	run()
	if executor.forceCalls != 1 || item.Status.AppliedConfigDigest != submitted || item.Status.PendingConfigDigest != "" {
		t.Fatalf("failed update changed digest: %+v", item.Status)
	}
}

func TestDeletedAppGroupReconcilesSource(t *testing.T) {
	ctx := context.Background()
	scheme := bootstrapTestScheme(t)
	if err := installapi.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name                       string
		kind                       recordKind
		disabled, deleting         bool
		wantInstall, wantUninstall int
	}{
		{name: "preinstalled", kind: bootstrapRecord, wantInstall: 1},
		{name: "installed", kind: installRecord, wantInstall: 1},
		{name: "disabled", kind: installRecord, disabled: true},
		{name: "disabled preinstall", kind: bootstrapRecord, disabled: true},
		{name: "uninstalling", kind: installRecord, deleting: true, wantUninstall: 1},
		{name: "removing preinstall", kind: bootstrapRecord, deleting: true, wantUninstall: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			item := validInstallation()
			item.Finalizers = []string{addon.Finalizer}
			item.Spec.Target.Namespace = "tenant"
			item.Spec.Enabled = ptr.To(!tc.disabled)
			item.Spec.UpdatePolicy = "Manual"
			item.Status.Phase = installationv1.BootstrapPhaseReady
			item.Status.AppGroup = addon.AppGroupReference{Namespace: "tenant", Name: "tenant.actual-release", ReleaseName: "actual-release"}
			if tc.deleting {
				now := metav1.Now()
				item.DeletionTimestamp = &now
			}
			var record client.Object = item
			if tc.kind == installRecord {
				item.Namespace = "tenant"
				record = &installapi.Install{ObjectMeta: item.ObjectMeta, Status: item.Status, Spec: installapi.ZpkInstallSpec{
					Enabled: item.Spec.Enabled, ReleaseName: item.Spec.Target.ReleaseName, RepoURL: item.Spec.Artifact.Source, UpdatePolicy: "Manual",
				}}
			}
			raw, err := json.Marshal(recordReference(item))
			if err != nil {
				t.Fatal(err)
			}
			group := &appgroupv1.AppGroup{ObjectMeta: metav1.ObjectMeta{
				Namespace: "tenant", Name: "actual-release", Annotations: map[string]string{addon.RecordAnnotation: string(raw)},
			}}
			c := fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(record).WithObjects(record).Build()
			executor := &fakeArtifactInstaller{}
			r := &InstallationReconciler{Client: c, kind: tc.kind, installer: executor, slots: newLeaseSlots(c, "default")}
			q := workqueue.NewTypedRateLimitingQueue(workqueue.DefaultTypedControllerRateLimiter[ctrl.Request]())
			defer q.ShutDown()
			r.enqueueDeletedAppGroup(ctx, event.DeleteEvent{Object: group.ClusterCopy()}, q)
			r.enqueueDeletedAppGroup(ctx, event.DeleteEvent{Object: group.ClusterCopy()}, q)
			if q.Len() != 1 {
				t.Fatalf("expected one queued declaration, got %d", q.Len())
			}
			req, _ := q.Get()
			defer q.Done(req)
			if req.NamespacedName != client.ObjectKeyFromObject(record) {
				t.Fatalf("queued wrong declaration: %v", req)
			}
			if _, err := r.Reconcile(ctx, req); err != nil {
				t.Fatal(err)
			}
			if executor.installCalls != tc.wantInstall || executor.uninstallCalls != tc.wantUninstall {
				t.Fatalf("install calls = %d, uninstall calls = %d", executor.installCalls, executor.uninstallCalls)
			}
		})
	}
}

func TestDeletedAppGroupIgnoresUnrelatedSources(t *testing.T) {
	item := validInstallation()
	c := fake.NewClientBuilder().WithScheme(bootstrapTestScheme(t)).WithObjects(item).Build()
	r := &InstallationReconciler{Client: c, kind: bootstrapRecord}
	raw, err := json.Marshal(recordReference(item))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, namespace, release, source string
	}{
		{"local", "default", "w7panel-higress", ""},
		{"malformed", "default", "w7panel-higress", "{"},
		{"removed", "default", "w7panel-higress", `{"resource":"bootstrapinstalls","name":"gone","uid":"installation-uid"}`},
		{"stale UID", "default", "w7panel-higress", `{"resource":"bootstrapinstalls","name":"w7panel-default-higress","uid":"old"}`},
		{"wrong kind", "default", "w7panel-higress", `{"resource":"installs","name":"w7panel-default-higress","uid":"installation-uid"}`},
		{"different namespace", "elsewhere", "w7panel-higress", string(raw)},
		{"different group", "default", "other", string(raw)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			q := workqueue.NewTypedRateLimitingQueue(workqueue.DefaultTypedControllerRateLimiter[ctrl.Request]())
			defer q.ShutDown()
			group := &appgroupv1.AppGroup{ObjectMeta: metav1.ObjectMeta{
				Namespace: tc.namespace, Name: tc.release, Annotations: map[string]string{addon.RecordAnnotation: tc.source},
			}}
			r.enqueueDeletedAppGroup(context.Background(), event.DeleteEvent{Object: group.ClusterCopy()}, q)
			if q.Len() != 0 {
				t.Fatal("queued an unrelated declaration")
			}
		})
	}
}

// Simulate an API write between the reconciler's read and its first write.
type concurrentRecordReader struct {
	client.Client
	changed bool
}

func (r *concurrentRecordReader) Get(ctx context.Context, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
	if err := r.Client.Get(ctx, key, obj, opts...); err != nil || r.changed {
		return err
	}
	latest := obj.DeepCopyObject().(client.Object)
	latest.SetAnnotations(map[string]string{"external": "preserved"})
	latest.SetGeneration(2)
	switch record := latest.(type) {
	case *installapi.Install:
		record.Spec.Version = "2.0.0"
	case *installationv1.BootstrapInstallation:
		record.Spec.Artifact.Version = "2.0.0"
	}
	r.changed = true
	return r.Client.Update(ctx, latest)
}

func TestInstallationRecordConflictRequeues(t *testing.T) {
	for _, scenario := range []struct {
		name      string
		kind      recordKind
		finalizer bool
	}{
		{"install-status", installRecord, true}, {"bootstrap-status", bootstrapRecord, true},
		{"install-finalizer", installRecord, false}, {"bootstrap-finalizer", bootstrapRecord, false},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			ctx := context.Background()
			item := validInstallation()
			item.Generation = 1
			if scenario.finalizer {
				item.Finalizers = []string{installationv1.InstallationFinalizer}
			}
			var obj client.Object = item
			scheme := bootstrapTestScheme(t)
			if scenario.kind == installRecord {
				if err := installapi.AddToScheme(scheme); err != nil {
					t.Fatal(err)
				}
				task := &installapi.Install{ObjectMeta: item.ObjectMeta, Spec: installapi.ZpkInstallSpec{RepoURL: item.Spec.Artifact.Source, ReleaseName: item.Spec.Target.ReleaseName}}
				task.Namespace = "tenant"
				obj = task
			}
			c := fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(obj).WithObjects(obj).Build()
			executor := &fakeArtifactInstaller{}
			r := &InstallationReconciler{Client: c, recordReader: &concurrentRecordReader{Client: c}, kind: scenario.kind, installer: executor, slots: newLeaseSlots(c, "default")}
			req := ctrl.Request{NamespacedName: client.ObjectKeyFromObject(obj)}
			result, err := r.Reconcile(ctx, req)
			if err != nil || result.RequeueAfter != time.Second || executor.installCalls != 0 {
				t.Fatalf("conflict: result=%v err=%v calls=%d", result, err, executor.installCalls)
			}
			for i := 0; i < 3; i++ {
				if _, err := r.Reconcile(ctx, req); err != nil {
					t.Fatal(err)
				}
			}
			got, err := r.loadRecord(ctx, req.NamespacedName)
			if err != nil {
				t.Fatal(err)
			}
			if got.Annotations["external"] != "preserved" || got.Spec.Artifact.Version != "2.0.0" || got.Status.ObservedGeneration != 2 || executor.installCalls != 1 {
				t.Fatalf("version=%q generation=%d calls=%d", got.Spec.Artifact.Version, got.Status.ObservedGeneration, executor.installCalls)
			}
		})
	}
}

func TestAutoCheckDoesNotTriggerItself(t *testing.T) {
	for _, version := range []string{"", "latest"} {
		t.Run("target="+version, func(t *testing.T) {
			ctx := context.Background()
			item := validInstallation()
			item.Generation = 1
			item.Finalizers = []string{installationv1.InstallationFinalizer}
			item.Spec.Artifact.Version = version
			item.Status.Phase = installationv1.BootstrapPhaseReady
			item.Status.ObservedGeneration = 1
			c := fake.NewClientBuilder().WithScheme(bootstrapTestScheme(t)).WithStatusSubresource(item).WithObjects(item).Build()
			f := &fakeArtifactInstaller{installed: &installedArtifact{Name: "w7panel-higress", Namespace: "default", Version: "1.0.0", State: installedArtifactReady}, update: &artifactUpdate{Version: "1.0.0", Unchanged: true}}
			r := &InstallationReconciler{Client: c, recordReader: c, installer: f, slots: newLeaseSlots(c, "default")}
			req := ctrl.Request{NamespacedName: client.ObjectKeyFromObject(item)}
			for i := 0; i < 5; i++ {
				before, err := r.loadRecord(ctx, req.NamespacedName)
				if err != nil {
					t.Fatal(err)
				}
				result, err := r.Reconcile(ctx, req)
				if err != nil {
					t.Fatal(err)
				}
				after, err := r.loadRecord(ctx, req.NamespacedName)
				if err != nil {
					t.Fatal(err)
				}
				if f.upgradeCalls != 1 || result.RequeueAfter < autoCheckInterval-time.Minute || (i > 0 && after.ResourceVersion != before.ResourceVersion) || recordChanged(event.UpdateEvent{ObjectOld: before, ObjectNew: after}) {
					t.Fatalf("pass %d checks=%d result=%v rv=%s->%s", i, f.upgradeCalls, result, before.ResourceVersion, after.ResourceVersion)
				}
			}
			current, err := r.loadRecord(ctx, req.NamespacedName)
			if err != nil {
				t.Fatal(err)
			}
			current.Status.CompletedAt = &metav1.Time{Time: time.Now().Add(-2 * autoCheckInterval)}
			if err := r.writeRecordStatus(ctx, current, nil); err != nil {
				t.Fatal(err)
			}
			if _, err := r.Reconcile(ctx, req); err != nil || f.upgradeCalls != 2 {
				t.Fatalf("next check: %d %v", f.upgradeCalls, err)
			}
		})
	}
}

func TestRecordChangedLifecycle(t *testing.T) {
	for _, obj := range []client.Object{validInstallation(), &installapi.Install{}} {
		for _, change := range []func(client.Object){
			func(o client.Object) { o.SetGeneration(2) },
			func(o client.Object) { o.SetAnnotations(map[string]string{addon.MigrationHold: "false"}) },
			func(o client.Object) { o.SetFinalizers([]string{addon.Finalizer}) },
			func(o client.Object) { now := metav1.Now(); o.SetDeletionTimestamp(&now) },
		} {
			next := obj.DeepCopyObject().(client.Object)
			change(next)
			if !recordChanged(event.UpdateEvent{ObjectOld: obj, ObjectNew: next}) {
				t.Fatalf("missed %T lifecycle change", obj)
			}
		}
	}
}

func TestArtifactLookupUsesAppGroupKey(t *testing.T) {
	item := validInstallation()
	key := artifactGroupKey(item)
	group := &appgroupv1.AppGroup{ObjectMeta: metav1.ObjectMeta{Name: key.Name, UID: "mixed", Labels: map[string]string{appgroupv1.NamespaceLabel: targetNamespace(item), appgroupv1.ResourceTypeLabel: "batch"}}}
	c := fake.NewClientBuilder().WithScheme(bootstrapTestScheme(t)).WithObjects(group).Build()
	found, err := findArtifactGroup(t.Context(), c, item)
	if err != nil || found == nil || found.UID != group.UID {
		t.Fatalf("lookup=%v, %v", found, err)
	}
}
