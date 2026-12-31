package appgroup

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	jsonpatch "github.com/evanphx/json-patch/v5"
	api "github.com/w7panel/w7panel/k8s/pkg/apis/appgroup/v1alpha1"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/validation"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// PodResourceAdjustment 表示单副本的目标值。调用方决定如何计算目标，省略的字段不变。
// 应用编辑器可附带同一版本的完整对象，让资源和其他修改一次提交到工作负载。
type PodResourceAdjustment struct {
	UID             types.UID                  `json:"uid"`
	ResourceVersion string                     `json:"resourceVersion"`
	GroupUID        types.UID                  `json:"groupUID"`
	Changes         api.PodResourceOverride    `json:"changes"`
	Workload        *unstructured.Unstructured `json:"workload,omitempty"`
}

// AdjustPodResources is shared by explicit edits and callers computing a target.
// Use the caller's Kubernetes credentials for both writes. Admission checks the
// final Pod template against the live group quota, including pending reservations.
func AdjustPodResources(ctx context.Context, c client.Client, key client.ObjectKey, kind string, change PodResourceAdjustment) (*unstructured.Unstructured, error) {
	if !supportsPodOverride(kind) {
		return nil, apierrors.NewBadRequest("不支持的工作负载类型")
	}
	fields := change.Changes
	if len(validation.IsDNS1123Label(key.Namespace)) != 0 || len(validation.IsDNS1123Subdomain(key.Name)) != 0 ||
		change.UID == "" || change.ResourceVersion == "" || change.GroupUID == "" ||
		len(fields.Requests)+len(fields.Limits)+len(fields.Annotations) == 0 {
		return nil, apierrors.NewBadRequest("缺少有效的应用、版本或 Pod 资源配置")
	}
	if err := ApplyPodResourceOverride(&corev1.PodTemplateSpec{}, fields); err != nil {
		return nil, apierrors.NewBadRequest(err.Error())
	}
	current := &unstructured.Unstructured{}
	current.SetAPIVersion("apps/v1")
	current.SetKind(kind)
	if err := c.Get(ctx, key, current); err != nil {
		return nil, err
	}
	if current.GetUID() != change.UID || current.GetResourceVersion() != change.ResourceVersion || current.GetDeletionTimestamp() != nil {
		return nil, apierrors.NewConflict(appsv1.Resource(strings.ToLower(kind)+"s"), key.Name, fmt.Errorf("工作负载已变化，请刷新后重试"))
	}
	owner := SchedulingGroupName(key.Namespace, current)
	if owner == "" {
		return nil, apierrors.NewBadRequest("工作负载未关联应用组")
	}
	group := &api.AppGroup{}
	if err := c.Get(ctx, client.ObjectKey{Name: owner}, group); err != nil {
		return nil, err
	}
	if group.UID != change.GroupUID || group.CheckNamespace(key.Namespace) != nil || group.DeletionTimestamp != nil {
		return nil, apierrors.NewBadRequest("应用组已变化，请刷新后重试")
	}
	if group.Status.Install.Phase == api.StatusDeploying {
		return nil, apierrors.NewBadRequest("请等待应用安装或升级完成后再修改资源")
	}

	patch, err := change.workloadPatch()
	if err != nil {
		return nil, err
	}
	next := change.Workload
	if next != nil {
		if next.GroupVersionKind() != current.GroupVersionKind() || client.ObjectKeyFromObject(next) != key ||
			next.GetUID() != change.UID || next.GetResourceVersion() != change.ResourceVersion || SchedulingGroupName(key.Namespace, next) != owner {
			return nil, apierrors.NewBadRequest("工作负载的身份、版本或归属不匹配")
		}
		data, err := next.MarshalJSON()
		if err != nil {
			return nil, err
		}
		merged, err := jsonpatch.MergePatch(data, patch)
		if err != nil {
			return nil, err
		}
		next = &unstructured.Unstructured{}
		if err := next.UnmarshalJSON(merged); err != nil {
			return nil, err
		}
	}

	target := key.Namespace + "/" + kind + "/" + key.Name
	before := group.Spec.SchedulingPolicy().ResourceOverrides[target]
	if containsPodChanges(before, fields) {
		return savePodResourceChange(ctx, c, current, next, patch)
	}
	// 先存手动意图，准入读取新值。用版本号防止并发覆盖其他应用或组配额。
	scheduling := map[string]any{"resourceOverrides": map[string]api.PodResourceOverride{target: fields}}
	if group.Spec.Scheduling == nil {
		scheduling["placementStrategy"] = "spread"
		scheduling["queueingStrategy"] = "BestEffortFIFO"
	}
	data, err := json.Marshal(map[string]any{
		"metadata": map[string]any{"uid": group.UID, "resourceVersion": group.ResourceVersion},
		"spec":     map[string]any{"scheduling": scheduling},
	})
	if err != nil {
		return nil, err
	}
	saved := &api.AppGroup{ObjectMeta: metav1.ObjectMeta{Name: group.Name}}
	if err := c.Patch(ctx, saved, client.RawPatch(types.MergePatchType, data), client.FieldValidation(metav1.FieldValidationStrict)); err != nil {
		return nil, err
	}
	if saved.UID != change.GroupUID || !containsPodChanges(saved.Spec.SchedulingPolicy().ResourceOverrides[target], fields) {
		return nil, apierrors.NewBadRequest("未确认应用组保存了资源配置，请检查 AppGroup CRD 是否已更新")
	}
	result, err := savePodResourceChange(ctx, c, current, next, patch)
	if err == nil {
		return result, nil
	}
	// 连接中断时写入可能已成功。只有明确拒绝才撤销，并校验 UID 与整条记录，保留并发修改。
	if status, ok := err.(apierrors.APIStatus); !ok || status.Status().Code < 400 || status.Status().Code >= 500 || status.Status().Code == 408 {
		return nil, fmt.Errorf("应用组已保存资源配置，工作负载保存结果未知，请刷新后核对: %v", err)
	}
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if restoreErr := restorePodOverride(cleanup, c, saved, group, target); restoreErr != nil {
		return nil, fmt.Errorf("工作负载保存失败，应用组配置未能恢复，请刷新后核对: %v (%v)", err, restoreErr)
	}
	return nil, err
}

