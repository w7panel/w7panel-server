package install

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"time"

	groupcontroller "github.com/w7panel/w7panel/common/service/k8s/appgroup"
	addon "github.com/w7panel/w7panel/k8s/pkg/apis/addon/v1alpha1"
	appgroup "github.com/w7panel/w7panel/k8s/pkg/apis/appgroup/v1alpha1"
	api "github.com/w7panel/w7panel/k8s/pkg/apis/bootstrapinstallation/v1alpha1"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	utiljson "k8s.io/apimachinery/pkg/util/json"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const resumeAnnotation = addon.ResumeAnnotation

var errSuspensionBinding = errors.New("等待确认停用快照归属")

func resumeSource(item *api.BootstrapInstallation, group *appgroup.AppGroup, obj metav1.Object) string {
	return fmt.Sprintf("%s/%s/%s", item.UID, group.UID, obj.GetUID())
}

// 已归组的资源跟随调度归属停启，其他运行资源通过标签或运行列表识别。
func belongsToInstallation(obj metav1.Object, group *appgroup.AppGroup, referenced bool) bool {
	if obj.GetLabels()[groupcontroller.InstallJobAppGroupNamespaceLabel] != "" {
		return false
	}
	if name := groupcontroller.SchedulingGroupName(group.Namespace, obj); name != "" {
		return name == group.GroupName()
	}
	if name := obj.GetLabels()[appgroup.GroupNameKey]; name != "" {
		return name == group.GroupName()
	}
	return referenced
}

func (r *InstallationReconciler) suspensionTargets(ctx context.Context, item *api.BootstrapInstallation, group *appgroup.AppGroup, version, kind string, owners map[string]bool) ([]*unstructured.Unstructured, error) {
	list := &unstructured.UnstructuredList{}
	list.SetAPIVersion(version)
	list.SetKind(kind + "List")
	if err := r.List(ctx, list, client.InNamespace(group.Namespace)); err != nil {
		return nil, err
	}
	refs := map[string]bool{}
	for _, ref := range group.Status.Runtime.Items {
		if ref.Kind == kind && (ref.Namespace == "" || ref.Namespace == group.Namespace) {
			refs[ref.Name] = true
		}
	}
	var targets []*unstructured.Unstructured
	for idx := range list.Items {
		obj := &list.Items[idx]
		if obj.GetDeletionTimestamp() != nil {
			continue
		}
		referenced := refs[obj.GetName()]
		if kind == "Job" {
			for _, owner := range obj.GetOwnerReferences() {
				if owner.Kind == "CronJob" && owners["CronJob/"+owner.Name] {
					referenced = true
				}
			}
		}
		belongs := belongsToInstallation(obj, group, referenced)
		// An unbound object is still visible in the namespace list. Keep the
		// digest until this exact object is rebound or actually deleted.
		if raw := obj.GetAnnotations()[resumeAnnotation]; kind != "Pod" && raw != "" {
			var snapshot struct {
				Source string `json:"source"`
			}
			if err := json.Unmarshal([]byte(raw), &snapshot); err != nil && belongs {
				return nil, fmt.Errorf("invalid resume snapshot for %s/%s", kind, obj.GetName())
			}
			ours := snapshot.Source == resumeSource(item, group, obj)
			if snapshot.Source != "" && ours != belongs {
				return nil, fmt.Errorf("%w，%s/%s", errSuspensionBinding, kind, obj.GetName())
			}
		}
		if belongs {
			targets = append(targets, obj)
		}
	}
	return targets, nil
}

func (r *InstallationReconciler) reconcileEnabled(ctx context.Context, item *api.BootstrapInstallation, enabled bool) (ctrl.Result, error) {
	group, err := findArtifactGroup(ctx, r.liveReader(), item)
	if err != nil {
		return ctrl.Result{}, err
	}
	if group == nil {
		return ctrl.Result{}, r.updateStatus(ctx, item, "Disabled", "应用未安装，保持停用", nil, false)
	}
	return r.reconcileGroupEnabled(ctx, item, group, enabled)
}

