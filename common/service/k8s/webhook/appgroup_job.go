package webhook

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"

	"github.com/w7panel/w7panel/common/service/k8s/appgroup"
	addon "github.com/w7panel/w7panel/k8s/pkg/apis/addon/v1alpha1"
	api "github.com/w7panel/w7panel/k8s/pkg/apis/appgroup/v1alpha1"
	admissionv1 "k8s.io/api/admission/v1"
	batchv1 "k8s.io/api/batch/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apiserver/pkg/storage/names"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"
)

const desiredSuspendAnnotation = "w7panel.com/desired-suspend"

func (m *ResourceMutator) batchGroupForRequest(ctx context.Context, req admission.Request, current, previous metav1.Object, finished, changed bool) (*api.AppGroup, admission.Response) {
	name := appgroup.SchedulingGroupName(req.Namespace, current)
	if req.Operation == admissionv1.Update {
		oldName := appgroup.SchedulingGroupName(req.Namespace, previous)
		removed := previous.GetAnnotations()[api.GroupNameKey] != "" && current.GetAnnotations()[api.GroupNameKey] == ""
		if removed || oldName != name && (m.hasBinding(ctx, req.Namespace, oldName, previous) || m.hasBinding(ctx, req.Namespace, name, current)) {
			return nil, admission.Denied("AppGroup cannot be changed on an existing batch resource")
		}
		if finished || !changed {
			return nil, admission.Allowed("no scheduling change")
		}
	}
	group, err := m.schedulingGroup(ctx, req.Namespace, name, current)
	if err != nil {
		return nil, admission.Denied(err.Error())
	}
	if group == nil {
		return nil, admission.Allowed("ungrouped batch resource")
	}
	return group, admission.Response{}
}

// 老 CronJob 可能早于同名 AppGroup 创建，子 Job 的模板尚未写入归属。
func (m *ResourceMutator) cronParent(ctx context.Context, namespace string, job *batchv1.Job) (*batchv1.CronJob, error) {
	owner := metav1.GetControllerOfNoCopy(job)
	if owner == nil || owner.Kind != "CronJob" || owner.UID == "" || (owner.APIVersion != "" && owner.APIVersion != "batch/v1") {
		return nil, nil
	}
	cron := &batchv1.CronJob{}
	if err := m.liveReader.Get(ctx, client.ObjectKey{Namespace: namespace, Name: owner.Name}, cron); err != nil {
		return nil, client.IgnoreNotFound(err)
	}
	if cron.UID != owner.UID || cron.DeletionTimestamp != nil {
		return nil, nil
	}
	return cron, nil
}

