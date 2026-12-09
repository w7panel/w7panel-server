package jobgroup

import (
	"context"
	"encoding/json"
	"testing"

	api "github.com/w7panel/w7panel/k8s/pkg/apis/appgroup/v1alpha1"
	jobgroupapi "github.com/w7panel/w7panel/k8s/pkg/apis/jobgroup/v1alpha1"
	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func TestReconcileGroupsMultipleResourceTypes(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := api.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := jobgroupapi.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	group := &api.AppGroup{ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{api.ResourceTypeLabel: "batch"}, Name: "batch", Namespace: "default"}, Spec: api.AppGroupSpec{
		ResourceLimits: api.ResourceLimits{CoveredResources: []corev1.ResourceName{pods}, Resources: corev1.ResourceList{pods: resource.MustParse("2")}},
	}}
	deployment := func(name, desired string) *appsv1.Deployment {
		zero := int32(0)
		return &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "default", UID: types.UID(name), Annotations: map[string]string{
			api.Annotation: "batch", desiredReplicasAnnotation: desired,
		}}, Spec: appsv1.DeploymentSpec{Replicas: &zero, Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{
			Containers: []corev1.Container{{Name: "main", Image: "busybox"}},
		}}}}
	}
	service := &corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: "front", Namespace: "default", UID: "front", Annotations: map[string]string{api.Annotation: "batch"}}}
	store := fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(&api.Workload{}).WithObjects(group, deployment("alpha", "2"), deployment("beta", "1"), service).Build()
	r := &Reconciler{Client: store}
	key := types.NamespacedName{Namespace: "default", Name: "batch"}
	for range 8 {
		if _, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: key}); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.Get(context.Background(), key, group); err != nil {
		t.Fatal(err)
	}
	if group.Status.Scheduling.Ready || group.Status.Scheduling.Phase != "Pending" {
		t.Fatalf("unexpected group status: %+v", group.Status)
	}
	byName := map[string]api.AppGroupItem{}
	for _, item := range group.Status.Scheduling.Items {
		byName[item.Name] = item
	}
	if byName["alpha"].AdmittedReplicas != 2 || byName["beta"].Phase != "Queued" || byName["front"].Phase != "Associated" {
		t.Fatalf("unexpected resource states: %+v", group.Status.Scheduling.Items)
	}
	if value := group.Status.Scheduling.Resources.Pending[pods]; value.Cmp(resource.MustParse("1")) != 0 {
		t.Fatalf("unexpected pending demand: %v", group.Status.Scheduling.Resources.Pending)
	}
	workload := &api.Workload{}
	if err := store.Get(context.Background(), key, workload); err != nil {
		t.Fatal(err)
	}
	if len(workload.Spec.PodSets) != 1 || workload.Spec.PodSets[0].Name != "Deployment/alpha" {
		t.Fatalf("Workload must contain only admitted compute resources: %+v", workload.Spec.PodSets)
	}
	group.Spec.ResourceLimits.Resources[pods] = resource.MustParse("1")
	if err := store.Update(context.Background(), group); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		if _, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: key}); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.Get(context.Background(), key, group); err != nil {
		t.Fatal(err)
	}
	if group.Status.Scheduling.Items[0].AdmittedReplicas != 1 {
		t.Fatalf("quota shrink did not reduce admitted replicas: %+v", group.Status.Scheduling.Items)
	}
}

