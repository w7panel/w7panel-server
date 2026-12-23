package appgroup

import (
	"context"
	"fmt"
	"strconv"

	addon "github.com/w7panel/w7panel/k8s/pkg/apis/addon/v1alpha1"
	api "github.com/w7panel/w7panel/k8s/pkg/apis/appgroup/v1alpha1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const desiredSuspendAnnotation = "w7panel.com/desired-suspend"

func cronReady(cron *batchv1.CronJob) bool {
	return cron.DeletionTimestamp == nil && (cron.Spec.Suspend == nil || !*cron.Spec.Suspend)
}

// Terminal reports whether Kubernetes has finished the Job.
func Terminal(job *batchv1.Job) bool {
	for _, condition := range job.Status.Conditions {
		if condition.Status == corev1.ConditionTrue && (condition.Type == batchv1.JobComplete || condition.Type == batchv1.JobFailed) {
			return true
		}
	}
	return false
}

func (entry *groupedResource) prepareJob(object *batchv1.Job, old api.AppGroupItem, group *api.AppGroup) error {
	entry.template = object.Spec.Template
	entry.podsOnly = CountPodsOnly(group, &entry.template.Spec)
	entry.desired = ptr.Deref(object.Spec.Parallelism, 1)
	suspended := ptr.Deref(object.Spec.Suspend, false)
	if raw, ok := object.Annotations[desiredSuspendAnnotation]; ok {
		var err error
		entry.desiredSuspend, err = strconv.ParseBool(raw)
		if err != nil {
			return fmt.Errorf("invalid %s on Job %s: %w", desiredSuspendAnnotation, object.Name, err)
		}
	} else if old.UID != "" {
		entry.desiredSuspend = old.DesiredSuspend
	} else if entry.podsOnly || !QuotaEnabled(group) || object.Annotations[api.GroupNameKey] == "" {
		// 首次发现且没有排队记录时，保留手动打上的暂停标记。
		entry.desiredSuspend = suspended
	}
	switch {
	case Terminal(object):
		entry.desired = 0
		entry.phase = "Finished"
	case object.Annotations[addon.ResumeAnnotation] != "" || entry.desiredSuspend || entry.desired == 0:
		entry.phase = "Suspended"
	case !suspended || entry.podsOnly:
		entry.admitted = entry.desired
	}
	return nil
}

func (r *Reconciler) applyJobAdmission(ctx context.Context, object *batchv1.Job, entry *groupedResource) error {
	if Terminal(object) {
		return nil
	}
	wantSuspend := entry.admitted == 0 || entry.desiredSuspend
	if err := r.suspend(ctx, object, wantSuspend); err != nil {
		return err
	}
	return r.clearDesiredAnnotation(ctx, object, desiredSuspendAnnotation)
}

func (r *Reconciler) suspend(ctx context.Context, job *batchv1.Job, value bool) error {
	if job.Spec.Suspend != nil && *job.Spec.Suspend == value {
		return nil
	}
	base := job.DeepCopy()
	job.Spec.Suspend = &value
	return r.Patch(ctx, job, client.MergeFromWithOptions(base, client.MergeFromWithOptimisticLock{}))
}
