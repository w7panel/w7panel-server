package webhook

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"strconv"

	"github.com/w7panel/w7panel/common/service/k8s/appgroup"
	addon "github.com/w7panel/w7panel/k8s/pkg/apis/addon/v1alpha1"
	api "github.com/w7panel/w7panel/k8s/pkg/apis/appgroup/v1alpha1"
	admissionv1 "k8s.io/api/admission/v1"
	appsv1 "k8s.io/api/apps/v1"
	autoscalingv1 "k8s.io/api/autoscaling/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"
)

const desiredReplicasAnnotation = "w7panel.com/desired-replicas"

func (m *ResourceMutator) groupedAssociation(ctx context.Context, req admission.Request) (*api.AppGroup, *admission.Response) {
	if req.Operation != admissionv1.Create && req.Operation != admissionv1.Update {
		return nil, nil
	}
	current := &appgroup.ApplicationMetadata{}
	if err := json.Unmarshal(req.Object.Raw, current); err != nil {
		response := admission.Errored(http.StatusBadRequest, err)
		return nil, &response
	}
	groupName := func(obj *appgroup.ApplicationMetadata) string {
		switch req.Kind.Kind {
		case "Deployment", "StatefulSet", "DaemonSet":
			return appgroup.SchedulingGroupName(req.Namespace, obj)
		default:
			return obj.GetAnnotations()[api.GroupNameKey]
		}
	}
	explicit := current.Annotations[api.GroupNameKey] != ""
	name := groupName(current)
	oldName := ""
	if req.Operation == admissionv1.Update {
		old := &appgroup.ApplicationMetadata{}
		if err := json.Unmarshal(req.OldObject.Raw, old); err != nil {
			response := admission.Errored(http.StatusBadRequest, err)
			return nil, &response
		}
		removed := old.Annotations[api.GroupNameKey] != "" && !explicit
		oldName = groupName(old)
		// 即使 Pod 模板还保留系统写入的同名注解，也要检查删改工作负载标签的操作。
		// 否则删掉标签后，清理分组时会把模板注解当作用户绑定，连同工作负载一起删除。
		changedLabel := old.Annotations[api.GroupNameKey] == "" && old.Labels[api.GroupNameKey] != "" &&
			old.Labels[api.GroupNameKey] != current.Labels[api.GroupNameKey]
		if removed || oldName != "" && (oldName != name || changedLabel) && m.hasBinding(ctx, req.Namespace, oldName, old) {
			response := admission.Denied("AppGroup cannot be changed on an existing resource")
			return nil, &response
		}
	}
	if name == "" {
		return nil, nil
	}
	// 已绑定的附属资源不参与副本调度，更新时只检查归属不可变。
	if oldName != "" {
		switch req.Kind.Kind {
		case "Deployment", "StatefulSet", "DaemonSet":
		default:
			return nil, nil
		}
	}
	group, err := m.schedulingGroup(ctx, req.Namespace, name, current)
	if err != nil {
		// 组删除或暂时不可读时仍允许清理、缩容，不能跳过扩容和模板变更的准入。
		if oldName != "" && (current.DeletionTimestamp != nil || maintenanceUpdate(req)) {
			return nil, nil
		}
		response := admission.Denied("AppGroup unavailable or deleting")
		return nil, &response
	}
	return group, nil
}

func maintenanceUpdate(req admission.Request) bool {
	type workload struct {
		Metadata metav1.ObjectMeta `json:"metadata"`
		Spec     struct {
			Replicas *int32          `json:"replicas"`
			Template json.RawMessage `json:"template"`
		} `json:"spec"`
	}
	var old, current workload
	return json.Unmarshal(req.OldObject.Raw, &old) == nil && json.Unmarshal(req.Object.Raw, &current) == nil &&
		ptr.Deref(current.Spec.Replicas, 1) <= ptr.Deref(old.Spec.Replicas, 1) &&
		current.Metadata.Annotations[desiredReplicasAnnotation] == old.Metadata.Annotations[desiredReplicasAnnotation] &&
		bytes.Equal(current.Spec.Template, old.Spec.Template)
}