func TestHelmPodUsageBlocksControllableAdmission(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := api.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := jobgroupapi.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	group := &api.AppGroup{ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{api.ResourceTypeLabel: "batch"}, Name: "release", Namespace: "default"}, Spec: api.AppGroupSpec{ResourceLimits: api.ResourceLimits{
		CoveredResources: []corev1.ResourceName{corev1.ResourceCPU}, Resources: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("1")},
	}}}
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "helm-pod", Namespace: "default", Labels: map[string]string{"app.kubernetes.io/instance": "release"}}, Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "main"}}}}
	if podGroupName(pod) != group.Name {
		t.Fatal("existing Helm Pod was not associated")
	}
	deployment := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "worker", Namespace: "default", UID: "worker", Annotations: map[string]string{api.Annotation: group.Name}}, Spec: appsv1.DeploymentSpec{Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "main", Resources: corev1.ResourceRequirements{Limits: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("100m")}}}}}}}}
	store := fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(&api.Workload{}).WithObjects(group, pod, deployment).Build()
	r := &Reconciler{Client: store, podUsage: func(context.Context, string) (map[string]corev1.ResourceList, error) {
		return map[string]corev1.ResourceList{"helm-pod": {corev1.ResourceCPU: resource.MustParse("2")}}, nil
	}}
	key := types.NamespacedName{Namespace: "default", Name: group.Name}
	for range 5 {
		if _, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: key}); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.Get(context.Background(), key, group); err != nil {
		t.Fatal(err)
	}
	if group.Status.Scheduling.Items[0].Phase != "Queued" || group.Status.Scheduling.Resources.Used.Cpu().Cmp(resource.MustParse("2")) != 0 {
		t.Fatalf("actual usage did not block new admission: %+v", group.Status)
	}
	if value := group.Status.Scheduling.Resources.Allocated[pods]; value.Cmp(resource.MustParse("1")) != 0 {
		t.Fatalf("observed Pod count was not recorded: %v", group.Status.Scheduling.Resources.Allocated)
	}
	if len(group.Status.Scheduling.Items) != 2 || group.Status.Scheduling.Items[1].Kind != "Pod" || group.Status.Scheduling.Items[1].Name != pod.Name {
		t.Fatalf("observed Pod was not listed: %+v", group.Status.Scheduling.Items)
	}
	if err := store.Get(context.Background(), types.NamespacedName{Namespace: "default", Name: pod.Name}, pod); err != nil {
		t.Fatal("observed Helm Pod must not be deleted: ", err)
	}
}

func TestPodGroupNameAnnotationsTakePrecedence(t *testing.T) {
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Annotations: map[string]string{"w7panel.com/appgroup": "app", "meta.helm.sh/release-name": "helm"}, Labels: map[string]string{"app.kubernetes.io/instance": "label"}}}
	if got := podGroupName(pod); got != "app" {
		t.Fatalf("appgroup annotation = %q", got)
	}
	delete(pod.Annotations, "w7panel.com/appgroup")
	if got := podGroupName(pod); got != "helm" {
		t.Fatalf("Helm release annotation = %q", got)
	}
	pod.Annotations[api.Annotation] = "explicit"
	if got := podGroupName(pod); got != "explicit" {
		t.Fatalf("explicit JobGroup association = %q", got)
	}
}

func TestEligibleDaemonNodes(t *testing.T) {
	ready := []corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionTrue}}
	nodes := []corev1.Node{
		{ObjectMeta: metav1.ObjectMeta{Name: "a", Labels: map[string]string{"pool": "batch"}}, Status: corev1.NodeStatus{Conditions: ready}},
		{ObjectMeta: metav1.ObjectMeta{Name: "b", Labels: map[string]string{"pool": "other"}}, Status: corev1.NodeStatus{Conditions: ready}},
		{ObjectMeta: metav1.ObjectMeta{Name: "c", Labels: map[string]string{"pool": "batch"}}, Spec: corev1.NodeSpec{Unschedulable: true}, Status: corev1.NodeStatus{Conditions: ready}},
	}
	got := eligibleNodes(nodes, corev1.PodSpec{NodeSelector: map[string]string{"pool": "batch"}})
	if len(got) != 1 || got[0] != "a" {
		t.Fatalf("unexpected DaemonSet targets: %v", got)
	}
}

func TestDesiredReplicasRejectsInvalidAnnotation(t *testing.T) {
	for _, value := range []string{"-1", "many", "999999999999999999"} {
		if _, err := desiredReplicas(nil, map[string]string{desiredReplicasAnnotation: value}, api.AppGroupItem{}, ""); err == nil {
			t.Fatalf("invalid desired replicas %q was accepted", value)
		}
	}
}

func TestAdmissionKeepsDesiredReplicasUntilScaleIsApplied(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	zero := int32(0)
	deployment := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "app", Namespace: "default", Annotations: map[string]string{desiredReplicasAnnotation: "1"}}, Spec: appsv1.DeploymentSpec{Replicas: &zero}}
	store := fake.NewClientBuilder().WithScheme(scheme).WithObjects(deployment).Build()
	r := &Reconciler{Client: store}
	entry := &groupedResource{object: deployment, admitted: 1}
	key := types.NamespacedName{Namespace: "default", Name: "app"}
	if err := r.applyAdmission(context.Background(), entry); err != nil {
		t.Fatal(err)
	}
	if err := store.Get(context.Background(), key, deployment); err != nil {
		t.Fatal(err)
	}
	if *deployment.Spec.Replicas != 1 || deployment.Annotations[desiredReplicasAnnotation] != "1" {
		t.Fatalf("desired replicas were cleared before scaling: %+v", deployment)
	}
	entry.object = deployment
	if err := r.applyAdmission(context.Background(), entry); err != nil {
		t.Fatal(err)
	}
	if err := store.Get(context.Background(), key, deployment); err != nil {
		t.Fatal(err)
	}
	if deployment.Annotations[desiredReplicasAnnotation] != "" {
		t.Fatalf("desired replicas were not cleared after scaling: %+v", deployment.Annotations)
	}
}

