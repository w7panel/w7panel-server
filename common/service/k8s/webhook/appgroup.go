package webhook

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"slices"

	"github.com/w7panel/w7panel/common/service/k8s/appgroup"
	api "github.com/w7panel/w7panel/k8s/pkg/apis/appgroup/v1alpha1"
	jsonpatch "gomodules.xyz/jsonpatch/v2"
	admissionv1 "k8s.io/api/admission/v1"
	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/validation"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"
)

func (m *ResourceMutator) appGroup(ctx context.Context, namespace, name string) (*api.AppGroup, error) {
	group := &api.AppGroup{}
	if err := m.liveReader.Get(ctx, api.ClusterKey(namespace, name), group); err != nil {
		return nil, err
	}
	if group.Labels[api.NamespaceLabel] != namespace {
		return nil, fmt.Errorf("AppGroup %s does not belong to namespace %s", name, namespace)
	}
	return group.LogicalCopy(), nil
}

// 独立分组删除时允许清理控制器恢复保留的 Helm 资源，显式绑定仍拒绝。
func (m *ResourceMutator) schedulingGroup(ctx context.Context, namespace, name string, obj metav1.Object) (*api.AppGroup, error) {
	if name == "" {
		return nil, nil
	}
	group, err := m.appGroup(ctx, namespace, name)
	deleting := err == nil && group.DeletionTimestamp != nil
	if deleting && !appgroup.StandaloneGroup(group) {
		return nil, fmt.Errorf("AppGroup %s is deleting", name)
	}
	if deleting || apierrors.IsNotFound(err) {
		if appgroup.SchedulingAnnotations(obj)[api.GroupNameKey] == "" {
			return nil, nil
		}
		inherited, lookupErr := m.inheritedHelmBinding(ctx, namespace, name, obj)
		if lookupErr != nil || inherited {
			return nil, lookupErr
		}
		if deleting {
			return nil, fmt.Errorf("AppGroup %s is deleting", name)
		}
	}
	return group, err
}

// 旧模板和新模板都可能携带注入的分组名。组删除时仅在实时属主
// 仍按同空间 Helm 发布名归组时，允许它继续创建子资源。显式绑定不能降级。
func (m *ResourceMutator) inheritedHelmBinding(ctx context.Context, namespace, name string, obj metav1.Object) (bool, error) {
	if pod, ok := obj.(*corev1.Pod); ok {
		parent, _, err := m.podParent(ctx, namespace, name, pod)
		if err != nil {
			return false, err
		}
		obj = parent
	} else if _, ok := obj.(*batchv1.Job); !ok {
		return false, nil
	}
	if job, ok := obj.(*batchv1.Job); ok && appgroup.SchedulingAnnotations(job)[api.GroupNameKey] != "" {
		cron, err := m.cronParent(ctx, namespace, job)
		if err != nil || cron == nil {
			return false, err
		}
		obj = cron
	}
	return appgroup.SchedulingAnnotations(obj)[api.GroupNameKey] == "" && appgroup.SchedulingGroupName(namespace, obj) == name, nil
}

// 修改归属时，只有未匹配任何应用组的普通 Helm 发布可以移除或更换发布名。
func (m *ResourceMutator) hasBinding(ctx context.Context, namespace, name string, obj metav1.Object) bool {
	if appgroup.SchedulingAnnotations(obj)[api.GroupNameKey] != "" {
		return true
	}
	group, err := m.schedulingGroup(ctx, namespace, name, obj)
	return err != nil || group != nil
}

func ensureAnnotations(obj metav1.Object) {
	if obj.GetAnnotations() == nil {
		obj.SetAnnotations(map[string]string{})
	}
}

func schedulingItem(group *api.AppGroup, kind, name string, uid types.UID) *api.AppGroupItem {
	if group.Status.Scheduling != nil {
		for i := range group.Status.Scheduling.Items {
			item := &group.Status.Scheduling.Items[i]
			if item.Kind == kind && item.Name == name && item.UID == string(uid) {
				return item
			}
		}
	}
	return nil
}

func injectAppGroup(template *corev1.PodTemplateSpec, group *api.AppGroup) {
	policy := group.Spec.SchedulingPolicy()
	if template.Annotations == nil {
		template.Annotations = map[string]string{}
	}
	template.Annotations[api.GroupNameKey] = group.Name
	if template.Spec.NodeSelector == nil {
		template.Spec.NodeSelector = map[string]string{}
	}
	for key, value := range policy.NodeLabels {
		template.Spec.NodeSelector[key] = value
	}
	for _, value := range policy.Tolerations {
		found := false
		for _, existing := range template.Spec.Tolerations {
			if reflect.DeepEqual(existing, value) {
				found = true
				break
			}
		}
		if !found {
			template.Spec.Tolerations = append(template.Spec.Tolerations, value)
		}
	}
}

