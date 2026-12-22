package appgroup

import (
	"context"
	"encoding/json"
	"strconv"

	addon "github.com/w7panel/w7panel/k8s/pkg/apis/addon/v1alpha1"
	api "github.com/w7panel/w7panel/k8s/pkg/apis/appgroup/v1alpha1"
	bootstrap "github.com/w7panel/w7panel/k8s/pkg/apis/bootstrapinstallation/v1alpha1"
	install "github.com/w7panel/w7panel/k8s/pkg/apis/zpkinstall/v1alpha1"
	appsv1 "k8s.io/api/apps/v1"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// InstallationGroupKey uses the actual instance once ZPK resolves its release.
func InstallationGroupKey(namespace, release string, ref addon.AppGroupReference) client.ObjectKey {
	if ref.Name != "" {
		return client.ObjectKey{Name: ref.Name}
	}
	if ref.ReleaseName != "" {
		release = ref.ReleaseName
	}
	return api.ClusterKey(namespace, release)
}

// A second declaration can legitimately target the same release. A Ready
// record alone cannot invalidate a different declaration's suspension.
func legacyResumeAllowed(ctx context.Context, reader client.Reader, group *api.AppGroup) (bool, error) {
	var source addon.RecordReference
	if raw := group.Annotations[addon.RecordAnnotation]; raw != "" {
		if json.Unmarshal([]byte(raw), &source) != nil || source.UID == "" {
			return false, nil
		}
	}
	target := api.ClusterKey(group.Namespace, group.Name)
	found := false
	check := func(record client.Object, release string, enabled *bool, status addon.LifecycleStatus) bool {
		if InstallationGroupKey(group.Namespace, release, status.AppGroup) != target {
			return true
		}
		a := record.GetAnnotations()
		if record.GetDeletionTimestamp() != nil || a[addon.MigrationHold] == "true" ||
			!ptr.Deref(enabled, false) || status.SuspendedSpecDigest != "" || status.SuspendedHPAs != "" || status.SuspendedPods != "" {
			return false
		}
		resource := "bootstrapinstalls"
		if record.GetNamespace() != "" {
			resource = "installs"
		}
		if source.UID == "" || (source.UID == record.GetUID() && source.Name == record.GetName() &&
			source.Namespace == record.GetNamespace() && source.Resource == resource) {
			found = true
		}
		return true
	}
	records := &install.InstallList{}
	if err := reader.List(ctx, records, client.InNamespace(group.Namespace)); err != nil {
		return false, err
	}
	for i := range records.Items {
		rec := &records.Items[i]
		if rec.Spec.Namespace != "" && rec.Spec.Namespace != rec.Namespace {
			continue
		}
		if !check(rec, rec.Spec.ReleaseName, rec.Spec.Enabled, rec.Status) {
			return false, nil
		}
	}
	boot := &bootstrap.BootstrapInstallList{}
	if err := reader.List(ctx, boot); err != nil {
		return false, err
	}
	for i := range boot.Items {
		rec := &boot.Items[i]
		ns := rec.Spec.Target.Namespace
		if ns == "" {
			ns = "default"
		}
		if ns == group.Namespace && !check(rec, rec.Spec.Target.ReleaseName, rec.Spec.Enabled, rec.Status) {
			return false, nil
		}
	}
	return found, nil
}

// Recheck old, unattributed replica snapshots before the scheduler can
// enforce zero. Leave actual scaling to normal admission, never replay a
// historical replica count into a running or manually stopped workload.
func (r *Reconciler) repairLegacyResume(ctx context.Context, group *api.AppGroup, resources []*groupedResource) (bool, error) {
	changed := false
	for _, entry := range resources {
		obj := entry.object
		a := obj.GetAnnotations()
		if obj.GetDeletionTimestamp() != nil || a[addon.ResumeAnnotation] == "" ||
			obj.GetLabels()[InstallJobAppGroupNamespaceLabel] != "" {
			continue
		}
		var replicas *int32
		switch v := obj.(type) {
		case *appsv1.Deployment:
			replicas = v.Spec.Replicas
		case *appsv1.StatefulSet:
			replicas = v.Spec.Replicas
		default:
			continue
		}
		var saved map[string]*int32
		if json.Unmarshal([]byte(a[addon.ResumeAnnotation]), &saved) != nil {
			continue
		}
		if n, ok := saved["0"]; !ok || len(saved) != 1 || n != nil && *n < 0 {
			continue
		}
		if !changed {
			ok, err := legacyResumeAllowed(ctx, r.liveReader, group)
			if err != nil || !ok {
				return false, err
			}
		}
		base := obj.DeepCopyObject().(client.Object)
		delete(a, addon.ResumeAnnotation)
		current := ptr.Deref(replicas, 1)
		if a[desiredReplicasAnnotation] == "" {
			for _, old := range group.Status.Scheduling.Items {
				if old.Kind != entry.kind || old.Name != obj.GetName() || old.UID != string(obj.GetUID()) {
					continue
				}
				// Preserve higher queued targets. A manual stop wins over a
				// stale scheduling decision for the same object.
				if current > old.DesiredReplicas || current == 0 && a["w7panel.com/replicas-before-stop"] != "" && old.DesiredReplicas > 0 {
					a[desiredReplicasAnnotation] = strconv.Itoa(int(current))
				}
				break
			}
		}
		obj.SetAnnotations(a)
		if err := r.Patch(ctx, obj, client.MergeFromWithOptions(base, client.MergeFromWithOptimisticLock{})); err != nil {
			return false, err
		}
		changed = true
	}
	return changed, nil
}
