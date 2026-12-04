package install

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"

	addon "github.com/w7panel/w7panel/k8s/pkg/apis/addon/v1alpha1"
	appgroup "github.com/w7panel/w7panel/k8s/pkg/apis/appgroup/v1alpha1"
	api "github.com/w7panel/w7panel/k8s/pkg/apis/bootstrapinstallation/v1alpha1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	utiljson "k8s.io/apimachinery/pkg/util/json"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"time"
)

const resumeAnnotation = "addon.w7panel.com/resume"
const disabledAnnotation = "addon.w7panel.com/disabled"
const hpaAnnotation = "addon.w7panel.com/suspended-hpas"

func (r *InstallationReconciler) restoreIfDisabled(ctx context.Context, item *api.BootstrapInstallation) (bool, error) {
	group, err := findArtifactGroup(ctx, r.Client, item)
	if err != nil || group == nil {
		return false, err
	}
	if group.Annotations[disabledAnnotation] == "" {
		return false, nil
	}
	_, err = r.reconcileEnabled(ctx, item, true)
	return true, err
}
func (r *InstallationReconciler) reconcileEnabled(ctx context.Context, item *api.BootstrapInstallation, enabled bool) (ctrl.Result, error) {
	group, err := findArtifactGroup(ctx, r.Client, item)
	if err != nil {
		return ctrl.Result{}, err
	}
	if group == nil {
		return ctrl.Result{}, r.updateStatus(ctx, item, "Disabled", "应用未安装，保持停用", nil, false)
	}
	if !enabled {
		// Persist before touching workloads; retries and controller restarts must
		// retain the first snapshot, including edits made while disabled.
		if item.Status.SuspendedSpecDigest == "" {
			item.Status.SuspendedSpecDigest = suspensionSpecDigest(item)
			if err := r.writeRecordStatus(ctx, item, nil); err != nil {
				return ctrl.Result{}, err
			}
		}
		base := group.DeepCopy()
		if group.Annotations == nil {
			group.Annotations = map[string]string{}
		}
		group.Annotations[disabledAnnotation] = "true"
		if err := r.Patch(ctx, group, client.MergeFrom(base)); err != nil {
			return ctrl.Result{}, err
		}
		if err := r.suspendHPAs(ctx, group); err != nil {
			return ctrl.Result{}, err
		}
	}
	running := false
	owners := map[string]bool{}
	for _, deploy := range group.Status.DeployItems {
		for _, ref := range deploy.ResourceList {
			if ref.Kind == "Pod" && (ref.Namespace == "" || ref.Namespace == group.Namespace) {
				owners["Pod/"+ref.Name] = true
			}
		}
	}
	for _, resource := range []struct{ apiVersion, kind string }{
		{"apps/v1", "Deployment"}, {"apps/v1", "StatefulSet"}, {"apps/v1", "ReplicaSet"}, {"apps/v1", "DaemonSet"}, {"batch/v1", "CronJob"}, {"batch/v1", "Job"},
	} {
		list := &unstructured.UnstructuredList{}
		list.SetAPIVersion(resource.apiVersion)
		list.SetKind(resource.kind + "List")
		if err := r.List(ctx, list, client.InNamespace(group.Namespace), client.MatchingLabels{"w7.cc/group-name": group.Name}); err != nil {
			return ctrl.Result{}, err
		}
		// Include workloads collected by AppGroup even if a third-party Chart lacks panel labels.
		byName := map[string]*unstructured.Unstructured{}
		for idx := range list.Items {
			obj := &list.Items[idx]
			byName[obj.GetName()] = obj
		}
		for _, deploy := range group.Status.DeployItems {
			for _, ref := range deploy.ResourceList {
				if ref.Kind != resource.kind || (ref.Namespace != "" && ref.Namespace != group.Namespace) {
					continue
				}
				if _, exists := byName[ref.Name]; exists {
					continue
				}
				obj := &unstructured.Unstructured{}
				obj.SetAPIVersion(resource.apiVersion)
				obj.SetKind(resource.kind)
				if err := r.Get(ctx, client.ObjectKey{Namespace: group.Namespace, Name: ref.Name}, obj); err != nil {
					if apierrors.IsNotFound(err) {
						continue
					}
					return ctrl.Result{}, err
				}
				byName[ref.Name] = obj
			}
		}
		if resource.kind == "Job" {
			all := &unstructured.UnstructuredList{}
			all.SetAPIVersion("batch/v1")
			all.SetKind("JobList")
			if err := r.List(ctx, all, client.InNamespace(group.Namespace)); err != nil {
				return ctrl.Result{}, err
			}
			for idx := range all.Items {
				obj := &all.Items[idx]
				for _, owner := range obj.GetOwnerReferences() {
					if owner.Kind == "CronJob" && owners["CronJob/"+owner.Name] {
						byName[obj.GetName()] = obj
					}
				}
			}
		}
		for name := range byName {
			owners[resource.kind+"/"+name] = true
		}
		for _, obj := range byName {
			// Deployment owns its ReplicaSet counts and their restoration.
			if resource.kind == "ReplicaSet" {
				if owner := metav1.GetControllerOf(obj); owner != nil && owner.Kind == "Deployment" {
					continue
				}
			}
			base := obj.DeepCopy()
			if !enabled {
				path := []string{"status", "replicas"}
				if obj.GetKind() == "DaemonSet" {
					path = []string{"status", "currentNumberScheduled"}
				}
				if obj.GetKind() == "Job" {
					path = []string{"status", "active"}
				}
				count, _, _ := unstructured.NestedInt64(obj.Object, path...)
				running = running || count > 0
			}
			if err := setWorkloadEnabled(obj, enabled); err != nil {
				return ctrl.Result{}, err
			}
			if err := r.Patch(ctx, obj, client.MergeFrom(base)); err != nil {
				return ctrl.Result{}, err
			}
		}
	}
	if err := r.setBarePodsEnabled(ctx, group, enabled); err != nil {
		return ctrl.Result{}, err
	}
	if !enabled {
		active, err := r.applicationPodsRunning(ctx, group, owners)
		if err != nil {
			return ctrl.Result{}, err
		}
		running = running || active
	}
	if enabled {
		if err := r.restoreHPAs(ctx, group); err != nil {
			return ctrl.Result{}, err
		}
		// Consume only a pure lifecycle change. Existing pending updates and
		// configuration changes made before or during suspension still apply.
		unchanged := item.Status.SuspendedSpecDigest == suspensionSpecDigest(item)
		if strings.TrimSpace(item.Spec.Artifact.Version) != "" && !isLatestVersion(item.Spec.Artifact.Version) && compareVersions(item.Spec.Artifact.Version, group.Spec.Version) != 0 {
			unchanged = false
		}
		if digest := group.Annotations[appliedConfigAnnotation]; digest != "" {
			unchanged = unchanged && digest == installConfigurationDigest(item)
		}
		if unchanged && item.Status.Reason != "ConfigurationChanged" && item.Status.Reason != "VersionUpdatePending" {
			item.Status.ObservedGeneration = item.Generation
			item.Status.Reason = "Resumed"
		}
		item.Status.SuspendedSpecDigest = ""
		item.Status.OperationID = ""
		item.Status.StartedAt = nil
		// Save the observation before clearing the application marker so a
		// conflicting status update cannot fall through to installation.
		if err := r.updateStatus(ctx, item, "Pending", "已恢复停用前的运行配置", nil, false); err != nil {
			return ctrl.Result{}, err
		}
		base := group.DeepCopy()
		delete(group.Annotations, disabledAnnotation)
		if err := r.Patch(ctx, group, client.MergeFrom(base)); err != nil {
			return ctrl.Result{}, err
		}
		return ctrl.Result{RequeueAfter: 5 * time.Second}, nil
	}
	r.releaseOperation(ctx, item)
	if running {
		return ctrl.Result{RequeueAfter: 5 * time.Second}, r.updateStatus(ctx, item, "Disabling", "正在等待所属 Pod 退出", nil, false)
	}
	return ctrl.Result{RequeueAfter: 15 * time.Second}, r.updateStatus(ctx, item, "Disabled", "已停用，所属工作负载期望实例数为 0", nil, false)
}