func (m *ResourceMutator) handleGroupedApp(ctx context.Context, req admission.Request, group *api.AppGroup) admission.Response {
	var object runtime.Object
	var meta *metav1.ObjectMeta
	var template *corev1.PodTemplateSpec
	var replicas **int32
	switch req.Kind.Kind {
	case "Deployment":
		deploy := &appsv1.Deployment{}
		object, meta, template, replicas = deploy, &deploy.ObjectMeta, &deploy.Spec.Template, &deploy.Spec.Replicas
	case "StatefulSet":
		stateful := &appsv1.StatefulSet{}
		object, meta, template, replicas = stateful, &stateful.ObjectMeta, &stateful.Spec.Template, &stateful.Spec.Replicas
	case "DaemonSet":
		daemon := &appsv1.DaemonSet{}
		object, meta, template = daemon, &daemon.ObjectMeta, &daemon.Spec.Template
	default:
		return admission.Allowed("no managed replicas")
	}
	if err := m.decoder.Decode(req, object); err != nil {
		return admission.Errored(http.StatusBadRequest, err)
	}

	var old struct {
		Metadata metav1.ObjectMeta `json:"metadata"`
		Spec     struct {
			Replicas *int32                 `json:"replicas"`
			Template corev1.PodTemplateSpec `json:"template"`
		} `json:"spec"`
	}
	updating := req.Operation == admissionv1.Update
	if updating {
		if err := json.Unmarshal(req.OldObject.Raw, &old); err != nil {
			return admission.Errored(http.StatusBadRequest, err)
		}
	}
	limited := appgroup.QuotaEnabled(group)
	previousBinding := &appgroup.ApplicationMetadata{}
	previousBinding.ObjectMeta = old.Metadata
	previousBinding.Spec.Template.ObjectMeta = old.Spec.Template.ObjectMeta
	binding := !updating || appgroup.SchedulingGroupName(req.Namespace, previousBinding) != group.GroupName()
	templateChanged := updating && !equality.Semantic.DeepEqual(old.Spec.Template, *template)
	// 先恢复手动设置，再按最终 Pod 模板校验和预留。单独缩放或改元数据不触发模板更新。
	override, overridden := group.Spec.SchedulingPolicy().ResourceOverrides[req.Namespace+"/"+req.Kind.Kind+"/"+meta.Name]
	overridden = overridden && (binding || templateChanged)
	if overridden {
		if err := appgroup.ApplyPodResourceOverride(template, override); err != nil {
			return admission.Denied(err.Error())
		}
		templateChanged = updating && !equality.Semantic.DeepEqual(old.Spec.Template, *template)
	}
	daemon, isDaemon := object.(*appsv1.DaemonSet)
	var activeNodes []string
	waitForAdmission := false
	if isDaemon {
		previous := &appsv1.DaemonSet{ObjectMeta: old.Metadata, Spec: appsv1.DaemonSetSpec{Template: old.Spec.Template}}
		resuming := updating && old.Metadata.Annotations[addon.ResumeAnnotation] != "" && meta.Annotations[addon.ResumeAnnotation] == ""
		waitForAdmission = !updating || appgroup.DaemonWaiting(previous) || resuming
		snapshotChanged := old.Metadata.Annotations[appgroup.DaemonAdmissionKey] != meta.Annotations[appgroup.DaemonAdmissionKey]
		if updating && (templateChanged || snapshotChanged || binding || resuming) {
			// 业务模板和节点名额分开比较。调度器单独写回名额时无需重新预留资源。
			before, nodes, err := appgroup.DaemonPlacement(previous)
			if err != nil {
				return admission.Denied(err.Error())
			}
			old.Spec.Template, activeNodes = before, nodes
			// 全量提交遗漏面板注解但保留了生效条件时，不能把空 term 当成新的业务条件。
			if snapshotChanged && limited && meta.Annotations[addon.ResumeAnnotation] == "" && meta.Annotations[appgroup.DaemonAdmissionKey] == "" {
				if !templateChanged {
					return admission.Denied("不能单独移除 DaemonSet 准入快照")
				}
				ensureAnnotations(meta)
				meta.Annotations[appgroup.DaemonAdmissionKey] = old.Metadata.Annotations[appgroup.DaemonAdmissionKey]
			}
			base, _, err := appgroup.DaemonPlacement(daemon)
			if err != nil {
				return admission.Denied(err.Error())
			}
			templateChanged = resuming || !equality.Semantic.DeepEqual(before, base)
			if !templateChanged && limited && meta.Annotations[addon.ResumeAnnotation] == "" {
				item := schedulingItem(group, req.Kind.Kind, meta.Name, meta.UID)
				if item == nil {
					return admission.Denied("DaemonSet 尚未获得应用组准入结果")
				}
				expected := previous.DeepCopy()
				if err := appgroup.SetDaemonAdmission(expected, item.AdmittedNodes); err != nil {
					return admission.Denied(err.Error())
				}
				if !equality.Semantic.DeepEqual(expected.Spec.Template, *template) ||
					expected.Annotations[appgroup.DaemonAdmissionKey] != meta.Annotations[appgroup.DaemonAdmissionKey] {
					return admission.Denied("DaemonSet 节点条件与应用组准入结果不一致")
				}
			}
		}
	}
	recordTarget := binding
	resuming, expanding := false, false
	starting := meta.Annotations[addon.ResumeAnnotation] == ""
	if replicas != nil {
		previous := ptr.Deref(old.Spec.Replicas, 1)
		desired := ptr.Deref(*replicas, 1)
		scaling := updating && previous != desired
		raw := meta.Annotations[desiredReplicasAnnotation]
		if raw != "" && (binding || raw != old.Metadata.Annotations[desiredReplicasAnnotation] || templateChanged && desired == 0) {
			value, err := strconv.ParseInt(raw, 10, 32)
			if err != nil || value < 0 {
				return admission.Denied("invalid desired replicas")
			}
			if !scaling {
				desired = int32(value)
			}
		}
		// An upgrade may first bind a running release. Only new replicas need admission.
		if !updating {
			previous = 0
		} else if !binding && scaling {
			item := schedulingItem(group, req.Kind.Kind, meta.Name, meta.UID)
			// 停用只把实际副本降到 0。快照可能仅记录了部分副本，恢复时由调度器重新放行。
			switch {
			case meta.Annotations[addon.ResumeAnnotation] != "" && desired == 0:
				recordTarget = false
			case limited && old.Metadata.Annotations[addon.ResumeAnnotation] != "" && (item != nil || raw != ""):
				resuming = true
			default:
				// 调度器写回已准入的数量时不改变用户目标。
				recordTarget = item == nil || desired != item.AdmittedReplicas
			}
		}
		expanding = desired > previous
		// 调度器暂时压到 0 的副本仍有启动目标，不能作为手动缩到 0 处理。
		if templateChanged && !scaling && !binding && desired == 0 && raw == "" {
			if item := schedulingItem(group, req.Kind.Kind, meta.Name, meta.UID); item != nil {
				desired = item.DesiredReplicas
			}
		}
		starting = starting && desired > 0
		if recordTarget {
			ensureAnnotations(meta)
			meta.Annotations[desiredReplicasAnnotation] = strconv.FormatInt(int64(desired), 10)
		}
		if (limited && recordTarget) || resuming {
			*replicas = &previous
		}
	}
	applyTemplate := binding || templateChanged
	if binding || expanding || (templateChanged && meta.Annotations[addon.ResumeAnnotation] == "") {
		if err := appgroup.ValidateTemplateForStart(group, *template, starting); err != nil {
			return admission.Denied(err.Error())
		}
	}
	if limited && updating && (templateChanged || binding) && meta.Annotations[addon.ResumeAnnotation] == "" {
		var count int32
		if replicas != nil {
			count = ptr.Deref(old.Spec.Replicas, 1)
		}
		if item := schedulingItem(group, req.Kind.Kind, meta.Name, meta.UID); item != nil {
			count = max(count, item.AdmittedReplicas)
		}
		before := old.Spec.Template
		if binding {
			before = corev1.PodTemplateSpec{}
		}
		if err := appgroup.ReserveTemplateChange(ctx, m.liveReader, m.client, group, meta.UID, before, *template, count, ptr.Deref(req.DryRun, false)); err != nil {
			return admission.Denied(err.Error())
		}
	}
	if applyTemplate {
		injectAppGroup(template, group)
		if limited {
			if isDaemon && starting {
				if err := appgroup.RestoreDaemonRollout(daemon); err != nil {
					return admission.Denied(err.Error())
				}
				// 创建、排队中编辑、停用后恢复均先等待。调度器确认 AppGroup
				// 准入结果后才能解除等待，业务更新也不能把运行中节点换成未生效的名单。
				if waitForAdmission {
					activeNodes = nil
				}
				if waitForAdmission || len(activeNodes) > 0 {
					if err := appgroup.SetDaemonAdmission(daemon, activeNodes); err != nil {
						return admission.Denied(err.Error())
					}
				}
			}
			limitRollout(object)
		}
	}
	if applyTemplate || old.Metadata.Annotations["w7.cc/image-to-sha256"] != meta.Annotations["w7.cc/image-to-sha256"] {
		ResetImage(meta.Namespace, meta.Name, req.Kind.Kind, meta.Annotations)
	}
	// 如果本次只改了受保护字段，恢复后与旧模板相同，仍需把补丁返回给 API Server。
	if !applyTemplate && !recordTarget && !resuming && !overridden {
		return admission.Allowed("no workload patch needed")
	}
	data, err := json.Marshal(object)
	if err != nil {
		return admission.Errored(http.StatusInternalServerError, err)
	}
	return admission.PatchResponseFromRaw(req.Object.Raw, data)
}