func TestDeletingGroupRemovesAssociatedResources(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := api.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := jobgroupapi.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	group := &api.AppGroup{ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{api.ResourceTypeLabel: "batch"}, Name: "batch", Namespace: "default", Finalizers: []string{groupFinalizer}}}
	service := &corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: "default", Annotations: map[string]string{api.Annotation: "batch"}}}
	store := fake.NewClientBuilder().WithScheme(scheme).WithObjects(group, service).Build()
	r := &Reconciler{Client: store}
	key := types.NamespacedName{Namespace: "default", Name: "batch"}
	if err := store.Delete(context.Background(), group); err != nil {
		t.Fatal(err)
	}
	for range 4 {
		if _, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: key}); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.Get(context.Background(), types.NamespacedName{Namespace: "default", Name: "web"}, service); !apierrors.IsNotFound(err) {
		t.Fatalf("associated Service survived group deletion: %v", err)
	}
	if err := store.Get(context.Background(), key, group); !apierrors.IsNotFound(err) {
		t.Fatalf("JobGroup finalizer did not finish: %v", err)
	}
}

func TestLegacyJobWorkloadMigratesAfterGroupSnapshot(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := api.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := jobgroupapi.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	group := &api.AppGroup{ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{api.ResourceTypeLabel: "batch"}, Name: "batch", Namespace: "default"}}
	job := &batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: "old", Namespace: "default", UID: "job-uid", Annotations: map[string]string{api.Annotation: "batch"}}, Spec: batchv1.JobSpec{Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "main", Image: "busybox"}}}}}}
	old := &api.Workload{ObjectMeta: metav1.ObjectMeta{Name: "old", Namespace: "default", Annotations: map[string]string{api.Annotation: "batch", jobUIDAnnotation: "job-uid"}}, Spec: api.WorkloadSpec{PodSets: jobPodSets(job)}, Status: api.WorkloadStatus{Phase: "Admitted"}}
	store := fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(&api.Workload{}).WithObjects(group, job, old).Build()
	r := &Reconciler{Client: store}
	key := types.NamespacedName{Namespace: "default", Name: "batch"}
	for range 5 {
		if _, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: key}); err != nil {
			t.Fatal(err)
		}
	}
	aggregate := &api.Workload{}
	if err := store.Get(context.Background(), key, aggregate); err != nil {
		t.Fatal(err)
	}
	if len(aggregate.Spec.PodSets) != 1 || aggregate.Spec.PodSets[0].Name != "Job/old" {
		t.Fatalf("old Job was not retained in aggregate Workload: %+v", aggregate.Spec.PodSets)
	}
	if err := store.Get(context.Background(), types.NamespacedName{Namespace: "default", Name: "old"}, old); !apierrors.IsNotFound(err) {
		t.Fatalf("legacy Workload was not removed: %v", err)
	}
}

