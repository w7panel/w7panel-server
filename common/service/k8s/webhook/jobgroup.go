package webhook

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"strconv"

	jobgroupsvc "github.com/w7panel/w7panel/common/service/k8s/jobgroup"
	api "github.com/w7panel/w7panel/k8s/pkg/apis/jobgroup/v1alpha1"
	admissionv1 "k8s.io/api/admission/v1"
	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"
)

func (m *ResourceMutator) jobGroup(ctx context.Context, namespace, name string) (*api.JobGroup, error) {
	group := &api.JobGroup{}
	err := m.client.Get(ctx, types.NamespacedName{Namespace: namespace, Name: name}, group)
	return group, err
}

func injectJobGroup(template *corev1.PodTemplateSpec, group *api.JobGroup) {
	if template.Annotations == nil {
		template.Annotations = map[string]string{}
	}
	template.Annotations[api.Annotation] = group.Name
	if template.Spec.NodeSelector == nil {
		template.Spec.NodeSelector = map[string]string{}
	}
	for key, value := range group.Spec.NodeLabels {
		template.Spec.NodeSelector[key] = value
	}
	for _, value := range group.Spec.Tolerations {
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

func injectJobGroupPlacement(pod *corev1.Pod, group *api.JobGroup) bool {
	if group.Spec.PlacementStrategy == "spread" {
		return false
	}
	if pod.Labels == nil {
		pod.Labels = map[string]string{}
	}
	pod.Labels[api.Annotation] = group.Name
	if pod.Spec.Affinity == nil {
		pod.Spec.Affinity = &corev1.Affinity{}
	}
	if pod.Spec.Affinity.PodAffinity == nil {
		pod.Spec.Affinity.PodAffinity = &corev1.PodAffinity{}
	}
	pod.Spec.Affinity.PodAffinity.RequiredDuringSchedulingIgnoredDuringExecution = append(
		pod.Spec.Affinity.PodAffinity.RequiredDuringSchedulingIgnoredDuringExecution,
		corev1.PodAffinityTerm{LabelSelector: &metav1.LabelSelector{MatchExpressions: []metav1.LabelSelectorRequirement{{Key: api.Annotation, Operator: metav1.LabelSelectorOpIn, Values: []string{group.Name}}}}, TopologyKey: "kubernetes.io/hostname"},
	)
	return true
}

func (m *ResourceMutator) handleJobGroupJob(ctx context.Context, req admission.Request) admission.Response {
	job := &batchv1.Job{}
	if err := m.decoder.Decode(req, job); err != nil {
		return admission.Errored(http.StatusBadRequest, err)
	}
	name := job.Annotations[api.Annotation]
	if req.Operation == admissionv1.Update {
		old := &batchv1.Job{}
		if err := json.Unmarshal(req.OldObject.Raw, old); err != nil {
			return admission.Errored(http.StatusBadRequest, err)
		}
		if old.Annotations[api.Annotation] != name {
			return admission.Denied("JobGroup cannot be changed on an existing Job")
		}
	}
	if name == "" {
		return admission.Allowed("ungrouped Job")
	}
	group, err := m.jobGroup(ctx, req.Namespace, name)
	if err != nil {
		if req.Operation == admissionv1.Update && job.DeletionTimestamp != nil {
			return admission.Allowed("deleting grouped Job")
		}
		return admission.Denied("JobGroup not found: " + err.Error())
	}
	if raw, ok := job.Annotations[desiredSuspendAnnotation]; ok {
		if _, err := strconv.ParseBool(raw); err != nil {
			return admission.Denied("invalid desired suspend value")
		}
	}
	if req.Operation == "CREATE" {
		injectJobGroup(&job.Spec.Template, group)
		if job.Annotations == nil {
			job.Annotations = map[string]string{}
		}
		job.Annotations[desiredSuspendAnnotation] = strconv.FormatBool(job.Spec.Suspend != nil && *job.Spec.Suspend)
		if jobgroupsvc.QueueingEnabled(group) {
			value := true
			job.Spec.Suspend = &value
		}
	}
	if req.Operation == admissionv1.Update && job.Spec.Suspend != nil {
		for _, item := range group.Status.Items {
			if item.Kind == "Job" && item.Name == job.Name && item.UID == string(job.UID) && *job.Spec.Suspend != item.DesiredSuspend && !(*job.Spec.Suspend && item.AdmittedReplicas == 0) {
				if job.Annotations == nil {
					job.Annotations = map[string]string{}
				}
				job.Annotations[desiredSuspendAnnotation] = strconv.FormatBool(*job.Spec.Suspend)
			}
		}
	}
	if jobgroupsvc.QueueingEnabled(group) && req.Operation == admissionv1.Update && job.Spec.Suspend != nil && !*job.Spec.Suspend {
		workload := &api.Workload{}
		admitted := false
		for _, item := range group.Status.Items {
			if item.Kind == "Job" && item.Name == job.Name && item.UID == string(job.UID) && item.AdmittedReplicas > 0 {
				admitted = true
			}
		}
		materialized := false
		if err := m.client.Get(ctx, types.NamespacedName{Namespace: req.Namespace, Name: group.Name}, workload); err == nil {
			for _, set := range workload.Spec.PodSets {
				if set.Name == "Job/"+job.Name {
					materialized = true
				}
			}
		}
		if !materialized && m.client.Get(ctx, types.NamespacedName{Namespace: req.Namespace, Name: job.Name}, workload) == nil {
			materialized = workload.Annotations["w7panel.com/job-uid"] == string(job.UID) && workload.Status.Phase == "Admitted" && (workload.Spec.Active == nil || *workload.Spec.Active)
		}
		if !admitted || !materialized {
			if job.Annotations == nil {
				job.Annotations = map[string]string{}
			}
			job.Annotations[desiredSuspendAnnotation] = "false"
			value := true
			job.Spec.Suspend = &value
		}
	}
	if jobgroupsvc.QueueingEnabled(group) {
		if err := jobgroupsvc.ValidateTemplate(group, job.Spec.Template); err != nil {
			return admission.Denied(err.Error())
		}
	}
	data, err := json.Marshal(job)
	if err != nil {
		return admission.Errored(http.StatusInternalServerError, err)
	}
	return admission.PatchResponseFromRaw(req.Object.Raw, data)
}

func (m *ResourceMutator) handleJobGroupCronJob(ctx context.Context, req admission.Request) admission.Response {
	cron := &batchv1.CronJob{}
	if err := m.decoder.Decode(req, cron); err != nil {
		return admission.Errored(http.StatusBadRequest, err)
	}
	name := cron.Annotations[api.Annotation]
	if req.Operation == admissionv1.Update {
		old := &batchv1.CronJob{}
		if err := json.Unmarshal(req.OldObject.Raw, old); err != nil {
			return admission.Errored(http.StatusBadRequest, err)
		}
		if old.Annotations[api.Annotation] != name {
			return admission.Denied("JobGroup cannot be changed on an existing CronJob")
		}
	}
	if name == "" {
		return admission.Allowed("ungrouped CronJob")
	}
	group, err := m.jobGroup(ctx, req.Namespace, name)
	if err != nil {
		if req.Operation == admissionv1.Update && cron.DeletionTimestamp != nil {
			return admission.Allowed("deleting grouped CronJob")
		}
		return admission.Denied("JobGroup not found: " + err.Error())
	}
	if cron.Spec.JobTemplate.Annotations == nil {
		cron.Spec.JobTemplate.Annotations = map[string]string{}
	}
	cron.Spec.JobTemplate.Annotations[api.Annotation] = name
	injectJobGroup(&cron.Spec.JobTemplate.Spec.Template, group)
	if jobgroupsvc.QueueingEnabled(group) {
		if err := jobgroupsvc.ValidateTemplate(group, cron.Spec.JobTemplate.Spec.Template); err != nil {
			return admission.Denied(err.Error())
		}
	}
	data, err := json.Marshal(cron)
	if err != nil {
		return admission.Errored(http.StatusInternalServerError, err)
	}
	return admission.PatchResponseFromRaw(req.Object.Raw, data)
}

func jobGroupMutationRules() []admissionregistrationv1.RuleWithOperations {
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
		Rule:       admissionregistrationv1.Rule{APIGroups: []string{"w7panel.com"}, APIVersions: []string{"v1alpha1"}, Resources: []string{"jobgroups"}},
	}}
}

func (m *ResourceMutator) handleJobGroup(ctx context.Context, req admission.Request) admission.Response {
	if req.Operation != admissionv1.Delete {
		group := &api.JobGroup{}
		if err := m.decoder.Decode(req, group); err != nil {
			return admission.Errored(http.StatusBadRequest, err)
		}
		if err := jobgroupsvc.ValidateGroup(group); err != nil {
			return admission.Denied(err.Error())
		}
		if req.Operation == admissionv1.Create && !slices.Contains(group.Finalizers, api.Finalizer) {
			group.Finalizers = append(group.Finalizers, api.Finalizer)
			data, err := json.Marshal(group)
			if err != nil {
				return admission.Errored(http.StatusInternalServerError, err)
			}
			return admission.PatchResponseFromRaw(req.Object.Raw, data)
		}
		return admission.Allowed("valid JobGroup")
	}
	return admission.Allowed("JobGroup cleanup is handled by its finalizer")
}