// 受限组没有额外的滚动更新名额。允许先退出旧 Pod，避免单副本等待新 Pod 就绪而卡住。
func limitRollout(object runtime.Object) {
	var surge, unavailable **intstr.IntOrString
	switch v := object.(type) {
	case *appsv1.Deployment:
		strategy := &v.Spec.Strategy
		if strategy.Type == appsv1.RecreateDeploymentStrategyType {
			return
		}
		if strategy.RollingUpdate == nil {
			strategy.RollingUpdate = &appsv1.RollingUpdateDeployment{}
		}
		surge, unavailable = &strategy.RollingUpdate.MaxSurge, &strategy.RollingUpdate.MaxUnavailable
	case *appsv1.DaemonSet:
		strategy := &v.Spec.UpdateStrategy
		if strategy.Type == appsv1.OnDeleteDaemonSetStrategyType || strategy.RollingUpdate == nil {
			return
		}
		surge, unavailable = &strategy.RollingUpdate.MaxSurge, &strategy.RollingUpdate.MaxUnavailable
	default:
		return
	}
	*surge = ptr.To(intstr.FromInt32(0))
	if *unavailable == nil || (*unavailable).String() == "0" || (*unavailable).String() == "0%" {
		*unavailable = ptr.To(intstr.FromInt32(1))
	}
}

