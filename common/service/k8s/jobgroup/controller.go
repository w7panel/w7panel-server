package jobgroup

import (
	"context"
	"maps"
	"reflect"
	"slices"
	"sort"
	"time"

	api "github.com/w7panel/w7panel/k8s/pkg/apis/jobgroup/v1alpha1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
)

const jobUIDAnnotation = "w7panel.com/job-uid"

type Reconciler struct{ client.Client }

func Setup(mgr ctrl.Manager) error {
	if err := api.AddToScheme(mgr.GetScheme()); err != nil {
		return err
	}
	r := &Reconciler{mgr.GetClient()}
	toGroup := handler.EnqueueRequestsFromMapFunc(func(_ context.Context, object client.Object) []reconcile.Request {
		name := object.GetAnnotations()[api.Annotation]
		if name == "" {
			return nil
		}
		return []reconcile.Request{{NamespacedName: types.NamespacedName{Namespace: object.GetNamespace(), Name: name}}}
	})
	return ctrl.NewControllerManagedBy(mgr).
		For(&api.JobGroup{}).
		Watches(&api.Workload{}, toGroup).
		Watches(&batchv1.Job{}, toGroup).
		Watches(&batchv1.CronJob{}, toGroup).
		Watches(&corev1.Pod{}, toGroup).
		Complete(r)
}

