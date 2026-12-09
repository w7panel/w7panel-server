package jobgroup

import (
	"context"
	"reflect"

	api "github.com/w7panel/w7panel/k8s/pkg/apis/appgroup/v1alpha1"
	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	metricsclient "k8s.io/metrics/pkg/client/clientset/versioned"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
)

const jobUIDAnnotation = "w7panel.com/job-uid"

type Reconciler struct {
	client.Client
	podUsage func(context.Context, string) (map[string]corev1.ResourceList, error)
}

func Setup(mgr ctrl.Manager) error {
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
		name := object.GetAnnotations()[api.Annotation]
		if pod, ok := object.(*corev1.Pod); ok {
			name = podGroupName(pod)
		}
		if name == "" {
			return nil
		}
		return []reconcile.Request{{NamespacedName: types.NamespacedName{Namespace: object.GetNamespace(), Name: name}}}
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

func podGroupName(pod *corev1.Pod) string {
	for _, value := range []string{pod.Annotations[api.Annotation], pod.Annotations["w7panel.com/appgroup"], pod.Annotations["meta.helm.sh/release-name"], pod.Labels["app.kubernetes.io/instance"]} {
		if value != "" {
			return value
		}
	}
	return ""
}

func active(workload *api.Workload) bool { return workload.Spec.Active == nil || *workload.Spec.Active }
func cronReady(cron *batchv1.CronJob) bool {
	return cron.DeletionTimestamp == nil && (cron.Spec.Suspend == nil || !*cron.Spec.Suspend)
}
func QueueingEnabled(group *api.AppGroup) bool {
	return group.Spec.QueueingStrategy != "Disabled" && len(group.Spec.ResourceLimits.CoveredResources) > 0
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
func (r *Reconciler) suspend(ctx context.Context, job *batchv1.Job, value bool) error {
	if job.Spec.Suspend != nil && *job.Spec.Suspend == value {
		return nil
	}
	base := job.DeepCopy()
	job.Spec.Suspend = &value
	return r.Patch(ctx, job, client.MergeFrom(base))
}