func (r *InstallationReconciler) reconcileGroupEnabled(ctx context.Context, item *api.BootstrapInstallation, group *appgroup.AppGroup, enabled bool) (ctrl.Result, error) {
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
	for _, ref := range group.Status.Runtime.Items {
		if ref.Kind == "Pod" && (ref.Namespace == "" || ref.Namespace == group.Namespace) {
			owners["Pod/"+ref.Name] = true
		}
	}
	for _, resource := range []struct{ apiVersion, kind string }{
		{"apps/v1", "Deployment"}, {"apps/v1", "StatefulSet"}, {"apps/v1", "ReplicaSet"}, {"apps/v1", "DaemonSet"}, {"batch/v1", "CronJob"}, {"batch/v1", "Job"},
	} {
		targets, err := r.suspensionTargets(ctx, item, group, resource.apiVersion, resource.kind, owners)
		if errors.Is(err, errSuspensionBinding) {
			return r.requeueWithStatus(ctx, item, api.BootstrapPhaseBlocked, err.Error(), 5*time.Second)
		}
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
			if err := setWorkloadEnabled(obj, enabled, resumeSource(item, group, obj)); err != nil {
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
			unchanged = unchanged && appliedConfigurationMatches(digest, installConfigurationDigest(item))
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

// Keep the original numeric field keys readable by older controllers.
// The optional source binds the snapshot to the record, group and workload.
func setWorkloadEnabled(obj *unstructured.Unstructured, enabled bool, source ...string) error {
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
		if _, ok := saved["0"]; !ok {
			return fmt.Errorf("invalid resume snapshot for %s/%s", obj.GetKind(), obj.GetName())
		}
	}
	if enabled {
		if len(saved) == 0 {
			return nil
		}
		for idx, path := range fields {
			if path[1] == "replicas" {
				current, _, _ := unstructured.NestedInt64(obj.Object, path...)
				// A newer scale or an explicit manual stop takes precedence.
				if current > 0 || annotations["w7panel.com/replicas-before-stop"] != "" || annotations["w7panel.com/desired-replicas"] == "0" {
					continue
				}
			}
			if obj.GetKind() == "Job" && annotations["w7panel.com/desired-suspend"] == "true" {
				continue
			}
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
			// 停用期间可能解除配额或删除独立组。恢复时只使用业务亲和性，
			// 不能把停用前的准入节点名单一起恢复。
			if affinity, ok := value.(map[string]interface{}); ok && obj.GetKind() == "DaemonSet" && annotations[groupcontroller.DaemonAdmissionKey] != "" {
				template := corev1.PodTemplateSpec{Spec: corev1.PodSpec{Affinity: &corev1.Affinity{}}}
				if err := runtime.DefaultUnstructuredConverter.FromUnstructured(affinity, template.Spec.Affinity); err != nil {
					return err
				}
				ds := &appsv1.DaemonSet{ObjectMeta: metav1.ObjectMeta{Name: obj.GetName(), Annotations: annotations}, Spec: appsv1.DaemonSetSpec{Template: template}}
				base, _, err := groupcontroller.DaemonPlacement(ds)
				if err != nil {
					return err
				}
				delete(annotations, groupcontroller.DaemonAdmissionKey)
				original := base.Spec.Affinity
				if original == nil {
					value = nil
				} else if !reflect.DeepEqual(original, template.Spec.Affinity) {
					value, err = runtime.DefaultUnstructuredConverter.ToUnstructured(original)
					if err != nil {
						return err
					}
				}
			}
			saved[fmt.Sprint(idx)] = value
		}
	}
	addSource := len(source) > 0 && saved["source"] == nil
	if addSource {
		saved["source"] = source[0]
	}
	if annotations[resumeAnnotation] == "" || addSource {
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
		for _, ref := range group.Status.Runtime.Items {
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
			if !reflect.DeepEqual(current.Object["spec"], obj.Object["spec"]) || (current.GetLabels()["w7panel.com/group-name"] != "" && current.GetLabels()[appgroup.GroupNameKey] != group.GroupName()) {
				return fmt.Errorf("HPA %s ownership conflict", name)
			}
		}
	}
	return nil
}