func (r *Reconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	group := &api.JobGroup{}
	if err := r.Get(ctx, req.NamespacedName, group); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	jobs := &batchv1.JobList{}
	if err := r.List(ctx, jobs, client.InNamespace(req.Namespace)); err != nil {
		return ctrl.Result{}, err
	}
	crons := &batchv1.CronJobList{}
	if err := r.List(ctx, crons, client.InNamespace(req.Namespace)); err != nil {
		return ctrl.Result{}, err
	}
	diskUsed := resource.MustParse("0")
	for _, rule := range group.Spec.ResourceLimits {
		if !slices.Contains(rule.CoveredResources, corev1.ResourceEphemeralStorage) {
			continue
		}
		podList := &corev1.PodList{}
		if err := r.List(ctx, podList, client.InNamespace(req.Namespace)); err != nil {
			return ctrl.Result{}, err
		}
		groupPods := make([]corev1.Pod, 0)
		for _, pod := range podList.Items {
			if pod.Annotations[api.Annotation] == group.Name {
				groupPods = append(groupPods, pod)
			}
		}
		var err error
		diskUsed, err = podSystemDiskUsage(groupPods)
		if err != nil {
			return ctrl.Result{}, err
		}
		break
	}
	workloads := &api.WorkloadList{}
	if err := r.List(ctx, workloads, client.InNamespace(req.Namespace)); err != nil {
		return ctrl.Result{}, err
	}
	jobByName := map[string]*batchv1.Job{}
	cronByName := map[string]*batchv1.CronJob{}
	items := []api.JobGroupItem{}
	for i := range jobs.Items {
		job := &jobs.Items[i]
		if job.Annotations[api.Annotation] != group.Name {
			continue
		}
		jobByName[job.Name] = job
		items = append(items, api.JobGroupItem{APIVersion: "batch/v1", Kind: "Job", Name: job.Name, UID: string(job.UID)})
	}
	for i := range crons.Items {
		cron := &crons.Items[i]
		if cron.Annotations[api.Annotation] == group.Name {
			cronByName[cron.Name] = cron
			items = append(items, api.JobGroupItem{APIVersion: "batch/v1", Kind: "CronJob", Name: cron.Name, UID: string(cron.UID)})
		}
	}
	sort.Slice(items, func(i, j int) bool {
		if items[i].Kind != items[j].Kind {
			return items[i].Kind < items[j].Kind
		}
		return items[i].Name < items[j].Name
	})
	byJob := map[string]*api.Workload{}
	for i := range workloads.Items {
		item := &workloads.Items[i]
		if item.Annotations[api.Annotation] == group.Name {
			byJob[item.Name] = item
		}
	}
	for _, job := range jobByName {
		if existing := byJob[job.Name]; existing != nil {
			if existing.Annotations[jobUIDAnnotation] != string(job.UID) {
				if err := r.Delete(ctx, existing); err != nil && !apierrors.IsNotFound(err) {
					return ctrl.Result{}, err
				}
				return ctrl.Result{RequeueAfter: time.Second}, nil
			}
			expected := jobPodSets(job)
			if !samePodSets(existing.Spec.PodSets, expected) {
				base := existing.DeepCopy()
				existing.Spec.PodSets = expected
				if err := r.Patch(ctx, existing, client.MergeFrom(base)); err != nil {
					return ctrl.Result{}, err
				}
				return ctrl.Result{RequeueAfter: time.Second}, nil
			}
			continue
		}
		active := true
		annotations := map[string]string{api.Annotation: group.Name, jobUIDAnnotation: string(job.UID)}
		if target := job.Annotations["w7panel.com/target-image"]; target != "" {
			annotations["w7panel.com/target-image"] = target
		}
		workload := &api.Workload{
			ObjectMeta: metav1.ObjectMeta{Name: job.Name, Namespace: job.Namespace, Annotations: annotations},
			Spec:       api.WorkloadSpec{Active: &active, PodSets: jobPodSets(job)},
			Status:     api.WorkloadStatus{Phase: "Queued"},
		}
		if err := r.Create(ctx, workload); err != nil {
			if apierrors.IsAlreadyExists(err) {
				return ctrl.Result{RequeueAfter: time.Second}, nil
			}
			return ctrl.Result{}, err
		}
		if err := r.Status().Update(ctx, workload); err != nil {
			return ctrl.Result{}, err
		}
		byJob[job.Name] = workload
	}
	ordered := make([]*api.Workload, 0, len(byJob))
	for _, workload := range byJob {
		ordered = append(ordered, workload)
	}
	sort.Slice(ordered, func(i, j int) bool {
		if ordered[i].CreationTimestamp.Equal(&ordered[j].CreationTimestamp) {
			return ordered[i].Name < ordered[j].Name
		}
		return ordered[i].CreationTimestamp.Before(&ordered[j].CreationTimestamp)
	})
	used := corev1.ResourceList{}
	volumes := map[string]struct{}{}
	for _, workload := range ordered {
		job := jobByName[workload.Name]
		if job == nil || terminal(job) || !active(workload) {
			continue
		}
		if workload.Status.Phase == "Admitted" {
			amount, err := demand(jobPodSets(job), volumes)
			if err != nil {
				return ctrl.Result{}, err
			}
			addResources(used, amount)
		}
	}
	if diskUsed.Cmp(used[corev1.ResourceEphemeralStorage]) > 0 {
		used[corev1.ResourceEphemeralStorage] = diskUsed.DeepCopy()
	}
	blocked := false
	for _, workload := range ordered {
		job := jobByName[workload.Name]
		if job == nil {
			if workload.Status.Phase == "Queued" || workload.Status.Phase == "Admitted" || workload.Status.Phase == "Inactive" {
				if err := r.setPhase(ctx, workload, "Deleted", "JobNotFound"); err != nil {
					return ctrl.Result{}, err
				}
			}
			continue
		}
		if terminal(job) {
			phase := "Succeeded"
			if job.Status.Failed > 0 && job.Status.Succeeded == 0 {
				phase = "Failed"
			}
			if err := r.setPhase(ctx, workload, phase, ""); err != nil {
				return ctrl.Result{}, err
			}
			continue
		}
		if !active(workload) {
			if err := r.suspend(ctx, job, true); err != nil {
				return ctrl.Result{}, err
			}
			if err := r.deleteJobPods(ctx, job); err != nil {
				return ctrl.Result{}, err
			}
			if err := r.setPhase(ctx, workload, "Inactive", ""); err != nil {
				return ctrl.Result{}, err
			}
			continue
		}
		if workload.Status.Phase == "Admitted" {
			if err := r.suspend(ctx, job, false); err != nil {
				return ctrl.Result{}, err
			}
			continue
		}
		candidateVolumes := maps.Clone(volumes)
		amount, err := demand(jobPodSets(job), candidateVolumes)
		if err != nil {
			if err := r.setPhase(ctx, workload, "Queued", err.Error()); err != nil {
				return ctrl.Result{}, err
			}
			continue
		}
		fit := true
		if QueueingEnabled(group) {
			fit, err = fits(group.Spec.ResourceLimits, used, amount)
		}
		if err != nil {
			return ctrl.Result{}, err
		}
		if blocked || !fit {
			if err := r.suspend(ctx, job, true); err != nil {
				return ctrl.Result{}, err
			}
			if err := r.setPhase(ctx, workload, "Queued", "WaitingForQuota"); err != nil {
				return ctrl.Result{}, err
			}
			if group.Spec.QueueingStrategy == "StrictFIFO" {
				blocked = true
			}
			continue
		}
		if err := r.setPhase(ctx, workload, "Admitted", ""); err != nil {
			return ctrl.Result{}, err
		}
		volumes = candidateVolumes
		addResources(used, amount)
		if err := r.suspend(ctx, job, false); err != nil {
			return ctrl.Result{}, err
		}
	}
	usage := &api.ResourceUsage{Allocated: corev1.ResourceList{}, Remaining: corev1.ResourceList{}}
	for _, rule := range group.Spec.ResourceLimits {
		limit, err := quota(rule)
		if err != nil {
			return ctrl.Result{}, err
		}
		for _, name := range rule.CoveredResources {
			usage.Allocated[name] = used[name].DeepCopy()
			if name == corev1.ResourceEphemeralStorage {
				usage.Allocated[name] = diskUsed.DeepCopy()
			}
			remaining := limit[name].DeepCopy()
			remaining.Sub(usage.Allocated[name])
			if current, ok := usage.Remaining[name]; !ok || remaining.Cmp(current) < 0 {
				usage.Remaining[name] = remaining
			}
		}
	}
	ready := true
	for i := range items {
		item := &items[i]
		if item.Kind == "CronJob" {
			item.Ready = cronReady(cronByName[item.Name])
		} else {
			item.Ready = jobReady(jobByName[item.Name], byJob[item.Name])
		}
		ready = ready && item.Ready
	}
	if !reflect.DeepEqual(group.Status.Items, items) || group.Status.Ready != ready || !reflect.DeepEqual(group.Status.Resources, usage) {
		group.Status = api.JobGroupStatus{Items: items, Ready: ready, Resources: usage}
		if err := r.Status().Update(ctx, group); err != nil {
			return ctrl.Result{}, err
		}
	}
	return ctrl.Result{}, nil
}

