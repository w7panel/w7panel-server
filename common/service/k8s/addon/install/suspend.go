package install

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"time"

	groupcontroller "github.com/w7panel/w7panel/common/service/k8s/appgroup"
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
)

const resumeAnnotation = addon.ResumeAnnotation

// 已归组的资源跟随调度归属停启，其他安装资源仍可通过标签或清单识别。
func belongsToInstallation(obj metav1.Object, group *appgroup.AppGroup, referenced bool) bool {
	if target := obj.GetLabels()[groupcontroller.InstallJobAppGroupNamespaceLabel]; target != "" && target != group.Namespace {
		return false
	}
	if name := groupcontroller.SchedulingGroupName(group.Namespace, obj); name != "" {
		return name == group.Name
	}
	return referenced || obj.GetLabels()[appgroup.GroupNameKey] == group.Name
}

func (r *InstallationReconciler) suspensionTargets(ctx context.Context, group *appgroup.AppGroup, version, kind string, owners map[string]bool) ([]*unstructured.Unstructured, error) {
	list := &unstructured.UnstructuredList{}
	list.SetAPIVersion(version)
	list.SetKind(kind + "List")
	if err := r.List(ctx, list, client.InNamespace(group.Namespace)); err != nil {
		return nil, err
	}
	refs := map[string]bool{}
	for _, deploy := range group.Status.Install.Items {
		for _, ref := range deploy.Resources {
			if ref.Kind == kind && (ref.Namespace == "" || ref.Namespace == group.Namespace) {
				refs[ref.Name] = true
			}
		}
	}
	var targets []*unstructured.Unstructured
	for idx := range list.Items {
		obj := &list.Items[idx]
		referenced := refs[obj.GetName()]
		if kind == "Job" {
			for _, owner := range obj.GetOwnerReferences() {
				if owner.Kind == "CronJob" && owners["CronJob/"+owner.Name] {
					referenced = true
				}
			}
		}
		if belongsToInstallation(obj, group, referenced) {
			targets = append(targets, obj)
		}
	}
	return targets, nil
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
		if err := r.suspendHPAs(ctx, item, group); err != nil {
			return ctrl.Result{}, err
		}
	}
	running := false
	owners := map[string]bool{}
	for _, deploy := range group.Status.Install.Items {
		for _, ref := range deploy.Resources {
			if ref.Kind == "Pod" && (ref.Namespace == "" || ref.Namespace == group.Namespace) {
				owners["Pod/"+ref.Name] = true
			}
		}
	}
	for _, resource := range []struct{ apiVersion, kind string }{
		{"apps/v1", "Deployment"}, {"apps/v1", "StatefulSet"}, {"apps/v1", "ReplicaSet"}, {"apps/v1", "DaemonSet"}, {"batch/v1", "CronJob"}, {"batch/v1", "Job"},
	} {
		targets, err := r.suspensionTargets(ctx, group, resource.apiVersion, resource.kind, owners)
		if err != nil {
			return ctrl.Result{}, err
		}
		for _, obj := range targets {
			owners[resource.kind+"/"+obj.GetName()] = true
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
			if reflect.DeepEqual(base.Object, obj.Object) {
				continue
			}
			if err := r.Patch(ctx, obj, client.MergeFromWithOptions(base, client.MergeFromWithOptimisticLock{})); err != nil {
				return ctrl.Result{}, err
			}
		}
	}
	if err := r.setBarePodsEnabled(ctx, item, group, enabled); err != nil {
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
		if err := r.restoreHPAs(ctx, item, group); err != nil {
			return ctrl.Result{}, err
		}
		// Consume only a pure lifecycle change. Existing pending updates and
		// configuration changes made before or during suspension still apply.
		unchanged := item.Status.SuspendedSpecDigest == suspensionSpecDigest(item)
		if strings.TrimSpace(item.Spec.Artifact.Version) != "" && !isLatestVersion(item.Spec.Artifact.Version) && compareVersions(item.Spec.Artifact.Version, group.Status.Install.Version) != 0 {
			unchanged = false
		}
		if digest := item.Status.AppliedConfigDigest; digest != "" {
			unchanged = unchanged && digest == installConfigurationDigest(item)
		}
		if unchanged && item.Status.Reason != "ConfigurationChanged" && item.Status.Reason != "VersionUpdatePending" {
			item.Status.ObservedGeneration = item.Generation
			item.Status.Reason = "Resumed"
		}
		item.Status.SuspendedSpecDigest = ""
		item.Status.OperationID = ""
		item.Status.StartedAt = nil
		item.Status.SuspendedHPAs, item.Status.SuspendedPods = "", ""
		item.Status.Phase, item.Status.Message = "Pending", "已恢复停用前的运行配置"
		if err := r.writeRecordStatus(ctx, item, nil); err != nil {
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

func (r *InstallationReconciler) suspendHPAs(ctx context.Context, item *api.BootstrapInstallation, group *appgroup.AppGroup) error {
	list := &unstructured.UnstructuredList{}
	list.SetAPIVersion("autoscaling/v2")
	list.SetKind("HorizontalPodAutoscalerList")
	if err := r.List(ctx, list, client.InNamespace(group.Namespace)); err != nil {
		return err
	}
	saved := map[string]json.RawMessage{}
	if raw := item.Status.SuspendedHPAs; raw != "" {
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
		belongs := false
		for _, deploy := range group.Status.Install.Items {
			for _, ref := range deploy.Resources {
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
		if !belongsToInstallation(hpa, group, belongs) {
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
		item.Status.SuspendedHPAs = string(data)
		if err := r.writeRecordStatus(ctx, item, nil); err != nil {
			return err
		}
		uid := hpa.GetUID()
		if err := r.Delete(ctx, hpa, &client.DeleteOptions{Preconditions: &metav1.Preconditions{UID: &uid}}); err != nil && !apierrors.IsNotFound(err) {
			return err
		}
	}
	return nil
}
func (r *InstallationReconciler) restoreHPAs(ctx context.Context, item *api.BootstrapInstallation, group *appgroup.AppGroup) error {
	saved := map[string]json.RawMessage{}
	if raw := item.Status.SuspendedHPAs; raw != "" {
		if err := utiljson.Unmarshal([]byte(raw), &saved); err != nil {
			return err
		}
	}
	for name, raw := range saved {
		obj := &unstructured.Unstructured{}
		if err := utiljson.Unmarshal(raw, &obj.Object); err != nil {
			return err
		}
		if obj.GetNamespace() != group.Namespace || obj.GetName() != name || obj.GetKind() != "HorizontalPodAutoscaler" || obj.GetAPIVersion() != "autoscaling/v2" {
			return fmt.Errorf("停用快照与恢复目标不符: %s", name)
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
			if !reflect.DeepEqual(current.Object["spec"], obj.Object["spec"]) || (current.GetLabels()["w7panel.com/group-name"] != "" && current.GetLabels()["w7panel.com/group-name"] != group.Name) {
				return fmt.Errorf("HPA %s ownership conflict", name)
			}
		}
	}
	return nil
}