func (m *ResourceMutator) handleGroupedScale(ctx context.Context, req admission.Request) admission.Response {
	scale := &autoscalingv1.Scale{}
	if err := m.decoder.Decode(req, scale); err != nil {
		return admission.Errored(http.StatusBadRequest, err)
	}
	var workload client.Object
	var template *corev1.PodTemplateSpec
	var replicas **int32
	switch req.Resource.Resource {
	case "deployments":
		deploy := &appsv1.Deployment{}
		workload, template, replicas = deploy, &deploy.Spec.Template, &deploy.Spec.Replicas
	case "statefulsets":
		stateful := &appsv1.StatefulSet{}
		workload, template, replicas = stateful, &stateful.Spec.Template, &stateful.Spec.Replicas
	default:
		return admission.Allowed("unmanaged scale")
	}
	if err := m.liveReader.Get(ctx, types.NamespacedName{Namespace: req.Namespace, Name: req.Name}, workload); err != nil {
		return admission.Errored(http.StatusInternalServerError, err)
	}
	name := appgroup.SchedulingGroupName(req.Namespace, workload)
	group, err := m.schedulingGroup(ctx, req.Namespace, name, workload)
	if err != nil {
		return admission.Denied("AppGroup unavailable or deleting")
	}
	if group == nil {
		return admission.Allowed("ungrouped scale")
	}
	if scale.Spec.Replicas < 0 {
		return admission.Denied("实例数量不能小于 0")
	}
	// AdmissionReview 可能来自同名旧对象。独立写父资源前先核对请求快照，
	// 再用乐观锁防止读取和写入之间的重建或并发修改。
	var old autoscalingv1.Scale
	if len(req.OldObject.Raw) != 0 {
		if err := json.Unmarshal(req.OldObject.Raw, &old); err != nil {
			return admission.Errored(http.StatusBadRequest, err)
		}
	}
	for _, snapshot := range []*autoscalingv1.Scale{&old, scale} {
		if snapshot.UID != "" && snapshot.UID != workload.GetUID() ||
			snapshot.ResourceVersion != "" && snapshot.ResourceVersion != workload.GetResourceVersion() {
			return admission.Denied("扩缩容对象已变化，请刷新后重试")
		}
	}
	if scale.Spec.Replicas > ptr.Deref(*replicas, 1) {
		if err := appgroup.ValidateTemplate(group, *template); err != nil {
			return admission.Denied(err.Error())
		}
	}
	target := strconv.FormatInt(int64(scale.Spec.Replicas), 10)
	if !ptr.Deref(req.DryRun, false) && workload.GetAnnotations()[desiredReplicasAnnotation] != target {
		base := workload.DeepCopyObject().(client.Object)
		ensureAnnotations(workload)
		annotations := workload.GetAnnotations()
		annotations[desiredReplicasAnnotation] = target
		workload.SetAnnotations(annotations)
		if err := m.client.Patch(ctx, workload, client.MergeFromWithOptions(base, client.MergeFromWithOptimisticLock{})); err != nil {
			if apierrors.IsConflict(err) {
				return admission.Errored(http.StatusConflict, err)
			}
			return admission.Errored(http.StatusInternalServerError, err)
		}
	}
	if appgroup.QuotaEnabled(group) {
		// Record the new target without applying a pending decision from an
		// earlier reconciliation. The controller updates the parent directly.
		scale.Spec.Replicas = ptr.Deref(*replicas, 1)
	}
	data, err := json.Marshal(scale)
	if err != nil {
		return admission.Errored(http.StatusInternalServerError, err)
	}
	return admission.PatchResponseFromRaw(req.Object.Raw, data)
}