func containsPodChanges(saved, changes api.PodResourceOverride) bool {
	includes := func(values, fields map[string]string) bool {
		for key, value := range fields {
			if actual, ok := values[key]; !ok || actual != value {
				return false
			}
		}
		return true
	}
	return includes(saved.Limits, changes.Limits) && includes(saved.Requests, changes.Requests) && includes(saved.Annotations, changes.Annotations)
}

func (change PodResourceAdjustment) workloadPatch() ([]byte, error) {
	// 空字符串是持久化的“清空”，Kubernetes 合并补丁用 null 删除字段。
	values := func(fields map[string]string) map[string]any {
		result := map[string]any{}
		for key, value := range fields {
			if value == "" {
				result[key] = nil
			} else {
				result[key] = value
			}
		}
		return result
	}
	template, resources := map[string]any{}, map[string]any{}
	if len(change.Changes.Requests) > 0 {
		resources["requests"] = values(change.Changes.Requests)
	}
	if len(change.Changes.Limits) > 0 {
		resources["limits"] = values(change.Changes.Limits)
	}
	if len(resources) > 0 {
		template["spec"] = map[string]any{"resources": resources}
	}
	if len(change.Changes.Annotations) > 0 {
		template["metadata"] = map[string]any{"annotations": values(change.Changes.Annotations)}
	}
	return json.Marshal(map[string]any{
		"metadata": map[string]any{"uid": change.UID, "resourceVersion": change.ResourceVersion},
		"spec":     map[string]any{"template": template},
	})
}

func savePodResourceChange(ctx context.Context, c client.Client, current, next *unstructured.Unstructured, patch []byte) (*unstructured.Unstructured, error) {
	if next != nil {
		return next, c.Update(ctx, next)
	}
	return current, c.Patch(ctx, current, client.RawPatch(types.MergePatchType, patch))
}