func appGroupMutationRules() []admissionregistrationv1.RuleWithOperations {
	return []admissionregistrationv1.RuleWithOperations{{
		Operations: []admissionregistrationv1.OperationType{"CREATE", "UPDATE"},
		Rule:       admissionregistrationv1.Rule{APIGroups: []string{"batch"}, APIVersions: []string{"v1"}, Resources: []string{"jobs", "cronjobs"}},
	}, {
		Operations: []admissionregistrationv1.OperationType{"CREATE", "UPDATE"},
		Rule:       admissionregistrationv1.Rule{APIGroups: []string{"apps"}, APIVersions: []string{"v1"}, Resources: []string{"deployments", "statefulsets", "daemonsets"}},
	}, {
		Operations: []admissionregistrationv1.OperationType{"UPDATE"},
		Rule:       admissionregistrationv1.Rule{APIGroups: []string{"apps"}, APIVersions: []string{"v1"}, Resources: []string{"deployments/scale", "statefulsets/scale"}},
	}, {
		Operations: []admissionregistrationv1.OperationType{"CREATE", "UPDATE"},
		Rule:       admissionregistrationv1.Rule{APIGroups: []string{""}, APIVersions: []string{"v1"}, Resources: []string{"services", "configmaps", "secrets", "persistentvolumeclaims", "pods"}},
	}, {
		Operations: []admissionregistrationv1.OperationType{"CREATE", "UPDATE"},
		Rule:       admissionregistrationv1.Rule{APIGroups: []string{"networking.k8s.io"}, APIVersions: []string{"v1"}, Resources: []string{"ingresses"}},
	}, {
		Operations: []admissionregistrationv1.OperationType{"CREATE", "UPDATE", "DELETE"},
		Rule:       admissionregistrationv1.Rule{APIGroups: []string{"w7panel.com"}, APIVersions: []string{"v1alpha1"}, Resources: []string{"appgroups", "workloads"}},
	}}
}

func (m *ResourceMutator) handleAppGroup(ctx context.Context, req admission.Request) admission.Response {
	if req.Operation != admissionv1.Delete {
		group := &api.AppGroup{}
		if err := m.decoder.Decode(req, group); err != nil {
			return admission.Errored(http.StatusBadRequest, err)
		}
		resourceType := group.Labels[api.ResourceTypeLabel]
		if resourceType != "" && resourceType != "apps" && resourceType != "batch" {
			return admission.Denied("unsupported AppGroup resource type")
		}
		if req.Operation == admissionv1.Update {
			old := &api.AppGroup{}
			if err := json.Unmarshal(req.OldObject.Raw, old); err != nil {
				return admission.Errored(http.StatusBadRequest, err)
			}
			oldType := old.Labels[api.ResourceTypeLabel]
			if resourceType != oldType && !(oldType == "" && resourceType == "apps") {
				return admission.Denied("AppGroup resource type cannot be changed")
			}
		}
		logical := group.LogicalCopy()
		if err := appgroup.ValidateGroup(logical); err != nil {
			return admission.Denied(err.Error())
		}
		if req.Operation == admissionv1.Create && !slices.Contains(group.Finalizers, api.Finalizer) {
			group.Finalizers = append(group.Finalizers, api.Finalizer)
			return admission.Patched("add AppGroup cleanup finalizer", jsonpatch.JsonPatchOperation{
				Operation: "add", Path: "/metadata/finalizers", Value: group.Finalizers,
			})
		}
		return admission.Allowed("valid AppGroup")
	}
	old := &api.AppGroup{}
	if err := json.Unmarshal(req.OldObject.Raw, old); err != nil {
		return admission.Errored(http.StatusBadRequest, err)
	}
	if old.LogicalCopy().Name == "image-build" {
		occupied, err := appgroup.HasAssociatedResources(ctx, m.liveReader, old.LogicalCopy())
		if err != nil {
			return admission.Errored(http.StatusInternalServerError, err)
		}
		if occupied {
			return admission.Denied("请先清理关联资源，再关闭构建任务")
		}
	}
	return admission.Allowed("AppGroup cleanup is handled by its finalizer")
}

func validateGroupScope(req admission.Request) error {
	var obj, old metav1.PartialObjectMetadata
	if err := json.Unmarshal(req.Object.Raw, &obj); err != nil {
		return err
	}
	ns := obj.Labels[api.NamespaceLabel]
	if len(validation.IsDNS1123Label(ns)) != 0 {
		return fmt.Errorf("invalid %s", api.NamespaceLabel)
	}
	if req.Operation == admissionv1.Update {
		if err := json.Unmarshal(req.OldObject.Raw, &old); err != nil {
			return err
		}
		if old.Labels[api.NamespaceLabel] != ns {
			return fmt.Errorf("%s cannot be changed", api.NamespaceLabel)
		}
	}
	return nil
}
