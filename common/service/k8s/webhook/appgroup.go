package webhook

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strconv"

	"github.com/w7panel/w7panel/common/service/k8s/appgroup"
	api "github.com/w7panel/w7panel/k8s/pkg/apis/appgroup/v1alpha1"
	jsonpatch "gomodules.xyz/jsonpatch/v2"
	admissionv1 "k8s.io/api/admission/v1"
	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"
)

func (m *ResourceMutator) appGroup(ctx context.Context, namespace, name string) (*api.AppGroup, error) {
	return readAppGroup(ctx, m.client, namespace, name)
}

// 首次绑定时安装组可能刚创建或调整过配额，后续更新复用 informer 缓存。
func (m *ResourceMutator) bindingGroup(ctx context.Context, namespace, name string, initial bool) (*api.AppGroup, error) {
	if initial {
		return readAppGroup(ctx, m.liveReader, namespace, name)
	}
	return m.appGroup(ctx, namespace, name)
}

func readAppGroup(ctx context.Context, reader client.Reader, namespace, name string) (*api.AppGroup, error) {
	group := &api.AppGroup{}
	if err := reader.Get(ctx, api.ClusterKey(namespace, name), group); err != nil {
		return nil, err
	}
	if group.Labels[api.NamespaceLabel] != namespace {
		return nil, fmt.Errorf("AppGroup %s does not belong to namespace %s", name, namespace)
	}
	group = group.LogicalCopy()
	if group.Status.Scheduling == nil {
		group.Status.Scheduling = &api.SchedulingStatus{}
	}
	return group, nil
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

func injectAppGroupPlacement(pod *corev1.Pod, group *api.AppGroup) bool {
	if group.Spec.SchedulingPolicy().PlacementStrategy == "spread" {
		return false
	}
	if pod.Labels == nil {
		pod.Labels = map[string]string{}
	}
	pod.Labels[api.GroupNameKey] = group.Name
	if pod.Spec.Affinity == nil {
		pod.Spec.Affinity = &corev1.Affinity{}
	}
	if pod.Spec.Affinity.PodAffinity == nil {
		pod.Spec.Affinity.PodAffinity = &corev1.PodAffinity{}
	}
	pod.Spec.Affinity.PodAffinity.RequiredDuringSchedulingIgnoredDuringExecution = append(
		pod.Spec.Affinity.PodAffinity.RequiredDuringSchedulingIgnoredDuringExecution,
		corev1.PodAffinityTerm{LabelSelector: &metav1.LabelSelector{MatchExpressions: []metav1.LabelSelectorRequirement{{Key: api.GroupNameKey, Operator: metav1.LabelSelectorOpIn, Values: []string{group.Name}}}}, TopologyKey: "kubernetes.io/hostname"},
	)
	return true
}

func (m *ResourceMutator) batchGroupForRequest(ctx context.Context, req admission.Request, annotations, previous map[string]string, finished, changed bool) (*api.AppGroup, admission.Response) {
	name := annotations[api.GroupNameKey]
	if req.Operation == admissionv1.Update {
		if previous[api.GroupNameKey] != name {
			return nil, admission.Denied("AppGroup cannot be changed on an existing batch resource")
		}
		if finished || !changed {
			return nil, admission.Allowed("no scheduling change")
		}
	}
	if name == "" {
		return nil, admission.Allowed("ungrouped batch resource")
	}
	group, err := m.bindingGroup(ctx, req.Namespace, name, req.Operation == admissionv1.Create)
	if err != nil {
		return nil, admission.Denied("AppGroup not found: " + err.Error())
	}
	if req.Operation == admissionv1.Create && group.DeletionTimestamp != nil {
		return nil, admission.Denied("AppGroup is deleting")
	}
	return group, admission.Response{}
}

func (m *ResourceMutator) handleGroupedJob(ctx context.Context, req admission.Request) admission.Response {
	job := &batchv1.Job{}
	if err := m.decoder.Decode(req, job); err != nil {
		return admission.Errored(http.StatusBadRequest, err)
	}
	old := &batchv1.Job{}
	suspended := ptr.Deref(job.Spec.Suspend, false)
	suspendChanged := false
	validate := req.Operation == admissionv1.Create
	if req.Operation == admissionv1.Update {
		if err := json.Unmarshal(req.OldObject.Raw, old); err != nil {
			return admission.Errored(http.StatusBadRequest, err)
		}
		suspendChanged = suspended != ptr.Deref(old.Spec.Suspend, false)
		validate = (suspendChanged && !suspended) || ptr.Deref(job.Spec.Parallelism, 1) > ptr.Deref(old.Spec.Parallelism, 1)
	}
	finished := appgroup.Terminal(old) || job.DeletionTimestamp != nil
	templateChanged := !equality.Semantic.DeepEqual(old.Spec.Template, job.Spec.Template)
	changed := suspendChanged || validate || templateChanged || old.Annotations[desiredSuspendAnnotation] != job.Annotations[desiredSuspendAnnotation]
	group, response := m.batchGroupForRequest(ctx, req, job.Annotations, old.Annotations, finished, changed)
	if group == nil {
		return response
	}
	if raw, ok := job.Annotations[desiredSuspendAnnotation]; ok {
		if _, err := strconv.ParseBool(raw); err != nil {
			return admission.Denied("invalid desired suspend value")
		}
	}
	queued := appgroup.QueueingEnabled(group)
	if req.Operation == admissionv1.Create {
		injectAppGroup(&job.Spec.Template, group)
		// A second admission pass sees the queue's suspension, not the original intent.
		if _, recorded := job.Annotations[desiredSuspendAnnotation]; !recorded || !suspended {
			job.Annotations[desiredSuspendAnnotation] = strconv.FormatBool(suspended)
		}
		if queued {
			job.Spec.Suspend = ptr.To(true)
		}
	} else if suspendChanged {
		// Only an actual transition can change pause intent. A queued Job
		// suspended by the controller must remain eligible for admission.
		item := schedulingItem(group, "Job", job.Name, job.UID)
		if suspended {
			if !queued || item == nil || item.AdmittedReplicas > 0 {
				job.Annotations[desiredSuspendAnnotation] = "true"
			}
		} else if queued && (item == nil || item.DesiredSuspend || item.AdmittedReplicas != ptr.Deref(job.Spec.Parallelism, 1) ||
			!m.jobMaterialized(ctx, req.Namespace, group.Name, job)) {
			job.Annotations[desiredSuspendAnnotation] = "false"
			job.Spec.Suspend = ptr.To(true)
		} else if (item != nil && item.DesiredSuspend) || job.Annotations[desiredSuspendAnnotation] == "true" {
			job.Annotations[desiredSuspendAnnotation] = "false"
		}
	}
	if queued && (validate || (templateChanged && appgroup.TemplateNeedsValidation(group, old.Spec.Template, job.Spec.Template))) {
		if err := appgroup.ValidateTemplate(group, job.Spec.Template); err != nil {
			return admission.Denied(err.Error())
		}
	}
	data, err := json.Marshal(job)
	if err != nil {
		return admission.Errored(http.StatusInternalServerError, err)
	}
	return admission.PatchResponseFromRaw(req.Object.Raw, data)
}

func (m *ResourceMutator) jobMaterialized(ctx context.Context, namespace, group string, job *batchv1.Job) bool {
	workload := &api.Workload{}
	if err := m.client.Get(ctx, api.ClusterKey(namespace, group), workload); err == nil && workload.Labels[api.NamespaceLabel] == namespace && workload.Annotations[api.GroupNameKey] == group {
		for _, set := range workload.Spec.PodSets {
			if set.Name == "Job/"+job.Name && set.Replicas == ptr.Deref(job.Spec.Parallelism, 1) {
				return true
			}
		}
	}
	return false
}

func (m *ResourceMutator) handleGroupedCronJob(ctx context.Context, req admission.Request) admission.Response {
	cron := &batchv1.CronJob{}
	if err := m.decoder.Decode(req, cron); err != nil {
		return admission.Errored(http.StatusBadRequest, err)
	}
	old := &batchv1.CronJob{}
	validate := req.Operation == admissionv1.Create
	if req.Operation == admissionv1.Update {
		if err := json.Unmarshal(req.OldObject.Raw, old); err != nil {
			return admission.Errored(http.StatusBadRequest, err)
		}
		validate = ptr.Deref(cron.Spec.JobTemplate.Spec.Parallelism, 1) > ptr.Deref(old.Spec.JobTemplate.Spec.Parallelism, 1) ||
			(ptr.Deref(old.Spec.Suspend, false) && !ptr.Deref(cron.Spec.Suspend, false))
	}
	before, template := old.Spec.JobTemplate.Spec.Template, cron.Spec.JobTemplate.Spec.Template
	templateChanged := !equality.Semantic.DeepEqual(before, template)
	changed := validate || templateChanged || cron.Spec.JobTemplate.Annotations[api.GroupNameKey] != cron.Annotations[api.GroupNameKey]
	group, response := m.batchGroupForRequest(ctx, req, cron.Annotations, old.Annotations, cron.DeletionTimestamp != nil, changed)
	if group == nil {
		return response
	}
	if cron.Spec.JobTemplate.Annotations == nil {
		cron.Spec.JobTemplate.Annotations = map[string]string{}
	}
	cron.Spec.JobTemplate.Annotations[api.GroupNameKey] = group.Name
	// Keep group placement out of the persistent template. Each child Job
	// receives the then-current selectors and tolerations at creation time.
	if appgroup.QueueingEnabled(group) && (validate || (templateChanged && appgroup.TemplateNeedsValidation(group, before, template))) {
		if err := appgroup.ValidateTemplate(group, template); err != nil {
			return admission.Denied(err.Error())
		}
	}
	data, err := json.Marshal(cron)
	if err != nil {
		return admission.Errored(http.StatusInternalServerError, err)
	}
	return admission.PatchResponseFromRaw(req.Object.Raw, data)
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
	name := api.LogicalName(ns, obj.Name)
	expected := api.ClusterName(ns, name)
	if len(validation.IsDNS1123Label(ns)) != 0 || len(validation.IsDNS1123Subdomain(name)) != 0 || expected != obj.Name {
		return fmt.Errorf("invalid %s or cluster resource name", api.NamespaceLabel)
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
