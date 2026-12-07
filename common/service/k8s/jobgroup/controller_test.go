package jobgroup

import (
	"context"
	"encoding/json"
	"testing"

	api "github.com/w7panel/w7panel/k8s/pkg/apis/jobgroup/v1alpha1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func TestJobPodSetsAfterCRDPrunesTemplateMetadata(t *testing.T) {
	job := &batchv1.Job{Spec: batchv1.JobSpec{Template: corev1.PodTemplateSpec{
		ObjectMeta: metav1.ObjectMeta{Annotations: map[string]string{"kubernetes.io/ingress-bandwidth": "1M"}},
		Spec: corev1.PodSpec{Containers: []corev1.Container{{Resources: corev1.ResourceRequirements{
			Limits: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("60m")},
		}}}},
	}}}
	expected := jobPodSets(job)
	persisted := jobPodSets(job)
	persisted[0].Template.ObjectMeta = metav1.ObjectMeta{}
	if !samePodSets(persisted, expected) {
		t.Fatal("CRD-pruned template metadata caused repeated Workload updates")
	}
	amount, err := demand(expected, map[string]struct{}{})
	if err != nil {
		t.Fatal(err)
	}
	bandwidth := amount["ingress-bandwidth"]
	if bandwidth.Cmp(resource.MustParse("1M")) != 0 {
		t.Fatal("Job annotation must still contribute to resource demand")
	}
	persisted[0].Replicas = 2
	if samePodSets(persisted, expected) {
		t.Fatal("replica changes must update the Workload")
	}
}

func TestReconcileReportsDeduplicatedPodSystemDisk(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := api.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	group := &api.JobGroup{
		ObjectMeta: metav1.ObjectMeta{Name: "batch", Namespace: "default"},
		Spec: api.JobGroupSpec{ResourceLimits: []api.ResourceLimit{{
			CoveredResources: []corev1.ResourceName{corev1.ResourceEphemeralStorage},
			Resources:        corev1.ResourceList{corev1.ResourceEphemeralStorage: resource.MustParse("20Gi")},
		}}},
	}
	pod := func(name string) *corev1.Pod {
		return &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "default", Annotations: map[string]string{
			api.Annotation: "batch", rootfsSizeAnnotation: "10Gi", rootfsVolumeAnnotation: "shared-pvc",
		}}}
	}
	store := fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(&api.JobGroup{}).WithObjects(group, pod("first"), pod("second")).Build()
	r := &Reconciler{Client: store}
	key := types.NamespacedName{Name: group.Name, Namespace: group.Namespace}
	if _, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: key}); err != nil {
		t.Fatal(err)
	}
	if err := store.Get(context.Background(), key, group); err != nil {
		t.Fatal(err)
	}
	allocated := group.Status.Resources.Allocated[corev1.ResourceEphemeralStorage]
	remaining := group.Status.Resources.Remaining[corev1.ResourceEphemeralStorage]
	if allocated.Cmp(resource.MustParse("10Gi")) != 0 || remaining.Cmp(resource.MustParse("10Gi")) != 0 {
		t.Fatalf("unexpected disk status: allocated=%v remaining=%v", allocated, remaining)
	}
	encoded, err := json.Marshal(group.Status.Resources)
	if err != nil {
		t.Fatal(err)
	}
	if string(encoded) != `{"allocated":{"ephemeral-storage":"10Gi"},"remaining":{"ephemeral-storage":"10Gi"}}` {
		t.Fatalf("unexpected resource status JSON: %s", encoded)
	}
}

func TestJobGroupItemReadiness(t *testing.T) {
	paused := true
	cron := &batchv1.CronJob{}
	if !cronReady(cron) {
		t.Fatal("active CronJob should be ready")
	}
	cron.Spec.Suspend = &paused
	if cronReady(cron) {
		t.Fatal("suspended CronJob should not be ready")
	}
	job := &batchv1.Job{}
	workload := &api.Workload{Status: api.WorkloadStatus{Phase: "Queued"}}
	if jobReady(job, workload) {
		t.Fatal("queued Job should not be ready")
	}
	workload.Status.Phase = "Admitted"
	if !jobReady(job, workload) {
		t.Fatal("admitted Job should be ready")
	}
	job.Spec.Suspend = &paused
	if jobReady(job, workload) {
		t.Fatal("suspended Job should not be ready")
	}
	job.Status.Conditions = []batchv1.JobCondition{{Type: batchv1.JobComplete, Status: corev1.ConditionTrue}}
	job.Status.Succeeded = 1
	if !jobReady(job, workload) {
		t.Fatal("completed Job should be ready")
	}
}

func TestReconcilePublishesReadyAndAPIVersion(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := api.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := batchv1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	group := &api.JobGroup{ObjectMeta: metav1.ObjectMeta{Name: "batch", Namespace: "default"}}
	cron := &batchv1.CronJob{ObjectMeta: metav1.ObjectMeta{Name: "daily", Namespace: "default", Annotations: map[string]string{api.Annotation: "batch"}}}
	client := fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(group).WithObjects(group, cron).Build()
	r := &Reconciler{Client: client}
	request := ctrl.Request{NamespacedName: types.NamespacedName{Name: "batch", Namespace: "default"}}
	if _, err := r.Reconcile(context.Background(), request); err != nil {
		t.Fatal(err)
	}
	actual := &api.JobGroup{}
	if err := client.Get(context.Background(), request.NamespacedName, actual); err != nil {
		t.Fatal(err)
	}
	if !actual.Status.Ready || len(actual.Status.Items) != 1 || actual.Status.Items[0].APIVersion != "batch/v1" || !actual.Status.Items[0].Ready {
		t.Fatalf("unexpected JobGroup status: %+v", actual.Status)
	}
}
