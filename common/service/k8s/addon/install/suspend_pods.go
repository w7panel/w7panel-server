package install

import (
	"context"
	"encoding/json"
	"fmt"

	appgroup "github.com/w7panel/w7panel/k8s/pkg/apis/appgroup/v1alpha1"
	api "github.com/w7panel/w7panel/k8s/pkg/apis/bootstrapinstallation/v1alpha1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	utiljson "k8s.io/apimachinery/pkg/util/json"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// Controller-owned Pods are stopped through their workload. Standalone Pods
// have no replica field: persist their manifests before deleting them, then
// recreate them when enabled. PVCs and other application resources are retained.
func (r *InstallationReconciler) setBarePodsEnabled(ctx context.Context, item *api.BootstrapInstallation, group *appgroup.AppGroup, enabled bool) error {
	saved := map[string]json.RawMessage{}
	if raw := item.Status.SuspendedPods; raw != "" {
		if err := json.Unmarshal([]byte(raw), &saved); err != nil {
			return err
		}
	}
	if enabled {
		for name, raw := range saved {
			obj := &unstructured.Unstructured{}
			if err := utiljson.Unmarshal(raw, &obj.Object); err != nil {
				return err
			}
			if obj.GetNamespace() != group.Namespace || obj.GetName() != name || obj.GetKind() != "Pod" || obj.GetAPIVersion() != "v1" {
				return fmt.Errorf("停用快照与恢复目标不符: %s", name)
			}
			obj.SetResourceVersion("")
			obj.SetUID("")
			obj.SetManagedFields(nil)
			obj.SetCreationTimestamp(metav1.Time{})
			obj.SetDeletionTimestamp(nil)
			obj.SetDeletionGracePeriodSeconds(nil)
			unstructured.RemoveNestedField(obj.Object, "status")
			unstructured.RemoveNestedField(obj.Object, "spec", "nodeName")
			unstructured.RemoveNestedField(obj.Object, "spec", "ephemeralContainers")
			if err := r.Create(ctx, obj); err != nil {
				if !apierrors.IsAlreadyExists(err) {
					return err
				}
				current := &unstructured.Unstructured{}
				current.SetAPIVersion("v1")
				current.SetKind("Pod")
				if err := r.Get(ctx, client.ObjectKey{Namespace: group.Namespace, Name: name}, current); err != nil {
					return err
				}
				if current.GetDeletionTimestamp() != nil {
					return fmt.Errorf("等待独立 Pod %s 删除完成后恢复", name)
				}
				if current.GetAnnotations()["addon.w7panel.com/resumed-for"] != string(group.UID) {
					return fmt.Errorf("独立 Pod %s 已被其他资源创建，拒绝覆盖", name)
				}
			}
		}
		return nil
	}
	list := &unstructured.UnstructuredList{}
	list.SetAPIVersion("v1")
	list.SetKind("PodList")
	if err := r.List(ctx, list, client.InNamespace(group.Namespace), client.MatchingLabels{"w7panel.com/group-name": group.Name}); err != nil {
		return err
	}
	byName := map[string]*unstructured.Unstructured{}
	for idx := range list.Items {
		byName[list.Items[idx].GetName()] = &list.Items[idx]
	}
	for _, deploy := range group.Status.DeployItems {
		for _, ref := range deploy.ResourceList {
			if ref.Kind != "Pod" || (ref.Namespace != "" && ref.Namespace != group.Namespace) {
				continue
			}
			if _, exists := byName[ref.Name]; exists {
				continue
			}
			pod := &unstructured.Unstructured{}
			pod.SetAPIVersion("v1")
			pod.SetKind("Pod")
			if err := r.Get(ctx, client.ObjectKey{Namespace: group.Namespace, Name: ref.Name}, pod); err != nil {
				if apierrors.IsNotFound(err) {
					continue
				}
				return err
			}
			byName[ref.Name] = pod
		}
	}
	for name, pod := range byName {
		if len(pod.GetOwnerReferences()) > 0 || pod.GetDeletionTimestamp() != nil {
			continue
		}
		if _, exists := saved[name]; !exists {
			snapshot := pod.DeepCopy()
			annotations := snapshot.GetAnnotations()
			if annotations == nil {
				annotations = map[string]string{}
			}
			annotations["addon.w7panel.com/resumed-for"] = string(group.UID)
			snapshot.SetAnnotations(annotations)
			data, err := json.Marshal(snapshot.Object)
			if err != nil {
				return err
			}
			saved[name] = data
		}
		data, err := json.Marshal(saved)
		if err != nil {
			return err
		}
		item.Status.SuspendedPods = string(data)
		if err := r.writeRecordStatus(ctx, item, nil); err != nil {
			return err
		}
		uid := pod.GetUID()
		if err := r.Delete(ctx, pod, &client.DeleteOptions{Preconditions: &metav1.Preconditions{UID: &uid}}); err != nil && !apierrors.IsNotFound(err) {
			return err
		}
	}
	return nil
}

func (r *InstallationReconciler) applicationPodsRunning(ctx context.Context, group *appgroup.AppGroup, owners map[string]bool) (bool, error) {
	// Deployment Pods point to ReplicaSets; follow that ownership edge as well.
	sets := &unstructured.UnstructuredList{}
	sets.SetAPIVersion("apps/v1")
	sets.SetKind("ReplicaSetList")
	if err := r.List(ctx, sets, client.InNamespace(group.Namespace)); err != nil {
		return false, err
	}
	for idx := range sets.Items {
		obj := &sets.Items[idx]
		for _, owner := range obj.GetOwnerReferences() {
			if owner.Kind == "Deployment" && owners["Deployment/"+owner.Name] {
				owners["ReplicaSet/"+obj.GetName()] = true
			}
		}
	}
	pods := &unstructured.UnstructuredList{}
	pods.SetAPIVersion("v1")
	pods.SetKind("PodList")
	if err := r.List(ctx, pods, client.InNamespace(group.Namespace)); err != nil {
		return false, err
	}
	for idx := range pods.Items {
		pod := &pods.Items[idx]
		phase, _, _ := unstructured.NestedString(pod.Object, "status", "phase")
		if phase == "Succeeded" || phase == "Failed" {
			continue
		}
		belongs := pod.GetLabels()["w7panel.com/group-name"] == group.Name || owners["Pod/"+pod.GetName()]
		for _, owner := range pod.GetOwnerReferences() {
			belongs = belongs || owners[owner.Kind+"/"+owner.Name]
		}
		if belongs {
			return true, nil
		}
	}
	return false, nil
}