func TestLegacyQueuedJobResumesAfterMigration(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := api.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := jobgroupapi.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	group := &api.AppGroup{ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{api.ResourceTypeLabel: "batch"}, Name: "batch", Namespace: "default"}, Spec: api.AppGroupSpec{
		ResourceLimits: api.ResourceLimits{CoveredResources: []corev1.ResourceName{pods}, Resources: corev1.ResourceList{pods: resource.MustParse("1")}},
	}}
	paused := true
	job := &batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: "queued", Namespace: "default", UID: "job-uid", Annotations: map[string]string{api.Annotation: "batch"}}, Spec: batchv1.JobSpec{
		Suspend: &paused, Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "main", Image: "busybox"}}}},
	}}
	old := &api.Workload{ObjectMeta: metav1.ObjectMeta{Name: "queued", Namespace: "default", Annotations: map[string]string{api.Annotation: "batch", jobUIDAnnotation: "job-uid"}}, Spec: api.WorkloadSpec{PodSets: jobPodSets(job)}, Status: api.WorkloadStatus{Phase: "Queued"}}
	store := fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(&api.Workload{}).WithObjects(group, job, old).Build()
	r := &Reconciler{Client: store}
	key := types.NamespacedName{Namespace: "default", Name: "batch"}
	for range 5 {
		if _, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: key}); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.Get(context.Background(), types.NamespacedName{Namespace: "default", Name: "queued"}, job); err != nil {
		t.Fatal(err)
	}
	if job.Spec.Suspend == nil || *job.Spec.Suspend {
		t.Fatal("legacy queued Job stayed suspended after quota became available")
	}
}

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
	if err := jobgroupapi.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	group := &api.AppGroup{
		ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{api.ResourceTypeLabel: "batch"}, Name: "batch", Namespace: "default"},
		Spec:       api.AppGroupSpec{ResourceLimits: api.ResourceLimits{CoveredResources: []corev1.ResourceName{corev1.ResourceEphemeralStorage}, Resources: corev1.ResourceList{corev1.ResourceEphemeralStorage: resource.MustParse("20Gi")}}},
	}
	pod := func(name string) *corev1.Pod {
		return &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "default", Annotations: map[string]string{
			api.Annotation: "batch", rootfsSizeAnnotation: "10Gi", rootfsVolumeAnnotation: "shared-pvc",
		}}}
	}
	store := fake.NewClientBuilder().WithScheme(scheme).WithObjects(group, pod("first"), pod("second")).Build()
	r := &Reconciler{Client: store}
	key := types.NamespacedName{Name: group.Name, Namespace: group.Namespace}
	if _, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: key}); err != nil {
		t.Fatal(err)
	}
	if err := store.Get(context.Background(), key, group); err != nil {
		t.Fatal(err)
	}
	allocated := group.Status.Scheduling.Resources.Allocated[corev1.ResourceEphemeralStorage]
	remaining := group.Status.Scheduling.Resources.Remaining[corev1.ResourceEphemeralStorage]
	if allocated.Cmp(resource.MustParse("10Gi")) != 0 || remaining.Cmp(resource.MustParse("10Gi")) != 0 {
		t.Fatalf("unexpected disk status: allocated=%v remaining=%v", allocated, remaining)
	}
	encoded, err := json.Marshal(group.Status.Scheduling.Resources)
	if err != nil {
		t.Fatal(err)
	}
	if string(encoded) != `{"allocated":{"ephemeral-storage":"10Gi"},"remaining":{"ephemeral-storage":"10Gi"}}` {
		t.Fatalf("unexpected resource status JSON: %s", encoded)
	}
}

func TestCronJobReadiness(t *testing.T) {
	paused := true
	cron := &batchv1.CronJob{}
	if !cronReady(cron) {
		t.Fatal("active CronJob should be ready")
	}
	cron.Spec.Suspend = &paused
	if cronReady(cron) {
		t.Fatal("suspended CronJob should not be ready")
	}
}

func TestReconcilePublishesReadyAndAPIVersion(t *testing.T) {
	scheme := runtime.NewScheme()
	for _, register := range []func(*runtime.Scheme) error{corev1.AddToScheme, appsv1.AddToScheme, networkingv1.AddToScheme} {
		if err := register(scheme); err != nil {
			t.Fatal(err)
		}
	}
	if err := api.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := jobgroupapi.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := batchv1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	group := &api.AppGroup{ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{api.ResourceTypeLabel: "batch"}, Name: "batch", Namespace: "default"}}
	cron := &batchv1.CronJob{ObjectMeta: metav1.ObjectMeta{Name: "daily", Namespace: "default", Annotations: map[string]string{api.Annotation: "batch"}}}
	client := fake.NewClientBuilder().WithScheme(scheme).WithObjects(group, cron).Build()
	r := &Reconciler{Client: client}
	request := ctrl.Request{NamespacedName: types.NamespacedName{Name: "batch", Namespace: "default"}}
	if _, err := r.Reconcile(context.Background(), request); err != nil {
		t.Fatal(err)
	}
	actual := &api.AppGroup{}
	if err := client.Get(context.Background(), request.NamespacedName, actual); err != nil {
		t.Fatal(err)
	}
	if actual.Status.Items == nil || actual.Status.DeployItems == nil || actual.Status.Scheduling == nil || !actual.Status.Scheduling.Ready || len(actual.Status.Scheduling.Items) != 1 || actual.Status.Scheduling.Items[0].APIVersion != "batch/v1" || !actual.Status.Scheduling.Items[0].Ready {
		t.Fatalf("unexpected JobGroup status: %+v, scheduling: %+v", actual.Status, actual.Status.Scheduling)
	}
}
