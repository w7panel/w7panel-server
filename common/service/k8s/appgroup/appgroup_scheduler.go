package appgroup

import (
	"context"
	"reflect"

	api "github.com/w7panel/w7panel/k8s/pkg/apis/appgroup/v1alpha1"
	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	metricsclient "k8s.io/metrics/pkg/client/clientset/versioned"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
)

type Reconciler struct {
	client.Client
	podUsage func(context.Context, string) (map[string]corev1.ResourceList, error)
}

// SetupScheduler registers the AppGroup scheduling controller and its resource watches.
func SetupScheduler(mgr ctrl.Manager) error {
	if err := api.AddToScheme(mgr.GetScheme()); err != nil {
		return err
	}
	metrics, err := metricsclient.NewForConfig(mgr.GetConfig())
	if err != nil {
		return err
	}
	r := &Reconciler{Client: mgr.GetClient(), podUsage: func(ctx context.Context, namespace string) (map[string]corev1.ResourceList, error) {
		list, err := metrics.MetricsV1beta1().PodMetricses(namespace).List(ctx, metav1.ListOptions{})
		if err != nil {
			return nil, err
		}
		usage := make(map[string]corev1.ResourceList, len(list.Items))
		for _, pod := range list.Items {
			values := corev1.ResourceList{}
			for _, container := range pod.Containers {
				addResources(values, container.Usage)
			}
			usage[pod.Name] = values
		}
		return usage, nil
	}}
	toGroup := handler.EnqueueRequestsFromMapFunc(func(_ context.Context, object client.Object) []reconcile.Request {
		name := object.GetAnnotations()[api.GroupNameKey]
		if name == "" {
			return nil
		}
		namespace := object.GetNamespace()
		if _, ok := object.(*api.Workload); ok {
			namespace = object.GetLabels()[api.NamespaceLabel]
		}
		return []reconcile.Request{{NamespacedName: api.ClusterKey(namespace, name)}}
	})
	return ctrl.NewControllerManagedBy(mgr).
		For(&api.AppGroup{}).
		Watches(&api.Workload{}, toGroup).
		Watches(&batchv1.Job{}, toGroup).
		Watches(&batchv1.CronJob{}, toGroup).
		Watches(&appsv1.Deployment{}, toGroup).
		Watches(&appsv1.StatefulSet{}, toGroup).
		Watches(&appsv1.DaemonSet{}, toGroup).
		Watches(&corev1.Service{}, toGroup).
		Watches(&networkingv1.Ingress{}, toGroup).
		Watches(&corev1.ConfigMap{}, toGroup).
		Watches(&corev1.Secret{}, toGroup).
		Watches(&corev1.PersistentVolumeClaim{}, toGroup).
		Watches(&corev1.Pod{}, toGroup).
		Watches(&corev1.Node{}, handler.EnqueueRequestsFromMapFunc(r.groupsForNode)).
		Complete(r)
}

func cronReady(cron *batchv1.CronJob) bool {
	return cron.DeletionTimestamp == nil && (cron.Spec.Suspend == nil || !*cron.Spec.Suspend)
}

// SchedulesAppWorkloads keeps ordinary installations out of replica management
// until the group has a scheduling policy. Jobs can still join the group.
func SchedulesAppWorkloads(group *api.AppGroup) bool {
	return group.Spec.Install == nil || group.Spec.Scheduling != nil
}

func QueueingEnabled(group *api.AppGroup) bool {
	policy := group.Spec.SchedulingPolicy()
	return policy.QueueingStrategy != "Disabled" && len(policy.ResourceLimits.CoveredResources) > 0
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

// Terminal reports whether Kubernetes has finished the Job.
func Terminal(job *batchv1.Job) bool {
	for _, condition := range job.Status.Conditions {
		if condition.Status == corev1.ConditionTrue && (condition.Type == batchv1.JobComplete || condition.Type == batchv1.JobFailed) {
			return true
		}
	}
	return false
}
func (r *Reconciler) suspend(ctx context.Context, job *batchv1.Job, value bool) error {
	if job.Spec.Suspend != nil && *job.Spec.Suspend == value {
		return nil
	}
	base := job.DeepCopy()
	job.Spec.Suspend = &value
	return r.Patch(ctx, job, client.MergeFromWithOptions(base, client.MergeFromWithOptimisticLock{}))
}