func active(workload *api.Workload) bool { return workload.Spec.Active == nil || *workload.Spec.Active }
func cronReady(cron *batchv1.CronJob) bool {
	return cron.DeletionTimestamp == nil && (cron.Spec.Suspend == nil || !*cron.Spec.Suspend)
}
func jobReady(job *batchv1.Job, workload *api.Workload) bool {
	return job.DeletionTimestamp == nil && ((terminal(job) && job.Status.Succeeded > 0) ||
		(workload != nil && workload.Status.Phase == "Admitted" && active(workload) && (job.Spec.Suspend == nil || !*job.Spec.Suspend)))
}
func QueueingEnabled(group *api.JobGroup) bool {
	return group.Spec.QueueingStrategy != "Disabled" && len(group.Spec.ResourceLimits) > 0 && len(group.Spec.ResourceLimits[0].CoveredResources) > 0
}
func jobPodSets(job *batchv1.Job) []api.PodSet {
	parallelism := int32(1)
	if job.Spec.Parallelism != nil {
		parallelism = *job.Spec.Parallelism
	}
	return []api.PodSet{{Name: "main", Replicas: parallelism, Template: *job.Spec.Template.DeepCopy()}}
}
func samePodSets(current, expected []api.PodSet) bool {
	if len(current) != len(expected) {
		return false
	}
	for i := range current {
		if current[i].Name != expected[i].Name || current[i].Replicas != expected[i].Replicas || !reflect.DeepEqual(current[i].Template.Spec, expected[i].Template.Spec) {
			return false
		}
	}
	return true
}
func terminal(job *batchv1.Job) bool {
	for _, condition := range job.Status.Conditions {
		if condition.Status == corev1.ConditionTrue && (condition.Type == batchv1.JobComplete || condition.Type == batchv1.JobFailed) {
			return true
		}
	}
	return false
}
func (r *Reconciler) setPhase(ctx context.Context, workload *api.Workload, phase, reason string) error {
	if workload.Status.Phase == phase && workload.Status.Reason == reason {
		return nil
	}
	workload.Status.Phase, workload.Status.Reason = phase, reason
	if phase == "Admitted" {
		now := metav1.Now()
		workload.Status.AdmittedAt = &now
	}
	return r.Status().Update(ctx, workload)
}
func (r *Reconciler) suspend(ctx context.Context, job *batchv1.Job, value bool) error {
	if job.Spec.Suspend != nil && *job.Spec.Suspend == value {
		return nil
	}
	base := job.DeepCopy()
	job.Spec.Suspend = &value
	return r.Patch(ctx, job, client.MergeFrom(base))
}
func (r *Reconciler) deleteJobPods(ctx context.Context, job *batchv1.Job) error {
	podsList := &corev1.PodList{}
	if err := r.List(ctx, podsList, client.InNamespace(job.Namespace)); err != nil {
		return err
	}
	for i := range podsList.Items {
		pod := &podsList.Items[i]
		if pod.DeletionTimestamp != nil {
			continue
		}
		for _, owner := range pod.OwnerReferences {
			if owner.UID == job.UID {
				if err := r.Delete(ctx, pod); err != nil && !apierrors.IsNotFound(err) {
					return err
				}
				break
			}
		}
	}
	return nil
}