func (m *ResourceMutator) handleGroupedJob(ctx context.Context, req admission.Request) admission.Response {
	job := &batchv1.Job{}
	if err := m.decoder.Decode(req, job); err != nil {
		return admission.Errored(http.StatusBadRequest, err)
	}
	if req.Operation == admissionv1.Create && !appgroup.HasSchedulingAnnotations(appgroup.SchedulingAnnotations(job)) {
		cron, err := m.cronParent(ctx, req.Namespace, job)
		if err != nil {
			return admission.Errored(http.StatusInternalServerError, err)
		}
		if cron != nil {
			if name := appgroup.SchedulingGroupName(req.Namespace, cron); name != "" {
				ensureAnnotations(job)
				if appgroup.SchedulingAnnotations(cron)[api.GroupNameKey] != "" {
					job.Annotations[api.GroupNameKey] = name
				} else {
					job.Annotations["meta.helm.sh/release-name"] = appgroup.SchedulingAnnotations(cron)["meta.helm.sh/release-name"]
					job.Annotations["meta.helm.sh/release-namespace"] = req.Namespace
				}
			}
		}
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
	group, response := m.batchGroupForRequest(ctx, req, job, old, finished, changed)
	if group == nil {
		return response
	}
	ensureAnnotations(job)
	item := schedulingItem(group, "Job", job.Name, job.UID)
	podsOnly := appgroup.CountPodsOnly(group, &job.Spec.Template.Spec)
	queued := !podsOnly && appgroup.QueueingEnabled(group)
	parallelism := ptr.Deref(job.Spec.Parallelism, 1)
	releasing := false
	if req.Operation == admissionv1.Create {
		injectAppGroup(&job.Spec.Template, group)
		// A second admission pass sees the queue's suspension, not the original intent.
		if _, recorded := job.Annotations[desiredSuspendAnnotation]; !recorded || !suspended {
			job.Annotations[desiredSuspendAnnotation] = strconv.FormatBool(suspended)
		}
		if queued {
			job.Spec.Suspend = ptr.To(true)
		}
	} else if job.Annotations[addon.ResumeAnnotation] != "" {
		// 停用期间保持挂起，不覆盖用户原有的暂停意图。
		job.Spec.Suspend = ptr.To(true)
	} else if suspendChanged {
		// Only an actual transition can change pause intent. A queued Job
		// suspended by the controller must remain eligible for admission.
		if suspended {
			if !queued || item == nil || item.AdmittedReplicas > 0 {
				job.Annotations[desiredSuspendAnnotation] = "true"
			}
		} else {
			// 已在队列中的任务即使后来关闭排队，也保留已获批的名额。
			releasing = item != nil && !item.DesiredSuspend && item.AdmittedReplicas == parallelism &&
				m.jobMaterialized(ctx, req.Namespace, group.GroupName(), job)
			if queued && !releasing {
				job.Spec.Suspend = ptr.To(true)
			}
			if !releasing || job.Annotations[desiredSuspendAnnotation] == "true" {
				job.Annotations[desiredSuspendAnnotation] = "false"
			}
		}
	} else if queued && !suspended && ptr.Deref(old.Spec.Parallelism, 1) == 0 && parallelism > 0 {
		// 从零并行数启动与恢复暂停的任务一样，须先获得整批名额。
		job.Spec.Suspend = ptr.To(true)
		job.Annotations[desiredSuspendAnnotation] = "false"
	}
	// 排队注入的 suspend 不代表用户暂停，按原始意图检查启动所需资源。
	paused := suspended
	if item != nil && !suspendChanged {
		paused = item.DesiredSuspend
	}
	if raw, ok := job.Annotations[desiredSuspendAnnotation]; ok {
		var err error
		paused, err = strconv.ParseBool(raw)
		if err != nil {
			return admission.Denied("invalid desired suspend value")
		}
		validate = validate || (!paused && raw != old.Annotations[desiredSuspendAnnotation])
	}
	if validate || templateChanged {
		starting := (!paused || !ptr.Deref(job.Spec.Suspend, false)) && parallelism > 0 && job.Annotations[addon.ResumeAnnotation] == ""
		if err := appgroup.ValidateTemplateForStart(group, job.Spec.Template, starting); err != nil {
			return admission.Denied(err.Error())
		}
		if starting && !podsOnly && appgroup.QuotaEnabled(group) && !releasing {
			var previous int32
			if req.Operation == admissionv1.Update && !ptr.Deref(old.Spec.Suspend, false) {
				previous = ptr.Deref(old.Spec.Parallelism, 1)
			}
			// 运行中的 Job 不能通过挂起来等待增量，否则 Kubernetes 会删除已有 Pod。
			if parallelism > previous && (!queued || previous > 0) {
				if req.Operation == admissionv1.Create && job.Name == "" && job.GenerateName != "" {
					// 预留需要稳定的名字。使用与服务端相同的生成器，后续准入复用该名称。
					job.Name = names.SimpleNameGenerator.GenerateName(job.GenerateName)
				}
				if err := appgroup.ReserveJob(ctx, m.liveReader, m.client, group, job, previous, ptr.Deref(req.DryRun, false)); err != nil {
					return admission.Denied(err.Error())
				}
			}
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
	if err := m.liveReader.Get(ctx, client.ObjectKey{Name: group}, workload); err == nil && workload.Labels[api.NamespaceLabel] == namespace && workload.Annotations[api.GroupNameKey] == group {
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
			(ptr.Deref(old.Spec.JobTemplate.Spec.Suspend, false) && !ptr.Deref(cron.Spec.JobTemplate.Spec.Suspend, false)) ||
			(ptr.Deref(old.Spec.Suspend, false) && !ptr.Deref(cron.Spec.Suspend, false))
	}
	before, template := old.Spec.JobTemplate.Spec.Template, cron.Spec.JobTemplate.Spec.Template
	templateChanged := !equality.Semantic.DeepEqual(before, template)
	changed := validate || templateChanged || cron.Spec.JobTemplate.Annotations[api.GroupNameKey] != appgroup.SchedulingGroupName(req.Namespace, cron)
	group, response := m.batchGroupForRequest(ctx, req, cron, old, cron.DeletionTimestamp != nil, changed)
	if group == nil {
		return response
	}
	if cron.Spec.JobTemplate.Annotations == nil {
		cron.Spec.JobTemplate.Annotations = map[string]string{}
	}
	if appgroup.SchedulingAnnotations(cron)[api.GroupNameKey] != "" {
		cron.Spec.JobTemplate.Annotations[api.GroupNameKey] = group.GroupName()
	} else if !appgroup.HasSchedulingAnnotations(cron.Spec.JobTemplate.Annotations) {
		// 自动归组沿用发布身份，子 Job 不应被当作用户显式绑定的资源删除。
		cron.Spec.JobTemplate.Annotations["meta.helm.sh/release-name"] = group.Name
		cron.Spec.JobTemplate.Annotations["meta.helm.sh/release-namespace"] = req.Namespace
	}
	// Keep group placement out of the persistent template. Each child Job
	// receives the then-current selectors and tolerations at creation time.
	if validate || templateChanged {
		job := cron.Spec.JobTemplate.Spec
		starting := !ptr.Deref(cron.Spec.Suspend, false) && !ptr.Deref(job.Suspend, false) && ptr.Deref(job.Parallelism, 1) > 0
		if err := appgroup.ValidateTemplateForStart(group, template, starting); err != nil {
			return admission.Denied(err.Error())
		}
	}
	data, err := json.Marshal(cron)
	if err != nil {
		return admission.Errored(http.StatusInternalServerError, err)
	}
	return admission.PatchResponseFromRaw(req.Object.Raw, data)
}
