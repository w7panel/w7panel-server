package install

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	addon "github.com/w7panel/w7panel/k8s/pkg/apis/addon/v1alpha1"
	bootstrap "github.com/w7panel/w7panel/k8s/pkg/apis/bootstrapinstallation/v1alpha1"
	install "github.com/w7panel/w7panel/k8s/pkg/apis/zpkinstall/v1alpha1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/client-go/util/workqueue"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/event"
)

var errRecordConflict = errors.New("安装记录版本冲突")

func recordWriteError(err error) error {
	if apierrors.IsConflict(err) {
		return fmt.Errorf("%w: %w", errRecordConflict, err)
	}
	return err
}

type recordKind int

const (
	bootstrapRecord recordKind = iota
	installRecord
)

func bootstrapFor(task *install.Install) *bootstrap.BootstrapInstallation {
	spec := task.Spec.DeepCopy()
	retries := spec.MaxRetries
	return &bootstrap.BootstrapInstallation{
		TypeMeta: task.TypeMeta, ObjectMeta: *task.ObjectMeta.DeepCopy(), Status: *task.Status.DeepCopy(),
		Spec: bootstrap.BootstrapInstallationSpec{
			Manager: spec.Manager, Enabled: spec.Enabled, UserRef: spec.UserRef, BuyerConsoleUID: spec.BuyerConsoleUID,
			UpdatePolicy: spec.UpdatePolicy, CRDApprovalDigest: spec.CRDApprovalDigest, ThirdpartyCDTokenRef: spec.ThirdpartyCDTokenRef,
			RegistryAuthRef: spec.RegistryAuthRef, Request: spec,
			Strategy:       bootstrap.BootstrapStrategy{MaxRetries: &retries},
			Artifact:       bootstrap.ArtifactReference{Name: task.Name, Identifie: "", Source: spec.RepoURL, Version: spec.Version},
			Target:         bootstrap.ArtifactTarget{Namespace: task.Namespace, ReleaseName: spec.ReleaseName},
			InstallOptions: bootstrap.BootstrapInstallOptions{Items: spec.InstallOptions},
		},
	}
}

func (r *InstallationReconciler) liveReader() client.Reader {
	if r.recordReader != nil {
		return r.recordReader
	}
	return r.Client
}

// loadRecord adapts only installation records; the Kubernetes client stays unchanged.
func (r *InstallationReconciler) loadRecord(ctx context.Context, key client.ObjectKey) (*bootstrap.BootstrapInstallation, error) {
	reader := r.liveReader()
	if r.kind == bootstrapRecord {
		item := &bootstrap.BootstrapInstallation{}
		if err := reader.Get(ctx, key, item); err != nil {
			return nil, err
		}
		return item, nil
	}
	task := &install.Install{}
	if err := reader.Get(ctx, key, task); err != nil {
		return nil, err
	}
	if task.Spec.Namespace != "" && task.Spec.Namespace != task.Namespace {
		return nil, fmt.Errorf("Install spec.namespace must match metadata.namespace")
	}
	return bootstrapFor(task), nil
}

func (r *InstallationReconciler) patchRecord(ctx context.Context, item, base *bootstrap.BootstrapInstallation) error {
	lock := client.MergeFromWithOptimisticLock{}
	if r.kind == bootstrapRecord {
		return recordWriteError(r.Client.Patch(ctx, item, client.MergeFromWithOptions(base, lock)))
	}
	// Only metadata changed. Do not copy spec from a second, potentially stale read.
	before := &install.Install{ObjectMeta: *base.ObjectMeta.DeepCopy()}
	task := &install.Install{ObjectMeta: *item.ObjectMeta.DeepCopy()}
	if err := r.Client.Patch(ctx, task, client.MergeFromWithOptions(before, lock)); err != nil {
		return recordWriteError(err)
	}
	item.ResourceVersion = task.ResourceVersion
	return nil
}

func (r *InstallationReconciler) writeRecordStatus(ctx context.Context, item, base *bootstrap.BootstrapInstallation) error {
	// An outdated CRD silently prunes unknown status fields. Never delete
	// workloads unless the API server actually retained their recovery data.
	expected := item.Status
	check := func(st bootstrap.BootstrapInstallationStatus) error {
		if st.AppGroup != expected.AppGroup || st.SuspendedHPAs != expected.SuspendedHPAs || st.SuspendedPods != expected.SuspendedPods ||
			st.SuspendedSpecDigest != expected.SuspendedSpecDigest || st.AppliedConfigDigest != expected.AppliedConfigDigest ||
			st.PendingConfigDigest != expected.PendingConfigDigest {
			return fmt.Errorf("安装状态字段未持久化，请先更新 Install 和 BootstrapInstall CRD")
		}
		return nil
	}
	if r.kind == bootstrapRecord {
		var err error
		if base == nil {
			err = r.Client.Status().Update(ctx, item)
		} else {
			err = r.Client.Status().Patch(ctx, item, client.MergeFromWithOptions(base, client.MergeFromWithOptimisticLock{}))
		}
		if err != nil {
			return recordWriteError(err)
		}
		return check(item.Status)
	}
	// The status subresource preserves spec and checks the original resourceVersion.
	task := &install.Install{ObjectMeta: *item.ObjectMeta.DeepCopy(), Status: *item.Status.DeepCopy()}
	if err := r.Client.Status().Update(ctx, task); err != nil {
		return recordWriteError(err)
	}
	item.ResourceVersion = task.ResourceVersion
	return check(task.Status)
}

func recordReference(item *bootstrap.BootstrapInstallation) addon.RecordReference {
	resource := "bootstrapinstalls"
	if item.Namespace != "" {
		resource = "installs"
	}
	return addon.RecordReference{Resource: resource, Namespace: item.Namespace, Name: item.Name, UID: item.UID}
}

// Wait for actual removal, not the update that starts AppGroup cleanup.
func (r *InstallationReconciler) enqueueDeletedAppGroup(ctx context.Context, e event.DeleteEvent, q workqueue.TypedRateLimitingInterface[ctrl.Request]) {
	raw := e.Object.GetAnnotations()[addon.RecordAnnotation]
	var ref addon.RecordReference
	if raw == "" || json.Unmarshal([]byte(raw), &ref) != nil || ref.Name == "" || ref.UID == "" {
		return
	}
	if r.kind == installRecord {
		if ref.Resource != "installs" || ref.Namespace != e.Object.GetLabels()["w7panel.com/namespace"] {
			return
		}
	} else if ref.Resource != "bootstrapinstalls" || ref.Namespace != "" {
		return
	}

	// A delayed delete must not wake a replacement declaration with the same name.
	key := client.ObjectKey{Namespace: ref.Namespace, Name: ref.Name}
	item, err := r.loadRecord(ctx, key)
	if err != nil {
		if client.IgnoreNotFound(err) != nil {
			ctrl.LoggerFrom(ctx).Error(err, "读取已删除应用的安装记录失败", "record", key)
		}
		return
	}
	if item.UID == ref.UID && targetNamespace(item) == e.Object.GetLabels()["w7panel.com/namespace"] && artifactGroupKey(item) == client.ObjectKeyFromObject(e.Object) {
		q.Add(ctrl.Request{NamespacedName: key})
	}
}