// Each workload stores only the fields changed by suspension, atomically with
// the change. Repeated suspension never overwrites the original desired count.
func setWorkloadEnabled(obj *unstructured.Unstructured, enabled bool) error {
	annotations := obj.GetAnnotations()
	if annotations == nil {
		annotations = map[string]string{}
	}
	fields := [][]string{{"spec", "replicas"}}
	switch obj.GetKind() {
	case "CronJob", "Job":
		fields = [][]string{{"spec", "suspend"}}
	case "DaemonSet":
		fields = [][]string{{"spec", "template", "spec", "affinity"}}
	}
	saved := map[string]interface{}{}
	if raw := annotations[resumeAnnotation]; raw != "" {
		if err := utiljson.Unmarshal([]byte(raw), &saved); err != nil {
			return fmt.Errorf("invalid resume snapshot for %s/%s", obj.GetKind(), obj.GetName())
		}
	}
	if enabled {
		if len(saved) == 0 {
			return nil
		}
		for idx, path := range fields {
			value := saved[fmt.Sprint(idx)]
			if value == nil {
				unstructured.RemoveNestedField(obj.Object, path...)
			} else {
				if err := unstructured.SetNestedField(obj.Object, value, path...); err != nil {
					return err
				}
			}
		}
		delete(annotations, resumeAnnotation)
		obj.SetAnnotations(annotations)
		return nil
	}
	if len(saved) == 0 {
		for idx, path := range fields {
			value, _, err := unstructured.NestedFieldCopy(obj.Object, path...)
			if err != nil {
				return err
			}
			saved[fmt.Sprint(idx)] = value
		}
		data, err := json.Marshal(saved)
		if err != nil {
			return err
		}
		annotations[resumeAnnotation] = string(data)
		obj.SetAnnotations(annotations)
	}
	switch obj.GetKind() {
	case "Job", "CronJob":
		return unstructured.SetNestedField(obj.Object, true, "spec", "suspend")
	case "DaemonSet":
		// Contradictory requirements cannot match any node, regardless of node labels.
		requirements := []interface{}{
			map[string]interface{}{"key": addon.Group + "/disabled", "operator": "Exists"},
			map[string]interface{}{"key": addon.Group + "/disabled", "operator": "DoesNotExist"},
		}
		return unstructured.SetNestedSlice(obj.Object, []interface{}{map[string]interface{}{"matchExpressions": requirements}}, "spec", "template", "spec", "affinity", "nodeAffinity", "requiredDuringSchedulingIgnoredDuringExecution", "nodeSelectorTerms")
	default:
		return unstructured.SetNestedField(obj.Object, int64(0), "spec", "replicas")
	}
}