func restorePodOverride(ctx context.Context, c client.Client, group, base *api.AppGroup, target string) error {
	// 第一次设置失败时连同新建的空调度策略一起撤销。版本已变化则只撤销当前条目。
	if base.Spec.Scheduling == nil {
		data, err := json.Marshal(map[string]any{
			"metadata": map[string]any{"uid": group.UID, "resourceVersion": group.ResourceVersion},
			"spec":     map[string]any{"scheduling": nil},
		})
		if err != nil {
			return err
		}
		if err := c.Patch(ctx, group.DeepCopy(), client.RawPatch(types.MergePatchType, data)); !apierrors.IsConflict(err) {
			return err
		}
	}
	path := "/spec/scheduling/resourceOverrides/" + strings.ReplaceAll(target, "/", "~1")
	ops := []map[string]any{
		{"op": "test", "path": "/metadata/uid", "value": group.UID},
		{"op": "test", "path": path, "value": group.Spec.Scheduling.ResourceOverrides[target]},
	}
	if previous, ok := base.Spec.SchedulingPolicy().ResourceOverrides[target]; ok {
		ops = append(ops, map[string]any{"op": "replace", "path": path, "value": previous})
	} else {
		ops = append(ops, map[string]any{"op": "remove", "path": path})
	}
	data, err := json.Marshal(ops)
	if err != nil {
		return err
	}
	return c.Patch(ctx, group, client.RawPatch(types.JSONPatchType, data))
}

func supportsPodOverride(kind string) bool {
	return kind == "Deployment" || kind == "StatefulSet" || kind == "DaemonSet"
}

// 保存时和应用模板时共用同一套字段、数量校验，避免通过组配置写入其他资源或注解。
func validateResourceOverrides(group *api.AppGroup) error {
	for target, override := range group.Spec.SchedulingPolicy().ResourceOverrides {
		parts := strings.Split(target, "/")
		if len(parts) != 3 || parts[0] != group.Namespace || len(validation.IsDNS1123Subdomain(parts[2])) != 0 {
			return fmt.Errorf("资源配置目标 %q 必须为本组命名空间/类型/名称", target)
		}
		if !supportsPodOverride(parts[1]) {
			return fmt.Errorf("不支持的资源配置目标 %q", target)
		}
		if err := ApplyPodResourceOverride(&corev1.PodTemplateSpec{}, override); err != nil {
			return fmt.Errorf("%s: %w", target, err)
		}
	}
	return nil
}

// ApplyPodResourceOverride 仅修改用户明确设置或清空的 Pod 字段，不改变容器、卷和副本。
func ApplyPodResourceOverride(template *corev1.PodTemplateSpec, override api.PodResourceOverride) error {
	resources := template.Spec.Resources
	if resources == nil {
		resources = &corev1.ResourceRequirements{}
	}
	apply := func(dst *corev1.ResourceList, fields map[string]string) error {
		for key, value := range fields {
			name := corev1.ResourceName(key)
			if name != corev1.ResourceCPU && name != corev1.ResourceMemory {
				return fmt.Errorf("不支持设置 Pod 资源 %q", key)
			}
			if value == "" {
				delete(*dst, name)
				continue
			}
			q, err := resource.ParseQuantity(value)
			if err != nil || q.Sign() < 0 {
				return fmt.Errorf("无效的 Pod 资源 %s=%q", key, value)
			}
			if *dst == nil {
				*dst = corev1.ResourceList{}
			}
			(*dst)[name] = q
		}
		return nil
	}
	if err := apply(&resources.Requests, override.Requests); err != nil {
		return err
	}
	if err := apply(&resources.Limits, override.Limits); err != nil {
		return err
	}
	if len(resources.Requests)+len(resources.Limits)+len(resources.Claims) > 0 {
		template.Spec.Resources = resources
	} else {
		template.Spec.Resources = nil
	}
	for key, value := range override.Annotations {
		switch key {
		case "kubernetes.io/ingress-bandwidth", "kubernetes.io/egress-bandwidth", rootfsSizeAnnotation:
		default:
			return fmt.Errorf("不支持设置 Pod 资源注解 %q", key)
		}
		if value == "" {
			delete(template.Annotations, key)
			continue
		}
		q, err := resource.ParseQuantity(value)
		if err != nil || q.Sign() < 0 || (key == rootfsSizeAnnotation && q.IsZero()) {
			return fmt.Errorf("无效的 Pod 资源注解 %s=%q", key, value)
		}
		if template.Annotations == nil {
			template.Annotations = map[string]string{}
		}
		template.Annotations[key] = value
	}
	return nil
}