func (r *InstallationReconciler) suspendHPAs(ctx context.Context, group *appgroup.AppGroup) error {
	list := &unstructured.UnstructuredList{}
	list.SetAPIVersion("autoscaling/v2")
	list.SetKind("HorizontalPodAutoscalerList")
	if err := r.List(ctx, list, client.InNamespace(group.Namespace)); err != nil {
		return err
	}
	saved := map[string]json.RawMessage{}
	if raw := group.Annotations[hpaAnnotation]; raw != "" {
		if err := utiljson.Unmarshal([]byte(raw), &saved); err != nil {
			return err
		}
	}
	for idx := range list.Items {
		hpa := &list.Items[idx]
		if hpa.GetDeletionTimestamp() != nil {
			continue
		}
		target, _, _ := unstructured.NestedString(hpa.Object, "spec", "scaleTargetRef", "name")
		targetKind, _, _ := unstructured.NestedString(hpa.Object, "spec", "scaleTargetRef", "kind")
		targetVersion, _, _ := unstructured.NestedString(hpa.Object, "spec", "scaleTargetRef", "apiVersion")
		if targetVersion == "" {
			targetVersion = "apps/v1"
		}
		targetGroupKind := schema.FromAPIVersionAndKind(targetVersion, targetKind).GroupKind()
		belongs := hpa.GetLabels()["w7.cc/group-name"] == group.Name
		for _, deploy := range group.Status.DeployItems {
			for _, ref := range deploy.ResourceList {
				if ref.Name != target || (ref.Namespace != "" && ref.Namespace != group.Namespace) {
					continue
				}
				if ref.Kind != "Deployment" && ref.Kind != "StatefulSet" && ref.Kind != "ReplicaSet" {
					continue
				}
				apiVersion := ref.ApiVersion
				if apiVersion == "" {
					apiVersion = "apps/v1"
				}
				if schema.FromAPIVersionAndKind(apiVersion, ref.Kind).GroupKind() == targetGroupKind {
					belongs = true
				}
			}
		}
		if !belongs {
			continue
		}
		if _, exists := saved[hpa.GetName()]; !exists {
			data, err := json.Marshal(hpa.Object)
			if err != nil {
				return err
			}
			saved[hpa.GetName()] = data
		}
		// Persist before delete so a crash never loses the HPA configuration.
		data, err := json.Marshal(saved)
		if err != nil {
			return err
		}
		base := group.DeepCopy()
		group.Annotations[hpaAnnotation] = string(data)
		if err := r.Patch(ctx, group, client.MergeFrom(base)); err != nil {
			return err
		}
		uid := hpa.GetUID()
		if err := r.Delete(ctx, hpa, &client.DeleteOptions{Preconditions: &metav1.Preconditions{UID: &uid}}); err != nil && !apierrors.IsNotFound(err) {
			return err
		}
	}
	return nil
}
func (r *InstallationReconciler) restoreHPAs(ctx context.Context, group *appgroup.AppGroup) error {
	saved := map[string]json.RawMessage{}
	if raw := group.Annotations[hpaAnnotation]; raw != "" {
		if err := utiljson.Unmarshal([]byte(raw), &saved); err != nil {
			return err
		}
	}
	for name, raw := range saved {
		obj := &unstructured.Unstructured{}
		if err := utiljson.Unmarshal(raw, &obj.Object); err != nil {
			return err
		}
		obj.SetResourceVersion("")
		obj.SetUID("")
		obj.SetManagedFields(nil)
		unstructured.RemoveNestedField(obj.Object, "status")
		if err := r.Create(ctx, obj); err != nil {
			if !apierrors.IsAlreadyExists(err) {
				return err
			}
			// Never overwrite a newly created HPA during resume.
			current := &unstructured.Unstructured{}
			current.SetAPIVersion("autoscaling/v2")
			current.SetKind("HorizontalPodAutoscaler")
			if err := r.Get(ctx, client.ObjectKey{Namespace: group.Namespace, Name: name}, current); err != nil {
				return err
			}
			if !reflect.DeepEqual(current.Object["spec"], obj.Object["spec"]) || (current.GetLabels()["w7.cc/group-name"] != "" && current.GetLabels()["w7.cc/group-name"] != group.Name) {
				return fmt.Errorf("HPA %s ownership conflict", name)
			}
		}
	}
	base := group.DeepCopy()
	delete(group.Annotations, hpaAnnotation)
	return r.Patch(ctx, group, client.MergeFrom(base))
}
