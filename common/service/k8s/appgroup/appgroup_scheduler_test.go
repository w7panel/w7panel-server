package appgroup

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/w7panel/w7panel/common/service/k8s"
	addon "github.com/w7panel/w7panel/k8s/pkg/apis/addon/v1alpha1"
	api "github.com/w7panel/w7panel/k8s/pkg/apis/appgroup/v1alpha1"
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
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
)

func TestReconcileGroupsMultipleResourceTypes(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := api.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	group := &api.AppGroup{ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{api.ResourceTypeLabel: "batch", api.NamespaceLabel: "default"}, Name: "batch"}, Spec: api.AppGroupSpec{Scheduling: &api.SchedulingSpec{
		ResourceLimits: api.ResourceLimits{CoveredResources: []corev1.ResourceName{pods}, Resources: corev1.ResourceList{pods: resource.MustParse("2")}},
	}}}
	deployment := func(name, desired string) *appsv1.Deployment {
		zero := int32(0)
		return &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "default", UID: types.UID(name), Annotations: map[string]string{
			api.GroupNameKey: "batch", desiredReplicasAnnotation: desired,
		}}, Spec: appsv1.DeploymentSpec{Replicas: &zero, Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{
			Containers: []corev1.Container{{Name: "main", Image: "busybox"}},
		}}}}
	}
	service := &corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: "front", Namespace: "default", UID: "front", Annotations: map[string]string{api.GroupNameKey: "batch"}}}
	store := fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(&api.Workload{}).WithObjects(group, deployment("alpha", "2"), deployment("beta", "1"), service).Build()
	r := &Reconciler{Client: store}
	key := types.NamespacedName{Name: "batch"}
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
	group.Spec.Scheduling.ResourceLimits.Resources[pods] = resource.MustParse("1")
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
	alpha := &appsv1.Deployment{}
	if err := store.Get(t.Context(), types.NamespacedName{Namespace: "default", Name: "alpha"}, alpha); err != nil {
		t.Fatal(err)
	}
	status := group.Status.Scheduling
	if *alpha.Spec.Replicas != 2 || status.Items[0].AdmittedReplicas != 2 || status.Items[1].Phase != "Queued" ||
		status.Resources.Allocated.Pods().Value() != 2 {
		t.Fatalf("lower quota disrupted existing replicas or admitted new work: %+v", status)
	}
}

func TestInstallationGroupNameWithoutScheduling(t *testing.T) {
	scheme := runtime.NewScheme()
	for _, add := range []func(*runtime.Scheme) error{clientgoscheme.AddToScheme, api.AddToScheme} {
		if err := add(scheme); err != nil {
			t.Fatal(err)
		}
	}
	group := &api.AppGroup{ObjectMeta: metav1.ObjectMeta{Name: "suite", Namespace: "tenant"}}
	group.Spec.Install = &api.InstallSpec{Type: api.ZPK}
	meta := metav1.ObjectMeta{Name: "web", Namespace: group.Namespace, Annotations: map[string]string{"w7panel.com/group-name": group.GroupName()}}
	web := &appsv1.Deployment{ObjectMeta: meta}
	stored := group.ClusterCopy()
	store := fake.NewClientBuilder().WithScheme(scheme).WithObjects(web, stored).WithInterceptorFuncs(interceptor.Funcs{
		List: func(ctx context.Context, c client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
			if _, ok := list.(*corev1.PodList); ok {
				t.Fatal("unlimited group should not list Pods")
			}
			return c.List(ctx, list, opts...)
		},
	}).Build()
	ctx := t.Context()
	if occupied, err := HasAssociatedResources(ctx, store, group); err != nil || !occupied {
		t.Fatalf("ownership check missed the installation Deployment: %v", err)
	}
	r := &Reconciler{Client: store}
	key := client.ObjectKeyFromObject(stored)
	run := func() {
		t.Helper()
		for range 4 {
			if _, err := r.Reconcile(ctx, ctrl.Request{NamespacedName: key}); err != nil {
				t.Fatal(err)
			}
		}
		if err := store.Get(ctx, key, stored); err != nil {
			t.Fatal(err)
		}
	}
	run()
	require.Nil(t, stored.Spec.Scheduling)
	require.Len(t, stored.Status.Scheduling.Items, 1)
	require.Equal(t, "Admitted", stored.Status.Scheduling.Items[0].Phase)
	require.EqualValues(t, 1, stored.Status.Scheduling.Items[0].AdmittedReplicas)
	if err := store.Create(ctx, &batchv1.Job{ObjectMeta: meta}); err != nil {
		t.Fatal(err)
	}
	run()
	require.Len(t, stored.Status.Scheduling.Items, 2)
	require.EqualValues(t, 2, stored.Status.Scheduling.Resources.Allocated.Pods().Value())
	result, err := r.Reconcile(ctx, ctrl.Request{NamespacedName: key})
	require.NoError(t, err)
	require.True(t, result.IsZero())
	require.True(t, apierrors.IsNotFound(store.Get(ctx, key, &api.Workload{})))
	stored.Spec.Scheduling = &api.SchedulingSpec{}
	if err := store.Update(ctx, stored); err != nil {
		t.Fatal(err)
	}
	run()
	if status := stored.Status.Scheduling; status == nil || len(status.Items) != 2 {
		t.Fatalf("configured group should include both resources: %+v", status)
	}
}

func TestOnlyBoundPodUsageBlocksAdmission(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := api.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	group := &api.AppGroup{ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{api.ResourceTypeLabel: "batch", api.NamespaceLabel: "default"}, Name: "release"}, Spec: api.AppGroupSpec{Scheduling: &api.SchedulingSpec{ResourceLimits: api.ResourceLimits{
		CoveredResources: []corev1.ResourceName{corev1.ResourceCPU}, Resources: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("1")},
	}}}}
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "helm-pod", Namespace: "default", Labels: map[string]string{"app.kubernetes.io/instance": "release", api.GroupNameKey: "release"}}, Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "main"}}}}
	pod.Annotations = map[string]string{rootfsSizeAnnotation: "10Gi"}
	deployment := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "worker", Namespace: "default", UID: "worker", Annotations: map[string]string{api.GroupNameKey: group.GroupName()}}, Spec: appsv1.DeploymentSpec{Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "main", Resources: corev1.ResourceRequirements{Limits: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("100m")}}}}}}}}
	store := fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(&api.Workload{}).WithObjects(group, pod, deployment).Build()
	r := &Reconciler{Client: store, podUsage: func(context.Context, string) (map[string]corev1.ResourceList, error) {
		return map[string]corev1.ResourceList{"helm-pod": {corev1.ResourceCPU: resource.MustParse("2")}}, nil
	}}
	key := types.NamespacedName{Name: group.Name}
	for range 5 {
		if _, err := r.Reconcile(t.Context(), ctrl.Request{NamespacedName: key}); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.Get(t.Context(), key, group); err != nil {
		t.Fatal(err)
	}
	status := group.Status.Scheduling
	if len(status.Items) != 1 || status.Items[0].Phase != "Admitted" || len(status.Resources.Used) != 0 ||
		status.Resources.Allocated.StorageEphemeral().Sign() != 0 {
		t.Fatalf("unbound Pod counted in scheduling: %+v", status)
	}
	// Only the Helm release annotation is needed for the measured CPU to block admission.
	pod.Annotations["meta.helm.sh/release-name"] = group.Name
	if err := store.Update(t.Context(), pod); err != nil {
		t.Fatal(err)
	}
	if err := store.Get(t.Context(), client.ObjectKeyFromObject(deployment), deployment); err != nil {
		t.Fatal(err)
	}
	deployment.Spec.Replicas = ptr.To[int32](0)
	deployment.Annotations[desiredReplicasAnnotation] = "1"
	if err := store.Update(t.Context(), deployment); err != nil {
		t.Fatal(err)
	}
	group.Status.Scheduling = nil
	if err := store.Update(t.Context(), group); err != nil {
		t.Fatal(err)
	}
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
	if value := group.Status.Scheduling.Resources.Allocated[pods]; !value.IsZero() {
		t.Fatalf("the observed Pod must not duplicate parent reservations: %v", group.Status.Scheduling.Resources.Allocated)
	}
	if len(group.Status.Scheduling.Items) != 2 || group.Status.Scheduling.Items[1].Kind != "Pod" || group.Status.Scheduling.Items[1].Name != pod.Name {
		t.Fatalf("observed Pod was not listed: %+v", group.Status.Scheduling.Items)
	}
	if err := store.Get(context.Background(), types.NamespacedName{Namespace: "default", Name: pod.Name}, pod); err != nil {
		t.Fatal("observed Helm Pod must not be deleted: ", err)
	}
	unavailable := errors.New("metrics unavailable")
	r.podUsage = func(context.Context, string) (map[string]corev1.ResourceList, error) { return nil, unavailable }
	if _, err := r.Reconcile(t.Context(), ctrl.Request{NamespacedName: key}); err != nil {
		t.Fatal(err)
	}
	if err := store.Get(t.Context(), key, group); err != nil {
		t.Fatal(err)
	}
	if group.Status.Scheduling.Items[0].Phase != "Queued" || group.Status.Scheduling.Resources.Used != nil {
		t.Fatalf("missing CPU metrics must keep pending work queued without reporting stale usage: %+v", group.Status.Scheduling)
	}
	pod.Status.Phase = corev1.PodSucceeded
	if err := store.Status().Update(t.Context(), pod); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Reconcile(t.Context(), ctrl.Request{NamespacedName: key}); err != nil {
		t.Fatalf("completed Helm Pod blocked admission: %v", err)
	}
}

func TestNodeEventsOnlyReconcileDaemonSetGroups(t *testing.T) {
	scheme := runtime.NewScheme()
	for _, add := range []func(*runtime.Scheme) error{clientgoscheme.AddToScheme, api.AddToScheme} {
		if err := add(scheme); err != nil {
			t.Fatal(err)
		}
	}
	group := func(name, kind string) *api.AppGroup {
		g := &api.AppGroup{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "team", Labels: map[string]string{api.ResourceTypeLabel: "batch"}}}
		g.Spec.Scheduling = &api.SchedulingSpec{ResourceLimits: api.ResourceLimits{CoveredResources: []corev1.ResourceName{pods}, Resources: corev1.ResourceList{pods: resource.MustParse("1")}}}
		g.Status.Scheduling = &api.SchedulingStatus{Items: []api.AppGroupItem{{Kind: kind}}}
		return g
	}
	jobs, daemon, app := group("jobs", "Job"), group("mixed", "DaemonSet"), group("app", "DaemonSet")
	app.Labels[api.ResourceTypeLabel] = "apps"
	unlimited := group("unlimited", "DaemonSet")
	unlimited.Spec.Scheduling = nil
	objects := []client.Object{jobs.ClusterCopy(), daemon.ClusterCopy(), app.ClusterCopy(), unlimited.ClusterCopy()}
	for _, name := range []string{"first", "second"} {
		objects = append(objects, &appsv1.DaemonSet{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "team", Annotations: map[string]string{api.GroupNameKey: daemon.GroupName()}}})
	}
	nodeLists := 0
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(objects...).WithInterceptorFuncs(interceptor.Funcs{
		List: func(ctx context.Context, c client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
			if _, ok := list.(*corev1.NodeList); ok {
				nodeLists++
			}
			return c.List(ctx, list, opts...)
		},
	}).Build()
	r := &Reconciler{Client: c}
	requests := r.groupsForNode(t.Context(), &corev1.Node{})
	if len(requests) != 2 || !slices.ContainsFunc(requests, func(req ctrl.Request) bool { return req.NamespacedName == api.ClusterKey("team", "mixed") }) ||
		!slices.ContainsFunc(requests, func(req ctrl.Request) bool { return req.NamespacedName == api.ClusterKey("team", "app") }) {
		t.Fatalf("unexpected node event targets: %v", requests)
	}
	if _, err := r.Reconcile(t.Context(), ctrl.Request{NamespacedName: api.ClusterKey("team", "jobs")}); err != nil {
		t.Fatal(err)
	}
	if nodeLists != 0 {
		t.Fatal("group without DaemonSets listed nodes")
	}
	if _, err := r.Reconcile(t.Context(), ctrl.Request{NamespacedName: api.ClusterKey("team", "mixed")}); err != nil {
		t.Fatal(err)
	}
	if nodeLists != 1 {
		t.Fatalf("expected one node list for two DaemonSets, got %d", nodeLists)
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
		if _, err := desiredReplicas(nil, map[string]string{desiredReplicasAnnotation: value}, api.AppGroupItem{}); err == nil {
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
	if _, err := r.applySchedule(t.Context(), []*groupedResource{entry}); err != nil {
		t.Fatal(err)
	}
	if err := store.Get(context.Background(), key, deployment); err != nil {
		t.Fatal(err)
	}
	if *deployment.Spec.Replicas != 1 || deployment.Annotations[desiredReplicasAnnotation] != "1" {
		t.Fatalf("desired replicas were cleared before scaling: %+v", deployment)
	}
	entry.object = deployment
	if _, err := r.applySchedule(t.Context(), []*groupedResource{entry}); err != nil {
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
	ctx := t.Context()
	scheme := runtime.NewScheme()
	require.NoError(t, clientgoscheme.AddToScheme(scheme))
	require.NoError(t, api.AddToScheme(scheme))
	group := &api.AppGroup{ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{api.ResourceTypeLabel: "batch", api.NamespaceLabel: "default"}, Name: "batch", Finalizers: []string{"w7panel.com/finalizer", "example.org/hold"}}}
	service := &corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: "default", Annotations: map[string]string{api.GroupNameKey: "batch"}}}
	workload := &api.Workload{ObjectMeta: metav1.ObjectMeta{Name: group.Name, Labels: group.Labels, Annotations: service.Annotations}}
	helm := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "other", Namespace: "default", Annotations: map[string]string{"meta.helm.sh/release-name": "batch"}}}
	helm.Spec.Template.Annotations = map[string]string{api.GroupNameKey: group.GroupName()}
	templateOnly := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "template", Namespace: "default", UID: "template"}}
	templateOnly.Spec.Template.Annotations = map[string]string{api.GroupNameKey: group.GroupName()}
	store := fake.NewClientBuilder().WithScheme(scheme).WithObjects(group, service, workload, helm, templateOnly).Build()
	r := &Reconciler{Client: store}
	key := client.ObjectKeyFromObject(group)
	require.NoError(t, store.Delete(ctx, group))
	_, err := r.Reconcile(ctx, ctrl.Request{NamespacedName: key})
	require.NoError(t, err)
	manager := &WorkloadManager{sdk: &k8s.Sdk{Ctx: ctx}, cleanupClient: store}
	var retry *appGroupCleanupRetryError
	for _, obj := range []client.Object{service, workload} {
		require.NoError(t, store.Get(ctx, key, group))
		require.Contains(t, group.Finalizers, api.Finalizer)
		require.NoError(t, store.Get(ctx, client.ObjectKeyFromObject(obj), obj))
		require.ErrorAs(t, manager.HandleAppGroup(group.LogicalCopy(), false, false), &retry)
		require.True(t, apierrors.IsNotFound(store.Get(ctx, client.ObjectKeyFromObject(obj), obj)))
	}
	require.NoError(t, store.Get(ctx, key, group))
	require.NoError(t, manager.HandleAppGroup(group.LogicalCopy(), false, false))
	require.NoError(t, store.Get(ctx, key, group))
	require.Equal(t, []string{"example.org/hold"}, group.Finalizers)
	require.NoError(t, store.Get(ctx, client.ObjectKeyFromObject(helm), helm))
	require.True(t, apierrors.IsNotFound(store.Get(ctx, client.ObjectKeyFromObject(templateOnly), templateOnly)))
}

func jobPodSets(job *batchv1.Job) []api.PodSet {
	return []api.PodSet{{Name: "main", Replicas: ptr.Deref(job.Spec.Parallelism, 1), Template: *job.Spec.Template.DeepCopy()}}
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
	amount, err := demand(expected, diskVolumes{})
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
	group := &api.AppGroup{
		ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{api.ResourceTypeLabel: "batch", api.NamespaceLabel: "default"}, Name: "batch"},
		Spec:       api.AppGroupSpec{Scheduling: &api.SchedulingSpec{ResourceLimits: api.ResourceLimits{CoveredResources: []corev1.ResourceName{corev1.ResourceEphemeralStorage}, Resources: corev1.ResourceList{corev1.ResourceEphemeralStorage: resource.MustParse("20Gi")}}}},
	}
	pod := func(name string) *corev1.Pod {
		return &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "default", Annotations: map[string]string{
			api.GroupNameKey: "batch", rootfsSizeAnnotation: "10Gi", rootfsVolumeAnnotation: "shared-pvc",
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
	if err := batchv1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	group := &api.AppGroup{ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{api.ResourceTypeLabel: "batch", api.NamespaceLabel: "default"}, Name: "batch"}}
	cron := &batchv1.CronJob{ObjectMeta: metav1.ObjectMeta{Name: "daily", Namespace: "default", Annotations: map[string]string{api.GroupNameKey: "batch"}}}
	client := fake.NewClientBuilder().WithScheme(scheme).WithObjects(group, cron).Build()
	r := &Reconciler{Client: client}
	request := ctrl.Request{NamespacedName: types.NamespacedName{Name: "batch"}}
	if _, err := r.Reconcile(context.Background(), request); err != nil {
		t.Fatal(err)
	}
	actual := &api.AppGroup{}
	if err := client.Get(context.Background(), request.NamespacedName, actual); err != nil {
		t.Fatal(err)
	}
	if actual.Status.Runtime.Items == nil || actual.Status.Install.Job != nil || actual.Status.Scheduling == nil || !actual.Status.Scheduling.Ready || len(actual.Status.Scheduling.Items) != 1 || actual.Status.Scheduling.Items[0].APIVersion != "batch/v1" || !actual.Status.Scheduling.Items[0].Ready {
		t.Fatalf("unexpected AppGroup status: %+v, scheduling: %+v", actual.Status, actual.Status.Scheduling)
	}
}

func TestAggregateReleasesNextBuild(t *testing.T) {
	ctx := context.Background()
	scheme := runtime.NewScheme()
	for _, add := range []func(*runtime.Scheme) error{clientgoscheme.AddToScheme, api.AddToScheme} {
		if err := add(scheme); err != nil {
			t.Fatal(err)
		}
	}
	const ns, name = "tenant", "image-build"
	key := api.ClusterKey(ns, name)
	group := &api.AppGroup{ObjectMeta: metav1.ObjectMeta{Name: key.Name, Labels: map[string]string{api.ResourceTypeLabel: "batch", api.NamespaceLabel: ns}},
		Spec: api.AppGroupSpec{Scheduling: &api.SchedulingSpec{QueueingStrategy: "StrictFIFO", ResourceLimits: api.ResourceLimits{
			CoveredResources: []corev1.ResourceName{pods}, Resources: corev1.ResourceList{pods: resource.MustParse("1")},
		}}}}
	aggregate := &api.Workload{ObjectMeta: metav1.ObjectMeta{Name: key.Name, UID: "original", Labels: map[string]string{api.NamespaceLabel: ns},
		Annotations: map[string]string{api.GroupNameKey: api.ClusterName(ns, name)}}, Spec: api.WorkloadSpec{PodSets: []api.PodSet{}}}
	newJob := func(id string) *batchv1.Job {
		paused := true
		return &batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: id, Namespace: ns, UID: types.UID(id), Annotations: map[string]string{api.GroupNameKey: api.ClusterName(ns, name)}},
			Spec: batchv1.JobSpec{Suspend: &paused, Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "build", Image: "demo"}}}}}}
	}
	first, second := newJob("a"), newJob("b")
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "old-pod", Namespace: ns, Annotations: map[string]string{api.GroupNameKey: api.ClusterName(ns, name)}}}
	store := fake.NewClientBuilder().WithScheme(scheme).WithObjects(group, aggregate, first, second, pod).Build()
	r := &Reconciler{Client: store}
	reconcile := func() {
		t.Helper()
		for range 6 {
			if _, err := r.Reconcile(ctx, ctrl.Request{NamespacedName: key}); err != nil {
				t.Fatal(err)
			}
		}
		for _, job := range []*batchv1.Job{first, second} {
			if err := store.Get(ctx, types.NamespacedName{Namespace: ns, Name: job.Name}, job); err != nil {
				t.Fatal(err)
			}
		}
		if err := store.Get(ctx, key, aggregate); err != nil {
			t.Fatal(err)
		}
		if aggregate.UID != "original" || aggregate.Annotations[api.GroupNameKey] != api.ClusterName(ns, name) || len(aggregate.Spec.PodSets) != 1 {
			t.Fatalf("aggregate not reused: %+v", aggregate)
		}
	}
	reconcile()
	if *first.Spec.Suspend || !*second.Spec.Suspend || aggregate.Spec.PodSets[0].Name != "Job/a" {
		t.Fatal("first build should be admitted alone")
	}
	first.Status.Conditions = []batchv1.JobCondition{{Type: batchv1.JobComplete, Status: corev1.ConditionTrue}}
	if err := store.Status().Update(ctx, first); err != nil {
		t.Fatal(err)
	}
	reconcile()
	if *first.Spec.Suspend {
		t.Fatal("completed build was suspended again")
	}
	if *second.Spec.Suspend || aggregate.Spec.PodSets[0].Name != "Job/b" {
		t.Fatal("second build was not released after completion")
	}
}

type alternatingPods struct {
	client.Client
	flip bool
}

func (c *alternatingPods) List(ctx context.Context, list client.ObjectList, opts ...client.ListOption) error {
	if err := c.Client.List(ctx, list, opts...); err != nil {
		return err
	}
	if pods, ok := list.(*corev1.PodList); ok {
		c.flip = !c.flip
		if c.flip {
			slices.Reverse(pods.Items)
		}
	}
	return nil
}

func TestAppGroupReleasesJobWithChangingPodOrderAndMetrics(t *testing.T) {
	ctx := t.Context()
	scheme := runtime.NewScheme()
	for _, add := range []func(*runtime.Scheme) error{clientgoscheme.AddToScheme, api.AddToScheme} {
		if err := add(scheme); err != nil {
			t.Fatal(err)
		}
	}
	const ns, name = "team", "render"
	group := &api.AppGroup{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns, Labels: map[string]string{api.ResourceTypeLabel: "apps"}}}
	group.Spec.Scheduling = &api.SchedulingSpec{}
	group.Spec.Scheduling.ResourceLimits = api.ResourceLimits{CoveredResources: []corev1.ResourceName{pods}, Resources: corev1.ResourceList{pods: resource.MustParse("1")}}
	paused := true
	job := &batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: "worker", Namespace: ns, UID: "worker", Annotations: map[string]string{api.GroupNameKey: api.ClusterName(ns, name)}},
		Spec: batchv1.JobSpec{Suspend: &paused, Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "main", Image: "demo"}}}}}}
	pod := func(id string) *corev1.Pod {
		return &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: id, Namespace: ns, Annotations: map[string]string{api.GroupNameKey: api.ClusterName(ns, name)}}}
	}
	unrelated := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "helm", Namespace: ns, Labels: map[string]string{"app.kubernetes.io/instance": name}}}
	c := &alternatingPods{Client: fake.NewClientBuilder().WithScheme(scheme).WithObjects(group.ClusterCopy(), job, unrelated, pod("a"), pod("b")).Build()}
	r := &Reconciler{Client: c, podUsage: func(context.Context, string) (map[string]corev1.ResourceList, error) {
		if c.flip {
			return nil, errors.New("no metrics")
		}
		return map[string]corev1.ResourceList{"a": {corev1.ResourceCPU: resource.MustParse("1")}}, nil
	}}
	for range 8 {
		if _, err := r.Reconcile(ctx, ctrl.Request{NamespacedName: api.ClusterKey(ns, name)}); err != nil {
			t.Fatal(err)
		}
	}
	if err := c.Get(ctx, client.ObjectKeyFromObject(job), job); err != nil || *job.Spec.Suspend {
		t.Fatalf("job not released: %v", err)
	}
	workload := &api.Workload{}
	if err := c.Get(ctx, api.ClusterKey(ns, name), workload); err != nil || len(workload.Spec.PodSets) != 1 || workload.Spec.PodSets[0].Name != "Job/worker" {
		t.Fatalf("aggregate lost logical binding: %+v, %v", workload, err)
	}
	if err := c.Get(ctx, api.ClusterKey(ns, name), group); err != nil || group.Status.Scheduling == nil || group.Labels[api.ResourceTypeLabel] != "apps" {
		t.Fatalf("unexpected application changes: %+v, %v", group, err)
	}
}

func TestClosingBuildQueueDoesNotCascadeConcurrentResources(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := api.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	now := metav1.Now()
	group := &api.AppGroup{ObjectMeta: metav1.ObjectMeta{Name: "image-build", Labels: map[string]string{api.NamespaceLabel: "default", api.ResourceTypeLabel: "batch"}, DeletionTimestamp: &now, Finalizers: []string{api.Finalizer}}}
	service := &corev1.Service{ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "concurrent", UID: "s1", Annotations: map[string]string{api.GroupNameKey: group.GroupName()}}}
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(group, service).Build()
	manager := &WorkloadManager{sdk: &k8s.Sdk{Ctx: t.Context()}, cleanupClient: c}
	var retry *appGroupCleanupRetryError
	if err := manager.HandleAppGroup(group.LogicalCopy(), false, false); !errors.As(err, &retry) {
		t.Fatalf("expected to wait for cleanup: %v", err)
	}
	if err := c.Get(t.Context(), client.ObjectKeyFromObject(service), service); err != nil {
		t.Fatal(err)
	}
}

func TestJobReservationsFollowSavedIntent(t *testing.T) {
	for _, strategy := range []string{"StrictFIFO", "BestEffortFIFO"} {
		t.Run(strategy, func(t *testing.T) {
			scheme := runtime.NewScheme()
			for _, add := range []func(*runtime.Scheme) error{clientgoscheme.AddToScheme, api.AddToScheme} {
				if err := add(scheme); err != nil {
					t.Fatal(err)
				}
			}
			ctx := t.Context()
			group := &api.AppGroup{ObjectMeta: metav1.ObjectMeta{Name: "render", Labels: map[string]string{api.NamespaceLabel: "default", api.ResourceTypeLabel: "batch"}}}
			group.Spec.Scheduling = &api.SchedulingSpec{}
			group.Spec.Scheduling.QueueingStrategy = strategy
			group.Spec.Scheduling.ResourceLimits = api.ResourceLimits{CoveredResources: []corev1.ResourceName{corev1.ResourceCPU, pods},
				Resources: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("1"), pods: resource.MustParse("1")}}
			job := func(name string) *batchv1.Job {
				on := true
				return &batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "default", UID: types.UID(name), Annotations: map[string]string{api.GroupNameKey: group.GroupName()}},
					Spec: batchv1.JobSpec{Suspend: &on, Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "main", Image: "demo"}}}}}}
			}
			a, b := job("a"), job("b")
			for _, task := range []*batchv1.Job{a, b} {
				task.Spec.Template.Spec.Containers[0].Resources.Limits = corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("100m")}
			}
			c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(group, a, b).Build()
			r := &Reconciler{Client: c}
			key := client.ObjectKeyFromObject(group)
			w := &api.Workload{}
			run := func() {
				t.Helper()
				for range 7 {
					if _, err := r.Reconcile(ctx, ctrl.Request{NamespacedName: key}); err != nil {
						t.Fatal(err)
					}
				}
				for _, obj := range []client.Object{a, b, group, w} {
					k := client.ObjectKeyFromObject(obj)
					if obj == w {
						k = key
					}
					if err := c.Get(ctx, k, obj); err != nil {
						t.Fatal(err)
					}
				}
			}
			update := func(obj client.Object) {
				t.Helper()
				if err := c.Update(ctx, obj); err != nil {
					t.Fatal(err)
				}
			}
			assertOnly := func(name string, n int32) {
				t.Helper()
				if len(w.Spec.PodSets) != 1 || w.Spec.PodSets[0].Name != "Job/"+name || w.Spec.PodSets[0].Replicas != n ||
					group.Status.Scheduling.Resources.Allocated.Pods().Value() != int64(n) || *a.Spec.Suspend != (name != "a") || *b.Spec.Suspend != (name != "b") {
					t.Fatalf("want %s x%d: a suspended=%t b suspended=%t status=%+v sets=%v", name, n, *a.Spec.Suspend, *b.Spec.Suspend, group.Status.Scheduling, w.Spec.PodSets)
				}
			}
			run()
			assertOnly("a", 1)
			three := int32(3)
			a.Spec.Parallelism = &three
			update(a)
			run()
			assertOnly("a", 3)
			if group.Status.Scheduling.Items[0].Phase != "Admitted" {
				t.Fatal("running job reported as pending")
			}
			paused := true
			a.Spec.Suspend = &paused
			a.Annotations[desiredSuspendAnnotation] = "true"
			update(a)
			run()
			assertOnly("b", 1)
			status := group.Status.Scheduling
			if status.Items[0].Phase != "Suspended" || status.Items[0].AdmittedReplicas != 0 || status.Resources.Pending.Pods().Sign() != 0 {
				t.Fatalf("paused Job reserved quota: %+v", status)
			}
			a.Annotations[desiredSuspendAnnotation] = "false"
			update(a)
			run()
			assertOnly("b", 1)
			if group.Status.Scheduling.Items[0].Phase != "Queued" {
				t.Fatal("resume must wait for available capacity")
			}
			// A decision is published before the controller unpauses the Job.
			// Policy changes in that gap must still be honored.
			group.Spec.Scheduling.ResourceLimits.Resources[pods] = resource.MustParse("4")
			update(group)
			if _, err := r.Reconcile(ctx, ctrl.Request{NamespacedName: key}); err != nil {
				t.Fatal(err)
			}
			if err := c.Get(ctx, key, group); err != nil {
				t.Fatal(err)
			}
			if group.Status.Scheduling.Items[0].AdmittedReplicas != 3 {
				t.Fatal("expected an unapplied admission")
			}
			group.Spec.Scheduling.ResourceLimits.Resources[pods] = resource.MustParse("3")
			update(group)
			run()
			assertOnly("b", 1)
			group.Spec.Scheduling.ResourceLimits.Resources[pods] = resource.MustParse("4")
			update(group)
			run()
			if *a.Spec.Suspend || *b.Spec.Suspend || group.Status.Scheduling.Resources.Allocated.Pods().Value() != 4 {
				t.Fatalf("expected both jobs after quota increase: %+v", group.Status.Scheduling)
			}
			one := int32(1)
			a.Spec.Parallelism = &one
			update(a)
			run()
			if group.Status.Scheduling.Resources.Allocated.Pods().Value() != 2 {
				t.Fatal("parallelism decrease did not release capacity")
			}
			a.Spec.Parallelism = ptr.To[int32](0)
			update(a)
			run()
			assertOnly("b", 1)
			if group.Status.Scheduling.Items[0].DesiredSuspend {
				t.Fatal("zero parallelism was interpreted as a manual pause")
			}
			a.Spec.Parallelism = ptr.To[int32](1)
			update(a)
			run()
			if *a.Spec.Suspend || *b.Spec.Suspend {
				t.Fatal("restoring parallelism did not resume scheduling")
			}
		})
	}
}

func TestMixedGroupPreservesRunningReplicas(t *testing.T) {
	for _, category := range []string{"apps", "batch"} {
		t.Run(category, func(t *testing.T) {
			testMixedGroupPreservesRunningReplicas(t, category)
		})
	}
}

func testMixedGroupPreservesRunningReplicas(t *testing.T, category string) {
	scheme := runtime.NewScheme()
	for _, add := range []func(*runtime.Scheme) error{clientgoscheme.AddToScheme, api.AddToScheme} {
		if err := add(scheme); err != nil {
			t.Fatal(err)
		}
	}
	group := &api.AppGroup{ObjectMeta: metav1.ObjectMeta{Name: "render", Labels: map[string]string{api.NamespaceLabel: "default", api.ResourceTypeLabel: category}}}
	group.Spec.Scheduling = &api.SchedulingSpec{}
	group.Spec.Scheduling.QueueingStrategy = "StrictFIFO"
	group.Spec.Scheduling.ResourceLimits = api.ResourceLimits{CoveredResources: []corev1.ResourceName{pods}, Resources: corev1.ResourceList{pods: resource.MustParse("3")}}
	meta := func(name string) metav1.ObjectMeta {
		return metav1.ObjectMeta{Name: name, Namespace: "default", UID: types.UID(name), Annotations: map[string]string{api.GroupNameKey: group.GroupName()}}
	}
	web := &appsv1.Deployment{ObjectMeta: meta("web"), Spec: appsv1.DeploymentSpec{Replicas: ptr.To[int32](1)}}
	db := &appsv1.StatefulSet{ObjectMeta: meta("db"), Spec: appsv1.StatefulSetSpec{Replicas: ptr.To[int32](1)}}
	running := &batchv1.Job{ObjectMeta: meta("a"), Spec: batchv1.JobSpec{Suspend: ptr.To(false)}}
	waiting := &batchv1.Job{ObjectMeta: meta("b"), Spec: batchv1.JobSpec{Suspend: ptr.To(true)}}
	ctx := t.Context()
	objects := []client.Object{group, web, db, running, waiting}
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(objects...).Build()
	r := &Reconciler{Client: c}
	run := func(updates ...client.Object) {
		t.Helper()
		for _, obj := range updates {
			if err := c.Update(ctx, obj); err != nil {
				t.Fatal(err)
			}
		}
		for range 6 {
			if _, err := r.Reconcile(ctx, ctrl.Request{NamespacedName: client.ObjectKeyFromObject(group)}); err != nil {
				t.Fatal(err)
			}
		}
		for _, obj := range objects {
			if err := c.Get(ctx, client.ObjectKeyFromObject(obj), obj); err != nil {
				t.Fatal(err)
			}
		}
	}
	run()
	running.Spec.Parallelism = ptr.To[int32](2)
	web.Annotations[desiredReplicasAnnotation] = "2"
	run(running, web)
	if *web.Spec.Replicas != 1 || *db.Spec.Replicas != 1 || *running.Spec.Suspend || !*waiting.Spec.Suspend ||
		group.Status.Scheduling.Resources.Allocated.Pods().Value() != 4 || group.Status.Scheduling.Resources.Pending.Pods().Value() != 2 {
		t.Fatalf("overcommit must only block new work and expansion: %+v", group.Status.Scheduling)
	}
	web.Annotations[desiredReplicasAnnotation] = "0"
	run(web)
	if *web.Spec.Replicas != 0 || *db.Spec.Replicas != 1 || !*waiting.Spec.Suspend {
		t.Fatalf("explicit scale-down: %+v", group.Status.Scheduling)
	}
	running.Spec.Parallelism = ptr.To[int32](1)
	run(running)
	if *waiting.Spec.Suspend || *db.Spec.Replicas != 1 || group.Status.Scheduling.Resources.Allocated.Pods().Value() != 3 {
		t.Fatalf("waiting job did not take the free slot: %+v", group.Status.Scheduling)
	}
}

func TestMissingMetricsAllowScaleDownAndDeferAdmission(t *testing.T) {
	scheme := runtime.NewScheme()
	for _, add := range []func(*runtime.Scheme) error{clientgoscheme.AddToScheme, api.AddToScheme} {
		if err := add(scheme); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []corev1.ResourceName{corev1.ResourceCPU, corev1.ResourceMemory} {
		t.Run(string(name), func(t *testing.T) {
			group := &api.AppGroup{ObjectMeta: metav1.ObjectMeta{Name: "render", Labels: map[string]string{api.NamespaceLabel: "default", api.ResourceTypeLabel: "batch"}}}
			group.Spec.Scheduling = &api.SchedulingSpec{}
			group.Spec.Scheduling.ResourceLimits = api.ResourceLimits{CoveredResources: []corev1.ResourceName{name}, Resources: corev1.ResourceList{name: resource.MustParse("2")}}
			meta := func(id string) metav1.ObjectMeta {
				return metav1.ObjectMeta{Name: id, Namespace: "default", UID: types.UID(id), Annotations: map[string]string{api.GroupNameKey: group.GroupName()}}
			}
			template := corev1.PodTemplateSpec{Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "worker", Resources: corev1.ResourceRequirements{Limits: corev1.ResourceList{name: resource.MustParse("1")}}}}}}
			web := &appsv1.Deployment{ObjectMeta: meta("web"), Spec: appsv1.DeploymentSpec{Replicas: ptr.To[int32](2), Template: template}}
			web.Annotations[desiredReplicasAnnotation] = "1"
			pod := &corev1.Pod{ObjectMeta: meta("web-1"), Status: corev1.PodStatus{Phase: corev1.PodRunning}}
			job := &batchv1.Job{ObjectMeta: meta("task"), Spec: batchv1.JobSpec{Suspend: ptr.To(true), Template: template}}
			c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(group, web, pod, job).Build()
			r := &Reconciler{Client: c}
			for _, scenario := range []string{"unavailable", "missing", "high", "normal"} {
				r.podUsage = func(context.Context, string) (map[string]corev1.ResourceList, error) {
					switch scenario {
					case "unavailable":
						return nil, errors.New("metrics unavailable")
					case "missing":
						return map[string]corev1.ResourceList{}, nil
					case "high":
						return map[string]corev1.ResourceList{pod.Name: {name: resource.MustParse("1500m")}}, nil
					}
					return map[string]corev1.ResourceList{pod.Name: {name: resource.MustParse("1")}}, nil
				}
				for range 6 {
					if _, err := r.Reconcile(t.Context(), ctrl.Request{NamespacedName: client.ObjectKeyFromObject(group)}); err != nil {
						t.Fatal(err)
					}
				}
				for _, obj := range []client.Object{web, job, group} {
					if err := c.Get(t.Context(), client.ObjectKeyFromObject(obj), obj); err != nil {
						t.Fatal(err)
					}
				}
				if scenario == "high" {
					usage := group.Status.Scheduling.Resources
					left, allocated := usage.Remaining[name], usage.Allocated[name]
					require.Zero(t, left.Cmp(resource.MustParse("500m")))
					require.Zero(t, allocated.Cmp(resource.MustParse("1")))
				}
				if *web.Spec.Replicas != 1 || *job.Spec.Suspend != (scenario != "normal") {
					t.Fatalf("metrics=%s, replicas=%d suspended=%v status=%+v", scenario, *web.Spec.Replicas, *job.Spec.Suspend, group.Status.Scheduling)
				}
			}
		})
	}
}

func TestStaleAdmissionCannotClearNewIntent(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	job := &batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: "worker", Namespace: "default", Annotations: map[string]string{desiredSuspendAnnotation: "false"}}}
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(job).Build()
	ctx := t.Context()
	stale := job.DeepCopy()
	if err := c.Get(ctx, client.ObjectKeyFromObject(job), stale); err != nil {
		t.Fatal(err)
	}
	newer := stale.DeepCopy()
	newer.Annotations[desiredSuspendAnnotation] = "true"
	if err := c.Update(ctx, newer); err != nil {
		t.Fatal(err)
	}
	if err := (&Reconciler{Client: c}).clearDesiredAnnotation(ctx, stale, desiredSuspendAnnotation); !apierrors.IsConflict(err) {
		t.Fatalf("expected optimistic lock conflict, got %v", err)
	}
}

func TestDisabledInstallKeepsQueuedTargetsUntilResumed(t *testing.T) {
	ctx := t.Context()
	scheme := runtime.NewScheme()
	require.NoError(t, clientgoscheme.AddToScheme(scheme))
	require.NoError(t, api.AddToScheme(scheme))
	group := (&api.AppGroup{ObjectMeta: metav1.ObjectMeta{Namespace: "tenant", Name: "suite"}, Spec: api.AppGroupSpec{
		Install:    &api.InstallSpec{Type: api.ZPK},
		Scheduling: &api.SchedulingSpec{ResourceLimits: api.ResourceLimits{CoveredResources: []corev1.ResourceName{pods}, Resources: corev1.ResourceList{pods: resource.MustParse("1")}}},
	}}).ClusterCopy()
	meta := func(name, key, value string) metav1.ObjectMeta {
		return metav1.ObjectMeta{Name: name, Namespace: "tenant", UID: types.UID(name), Annotations: map[string]string{api.GroupNameKey: "tenant.suite", key: value}}
	}
	web := &appsv1.Deployment{ObjectMeta: meta("web", desiredReplicasAnnotation, "3"), Spec: appsv1.DeploymentSpec{Replicas: ptr.To[int32](0)}}
	db := &appsv1.StatefulSet{ObjectMeta: meta("db", desiredReplicasAnnotation, "1"), Spec: appsv1.StatefulSetSpec{Replicas: ptr.To[int32](0)}}
	task := &batchv1.Job{ObjectMeta: meta("task", desiredSuspendAnnotation, "false"), Spec: batchv1.JobSpec{Suspend: ptr.To(true)}}
	paused := &batchv1.Job{ObjectMeta: meta("paused", desiredSuspendAnnotation, "true"), Spec: batchv1.JobSpec{Suspend: ptr.To(true)}}
	objects := []client.Object{web, db, task, paused}
	store := fake.NewClientBuilder().WithScheme(scheme).WithObjects(group).WithObjects(objects...).Build()
	r := &Reconciler{Client: store}
	key := client.ObjectKeyFromObject(group)
	syncGroup := func() {
		t.Helper()
		for range 7 {
			_, err := r.Reconcile(ctx, ctrl.Request{NamespacedName: key})
			require.NoError(t, err)
		}
		require.NoError(t, store.Get(ctx, key, group))
		for _, obj := range objects {
			require.NoError(t, store.Get(ctx, client.ObjectKeyFromObject(obj), obj))
		}
	}
	syncGroup()
	require.EqualValues(t, 1, *web.Spec.Replicas)
	require.Zero(t, *db.Spec.Replicas)
	require.True(t, *task.Spec.Suspend)
	for _, obj := range objects {
		annotations := obj.GetAnnotations()
		annotations[addon.ResumeAnnotation] = `{"0":1}`
		obj.SetAnnotations(annotations)
		require.NoError(t, store.Update(ctx, obj))
	}
	group.Spec.Scheduling.ResourceLimits.Resources[pods] = resource.MustParse("5")
	require.NoError(t, store.Update(ctx, group))
	syncGroup()
	require.Zero(t, *web.Spec.Replicas)
	require.Zero(t, *db.Spec.Replicas)
	require.True(t, *task.Spec.Suspend)
	for _, item := range group.Status.Scheduling.Items {
		require.Equal(t, "Suspended", item.Phase)
		require.Zero(t, item.AdmittedReplicas)
	}
	group.Spec.Scheduling.ResourceLimits.Resources[pods] = resource.MustParse("2")
	require.NoError(t, store.Update(ctx, group))
	for _, obj := range objects {
		delete(obj.GetAnnotations(), addon.ResumeAnnotation)
		require.NoError(t, store.Update(ctx, obj))
	}
	syncGroup()
	require.EqualValues(t, 2, *web.Spec.Replicas)
	require.Zero(t, *db.Spec.Replicas)
	require.True(t, *task.Spec.Suspend)
	group.Spec.Scheduling.ResourceLimits.Resources[pods] = resource.MustParse("5")
	require.NoError(t, store.Update(ctx, group))
	syncGroup()
	require.EqualValues(t, 3, *web.Spec.Replicas)
	require.EqualValues(t, 1, *db.Spec.Replicas)
	require.False(t, *task.Spec.Suspend)
	require.True(t, *paused.Spec.Suspend)
}

func TestRemoveInstallSchedulingRestoresLimitedReplicas(t *testing.T) {
	ctx := t.Context()
	scheme := runtime.NewScheme()
	require.NoError(t, clientgoscheme.AddToScheme(scheme))
	require.NoError(t, api.AddToScheme(scheme))
	group := (&api.AppGroup{ObjectMeta: metav1.ObjectMeta{Name: "suite", Namespace: "default"}, Spec: api.AppGroupSpec{
		Install: &api.InstallSpec{Type: api.HELM}, Scheduling: &api.SchedulingSpec{ResourceLimits: api.ResourceLimits{CoveredResources: []corev1.ResourceName{pods}, Resources: corev1.ResourceList{pods: resource.MustParse("1")}}},
	}}).ClusterCopy()
	web := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: "default", UID: "web", Annotations: map[string]string{api.GroupNameKey: "suite", desiredReplicasAnnotation: "3"}}, Spec: appsv1.DeploymentSpec{Replicas: ptr.To[int32](0)}}
	r := &Reconciler{Client: fake.NewClientBuilder().WithScheme(scheme).WithObjects(group, web).Build()}
	syncGroup := func() {
		key := client.ObjectKeyFromObject(group)
		for range 7 {
			_, err := r.Reconcile(ctx, ctrl.Request{NamespacedName: key})
			require.NoError(t, err)
		}
		require.NoError(t, r.Get(ctx, key, group))
		require.NoError(t, r.Get(ctx, client.ObjectKeyFromObject(web), web))
	}
	syncGroup()
	require.EqualValues(t, 1, *web.Spec.Replicas)
	require.Empty(t, web.Annotations[desiredReplicasAnnotation])
	require.NoError(t, r.Get(ctx, client.ObjectKeyFromObject(group), &api.Workload{}))
	group.Spec.Scheduling = nil
	require.NoError(t, r.Update(ctx, group))
	syncGroup()
	require.EqualValues(t, 3, *web.Spec.Replicas)
	require.True(t, apierrors.IsNotFound(r.Get(ctx, client.ObjectKeyFromObject(group), &api.Workload{})))
	require.Len(t, group.Status.Scheduling.Items, 1)
	require.EqualValues(t, 3, group.Status.Scheduling.Items[0].AdmittedReplicas)
	require.Equal(t, "Admitted", group.Status.Scheduling.Items[0].Phase)
}

func TestPriorityUsageBeforeOrdinaryReplicas(t *testing.T) {
	first := quotaDeployment("first", 0)
	first.CreationTimestamp = metav1.Unix(1, 0)
	first.Annotations[desiredReplicasAnnotation] = "6"
	first.Spec.Template.Spec.Containers[0].Resources.Limits = nil
	first.Spec.Template.Spec.Resources = &corev1.ResourceRequirements{Limits: corev1.ResourceList{
		"cpu": resource.MustParse("1"), "memory": resource.MustParse("2Gi"),
	}}
	ds := &appsv1.DaemonSet{ObjectMeta: quotaObjectMeta("agent"), Spec: appsv1.DaemonSetSpec{Template: *first.Spec.Template.DeepCopy()}}
	ds.CreationTimestamp = metav1.Unix(2, 0)
	unlimited := quotaDeployment("unlimited", 0)
	unlimited.CreationTimestamp = metav1.Unix(3, 0)
	unlimited.Annotations[desiredReplicasAnnotation] = "2"
	unlimited.Spec.Template.Spec.Containers[0].Resources = corev1.ResourceRequirements{Requests: corev1.ResourceList{"cpu": resource.MustParse("50m")}}
	unlimited.Spec.Template.Annotations[rootfsSizeAnnotation] = "1Gi"
	node := func(name string) *corev1.Node {
		return &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: name}, Status: corev1.NodeStatus{Conditions: []corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionTrue}}}}
	}
	g, c, run := quotaFixture(t, pods, "10", first, ds, unlimited, node("a"), node("b"), node("c"))
	g.Spec.Scheduling.QueueingStrategy = "StrictFIFO"
	g.Spec.Scheduling.ResourceLimits = api.ResourceLimits{
		CoveredResources: []corev1.ResourceName{pods, "cpu", "memory"},
		Resources:        corev1.ResourceList{pods: resource.MustParse("10"), "cpu": resource.MustParse("10"), "memory": resource.MustParse("20Gi")},
	}
	require.NoError(t, c.Update(t.Context(), g))
	run()
	require.EqualValues(t, 5, *first.Spec.Replicas)
	require.EqualValues(t, 2, *unlimited.Spec.Replicas)
	usage := g.Status.Scheduling.Resources
	require.EqualValues(t, 10, usage.Allocated.Pods().Value())
	require.EqualValues(t, 8, usage.Allocated.Cpu().Value())
	require.Zero(t, usage.Allocated.Memory().Cmp(resource.MustParse("16Gi")))
	require.Zero(t, usage.Allocated.StorageEphemeral().Sign())
	require.EqualValues(t, 1, usage.Pending.Pods().Value())
	require.Zero(t, usage.Remaining.Pods().Sign())
	require.EqualValues(t, 2, usage.Remaining.Cpu().Value())
	require.Zero(t, usage.Remaining.Memory().Cmp(resource.MustParse("4Gi")))
	require.Empty(t, unlimited.Spec.Template.Spec.Containers[0].Resources.Limits)
	// 主动缩容释放两个名额，原来的申请自动补足。
	unlimited.Annotations[desiredReplicasAnnotation] = "0"
	require.NoError(t, c.Update(t.Context(), unlimited))
	run()
	require.Zero(t, *unlimited.Spec.Replicas)
	require.EqualValues(t, 6, *first.Spec.Replicas)
}

func TestCountOnlyJobRespectsPauseAndIgnoresMetrics(t *testing.T) {
	waiting := &batchv1.Job{ObjectMeta: quotaObjectMeta("waiting"), Spec: batchv1.JobSpec{
		Suspend: ptr.To(true), Parallelism: ptr.To[int32](2),
		Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "main"}}}},
	}}
	waiting.Annotations[desiredSuspendAnnotation] = "false"
	// 直接创建的历史任务没有期望状态注解，手动挂起也必须保留。
	paused := waiting.DeepCopy()
	paused.ObjectMeta = quotaObjectMeta("paused")
	stopped := waiting.DeepCopy()
	stopped.ObjectMeta = quotaObjectMeta("stopped")
	stopped.Annotations[addon.ResumeAnnotation] = "saved"
	pod := &corev1.Pod{ObjectMeta: quotaObjectMeta("running"), Spec: waiting.Spec.Template.Spec, Status: corev1.PodStatus{Phase: corev1.PodRunning}}
	pod.OwnerReferences = []metav1.OwnerReference{{Kind: "Job", Name: waiting.Name, UID: waiting.UID, Controller: ptr.To(true)}}
	pod.Annotations[rootfsSizeAnnotation] = "1Gi"
	g, c, _ := quotaFixture(t, "memory", "1Gi", waiting, paused, stopped, pod)
	r := &Reconciler{Client: c, podUsage: func(context.Context, string) (map[string]corev1.ResourceList, error) {
		t.Fatal("count-only Pods must not require metrics")
		return nil, nil
	}}
	for range 6 {
		_, err := r.Reconcile(t.Context(), ctrl.Request{NamespacedName: client.ObjectKeyFromObject(g)})
		require.NoError(t, err)
	}
	for _, obj := range []client.Object{waiting, paused, stopped, g} {
		require.NoError(t, c.Get(t.Context(), client.ObjectKeyFromObject(obj), obj))
	}
	require.False(t, *waiting.Spec.Suspend)
	require.True(t, *paused.Spec.Suspend)
	require.True(t, *stopped.Spec.Suspend)
	require.EqualValues(t, 2, g.Status.Scheduling.Resources.Allocated.Pods().Value())
	require.Zero(t, g.Status.Scheduling.Resources.Allocated.StorageEphemeral().Sign())
	require.Zero(t, g.Status.Scheduling.Resources.Remaining.Memory().Cmp(resource.MustParse("1Gi")))
}

func TestDaemonSetAccountsBeforeQueue(t *testing.T) {
	ctx := t.Context()
	scheme := runtime.NewScheme()
	require.NoError(t, clientgoscheme.AddToScheme(scheme))
	require.NoError(t, api.AddToScheme(scheme))
	group := (&api.AppGroup{ObjectMeta: metav1.ObjectMeta{Name: "suite", Namespace: "team"}, Spec: api.AppGroupSpec{
		Install:    &api.InstallSpec{Type: api.ZPK},
		Scheduling: &api.SchedulingSpec{QueueingStrategy: "StrictFIFO", ResourceLimits: api.ResourceLimits{CoveredResources: []corev1.ResourceName{pods}, Resources: corev1.ResourceList{pods: resource.MustParse("1")}}},
	}}).ClusterCopy()
	node := func(name string) *corev1.Node {
		return &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: name}, Status: corev1.NodeStatus{Conditions: []corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionTrue}}}}
	}
	meta := func(name string) metav1.ObjectMeta {
		return metav1.ObjectMeta{Name: name, Namespace: "team", UID: types.UID(name), Annotations: map[string]string{api.GroupNameKey: "team.suite"}}
	}
	ds := &appsv1.DaemonSet{ObjectMeta: meta("agent")}
	job := &batchv1.Job{ObjectMeta: meta("job"), Spec: batchv1.JobSpec{Parallelism: ptr.To[int32](2), Suspend: ptr.To(true)}}
	job.CreationTimestamp = metav1.Unix(1, 0)
	ds.CreationTimestamp = metav1.Unix(2, 0)
	store := fake.NewClientBuilder().WithScheme(scheme).WithObjects(group, ds, job, node("a"), node("b")).Build()
	r := &Reconciler{Client: store}
	check := func(want []string) {
		t.Helper()
		key := client.ObjectKeyFromObject(group)
		for range 5 {
			_, err := r.Reconcile(ctx, ctrl.Request{NamespacedName: key})
			require.NoError(t, err)
		}
		require.NoError(t, store.Get(ctx, key, group))
		for _, item := range group.Status.Scheduling.Items {
			if item.Kind == "DaemonSet" {
				require.Equal(t, want, item.AdmittedNodes)
				require.EqualValues(t, len(want), item.AdmittedReplicas)
				require.Equal(t, "Admitted", item.Phase)
				require.EqualValues(t, len(want), group.Status.Scheduling.Resources.Allocated.Pods().Value())
				return
			}
		}
		t.Fatal("DaemonSet not collected")
	}
	check([]string{"a", "b"})
	require.Equal(t, "Queued", group.Status.Scheduling.Items[0].Phase)
	require.EqualValues(t, -1, group.Status.Scheduling.Resources.Remaining.Pods().Value())
	require.NoError(t, store.Delete(ctx, job))
	check([]string{"a", "b"})
	pod := &corev1.Pod{ObjectMeta: meta("agent-a"), Spec: corev1.PodSpec{NodeName: "a"}, Status: corev1.PodStatus{Phase: corev1.PodRunning}}
	pod.OwnerReferences = []metav1.OwnerReference{{Kind: "DaemonSet", Name: ds.Name, UID: ds.UID, Controller: ptr.To(true)}}
	require.NoError(t, store.Create(ctx, pod))
	a := node("a")
	require.NoError(t, store.Get(ctx, client.ObjectKeyFromObject(a), a))
	a.Spec.Unschedulable = true
	require.NoError(t, store.Update(ctx, a))
	check([]string{"a", "b"})
	require.NoError(t, store.Delete(ctx, pod))
	check([]string{"b"})
	a.Spec.Unschedulable = false
	require.NoError(t, store.Update(ctx, a))
	check([]string{"a", "b"})
	group.Spec.Scheduling.ResourceLimits.Resources[pods] = resource.MustParse("2")
	require.NoError(t, store.Update(ctx, group))
	check([]string{"a", "b"})
	// 下调组配额也不收回 DaemonSet 的节点。
	group.Spec.Scheduling.ResourceLimits.Resources[pods] = resource.MustParse("1")
	require.NoError(t, store.Update(ctx, group))
	check([]string{"a", "b"})
	require.Equal(t, "OverQuota", group.Status.Scheduling.Phase)
}

func TestNewBandwidthLimitRechecksWaitingReplicas(t *testing.T) {
	ctx := t.Context()
	scheme := runtime.NewScheme()
	require.NoError(t, clientgoscheme.AddToScheme(scheme))
	require.NoError(t, api.AddToScheme(scheme))
	group := (&api.AppGroup{ObjectMeta: metav1.ObjectMeta{Namespace: "team", Name: "suite"}, Spec: api.AppGroupSpec{
		Install: &api.InstallSpec{Type: api.HELM},
		Scheduling: &api.SchedulingSpec{QueueingStrategy: "StrictFIFO", ResourceLimits: api.ResourceLimits{
			CoveredResources: []corev1.ResourceName{pods}, Resources: corev1.ResourceList{pods: resource.MustParse("1")},
		}},
	}}).ClusterCopy()
	web := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: "team", UID: "web",
		Annotations: map[string]string{api.GroupNameKey: "team.suite", desiredReplicasAnnotation: "2"}, CreationTimestamp: metav1.Unix(1, 0)},
		Spec: appsv1.DeploymentSpec{Replicas: ptr.To[int32](1)}}
	job := &batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: "work", Namespace: "team", UID: "work",
		Annotations: map[string]string{api.GroupNameKey: "team.suite"}, CreationTimestamp: metav1.Unix(2, 0)},
		Spec: batchv1.JobSpec{Suspend: ptr.To(true)}}
	job.Spec.Template.Annotations = map[string]string{"kubernetes.io/egress-bandwidth": "1M"}
	store := fake.NewClientBuilder().WithScheme(scheme).WithObjects(group, web, job).Build()
	r := &Reconciler{Client: store}
	check := func(count int32, suspended bool) {
		t.Helper()
		for range 6 {
			_, err := r.Reconcile(ctx, ctrl.Request{NamespacedName: client.ObjectKeyFromObject(group)})
			require.NoError(t, err)
		}
		for _, obj := range []client.Object{group, web, job} {
			require.NoError(t, store.Get(ctx, client.ObjectKeyFromObject(obj), obj))
		}
		require.Equal(t, count, *web.Spec.Replicas)
		require.Equal(t, count, group.Status.Scheduling.Items[0].AdmittedReplicas)
		require.Equal(t, suspended, *job.Spec.Suspend)
	}
	check(1, true)
	// 即使名额已经释放，缺少新要求的上行带宽也不能扩容。已有副本保留。
	group.Spec.Scheduling.ResourceLimits = api.ResourceLimits{
		CoveredResources: []corev1.ResourceName{"egress-bandwidth"}, Resources: corev1.ResourceList{"egress-bandwidth": resource.MustParse("2M")},
	}
	require.NoError(t, store.Update(ctx, group))
	check(1, true)
	group.Spec.Scheduling.QueueingStrategy = "BestEffortFIFO"
	require.NoError(t, store.Update(ctx, group))
	check(1, false)
	remaining := group.Status.Scheduling.Resources.Remaining["egress-bandwidth"]
	require.Zero(t, remaining.Cmp(resource.MustParse("1M")))
	web.Spec.Template.Annotations = map[string]string{"kubernetes.io/egress-bandwidth": "500k"}
	require.NoError(t, store.Update(ctx, web))
	check(2, false)
	remaining = group.Status.Scheduling.Resources.Remaining["egress-bandwidth"]
	require.True(t, remaining.IsZero())
}

func TestHelmReleaseSharesGroupQuota(t *testing.T) {
	ctx := t.Context()
	scheme := runtime.NewScheme()
	require.NoError(t, clientgoscheme.AddToScheme(scheme))
	require.NoError(t, api.AddToScheme(scheme))
	group := (&api.AppGroup{ObjectMeta: metav1.ObjectMeta{Namespace: "team", Name: "suite"}, Spec: api.AppGroupSpec{
		Scheduling: &api.SchedulingSpec{ResourceLimits: api.ResourceLimits{
			CoveredResources: []corev1.ResourceName{pods}, Resources: corev1.ResourceList{pods: resource.MustParse("1")},
		}},
	}}).ClusterCopy()
	meta := func(name string) metav1.ObjectMeta {
		return metav1.ObjectMeta{Namespace: "team", Name: name, UID: types.UID(name), Annotations: map[string]string{
			"meta.helm.sh/release-name": "suite", "meta.helm.sh/release-namespace": "team",
		}}
	}
	web := &appsv1.Deployment{ObjectMeta: meta("web"), Spec: appsv1.DeploymentSpec{Replicas: ptr.To[int32](1)}}
	task := &batchv1.Job{ObjectMeta: meta("task"), Spec: batchv1.JobSpec{Suspend: ptr.To(true)}}
	task.Annotations[desiredSuspendAnnotation] = "false"
	install := &batchv1.Job{ObjectMeta: meta("install")}
	install.Annotations[api.SkipAppGroupScheduling] = "true"
	pod := &corev1.Pod{ObjectMeta: meta("install-pod")}
	pod.Annotations[api.SkipAppGroupScheduling] = "true"
	foreign := &appsv1.StatefulSet{ObjectMeta: meta("foreign")}
	foreign.Annotations["meta.helm.sh/release-namespace"] = "other"
	explicit := &appsv1.StatefulSet{ObjectMeta: meta("explicit")}
	explicit.Annotations[api.GroupNameKey] = "different"
	paused := &batchv1.Job{ObjectMeta: meta("paused"), Spec: batchv1.JobSpec{Suspend: ptr.To(true)}}
	cron := &batchv1.CronJob{ObjectMeta: meta("cron")}
	store := fake.NewClientBuilder().WithScheme(scheme).WithObjects(group, web, task, install, pod, foreign, explicit, paused, cron).Build()
	r := &Reconciler{Client: store}
	check := func(waiting bool) {
		t.Helper()
		for range 6 {
			_, err := r.Reconcile(ctx, ctrl.Request{NamespacedName: client.ObjectKeyFromObject(group)})
			require.NoError(t, err)
		}
		for _, obj := range []client.Object{group, task, paused} {
			require.NoError(t, store.Get(ctx, client.ObjectKeyFromObject(obj), obj))
		}
		require.Equal(t, waiting, *task.Spec.Suspend)
		require.True(t, *paused.Spec.Suspend)
		var names []string
		for _, item := range group.Status.Scheduling.Items {
			names = append(names, item.Name)
		}
		require.ElementsMatch(t, []string{"web", "task", "paused", "cron"}, names)
	}
	check(true)
	require.EqualValues(t, 1, group.Status.Scheduling.Resources.Allocated.Pods().Value())
	group.Spec.Scheduling.ResourceLimits.Resources[pods] = resource.MustParse("2")
	require.NoError(t, store.Update(ctx, group))
	check(false)
	require.EqualValues(t, 2, group.Status.Scheduling.Resources.Allocated.Pods().Value())
}

func TestTemplateOnlyGroupReservesDuringScaleDown(t *testing.T) {
	ctx := t.Context()
	scheme := runtime.NewScheme()
	require.NoError(t, clientgoscheme.AddToScheme(scheme))
	require.NoError(t, api.AddToScheme(scheme))
	meta := func(name string) metav1.ObjectMeta {
		return metav1.ObjectMeta{Namespace: "team", Name: name, UID: types.UID(name)}
	}
	group := (&api.AppGroup{ObjectMeta: meta("suite"), Spec: api.AppGroupSpec{Scheduling: &api.SchedulingSpec{ResourceLimits: api.ResourceLimits{
		CoveredResources: []corev1.ResourceName{"nvidia.com/gpu"}, Resources: corev1.ResourceList{"nvidia.com/gpu": resource.MustParse("2")},
	}}}}).ClusterCopy()
	template := corev1.PodTemplateSpec{ObjectMeta: metav1.ObjectMeta{Annotations: map[string]string{api.GroupNameKey: "team.suite"}}, Spec: corev1.PodSpec{
		Containers: []corev1.Container{{Name: "main", Resources: corev1.ResourceRequirements{Limits: corev1.ResourceList{"nvidia.com/gpu": resource.MustParse("1")}}}},
	}}
	web := &appsv1.Deployment{ObjectMeta: meta("web"), Spec: appsv1.DeploymentSpec{Replicas: ptr.To[int32](2), Template: template}}
	job := &batchv1.Job{ObjectMeta: meta("worker"), Spec: batchv1.JobSpec{Template: template, Suspend: ptr.To(true)}}
	job.Annotations = map[string]string{desiredSuspendAnnotation: "false"}
	pod := func(name string) *corev1.Pod {
		p := &corev1.Pod{ObjectMeta: meta(name), Spec: template.Spec, Status: corev1.PodStatus{Phase: corev1.PodRunning}}
		p.Annotations = template.Annotations
		p.OwnerReferences = []metav1.OwnerReference{{Name: "rs", Kind: "ReplicaSet", UID: "rs", Controller: ptr.To(true)}}
		return p
	}
	first, second := pod("web-1"), pod("web-2")
	rs := &appsv1.ReplicaSet{ObjectMeta: meta("rs")}
	rs.OwnerReferences = []metav1.OwnerReference{{Name: web.Name, Kind: "Deployment", UID: web.UID, Controller: ptr.To(true)}}
	store := fake.NewClientBuilder().WithScheme(scheme).WithObjects(group, web, rs, job, first, second).Build()
	r := &Reconciler{Client: store}
	check := func(wait bool) {
		t.Helper()
		for range 6 {
			_, err := r.Reconcile(ctx, ctrl.Request{NamespacedName: client.ObjectKeyFromObject(group)})
			require.NoError(t, err)
		}
		for _, obj := range []client.Object{group, web, job} {
			require.NoError(t, store.Get(ctx, client.ObjectKeyFromObject(obj), obj))
		}
		require.Equal(t, wait, *job.Spec.Suspend)
		remaining := group.Status.Scheduling.Resources.Remaining["nvidia.com/gpu"]
		require.True(t, remaining.IsZero())
	}
	check(true)
	require.EqualValues(t, 2, group.Status.Scheduling.Resources.Allocated.Pods().Value())
	web.Annotations = map[string]string{desiredReplicasAnnotation: "1"}
	require.NoError(t, store.Update(ctx, web))
	check(true)
	require.EqualValues(t, 1, *web.Spec.Replicas)
	require.NoError(t, store.Delete(ctx, second))
	check(false)
	require.EqualValues(t, 2, group.Status.Scheduling.Resources.Allocated.Pods().Value())
	// 第一份任务已拿到名额但还没有 Pod，不能抵消尚未退出的服务副本。
	waiting := job.DeepCopy()
	waiting.ObjectMeta = meta("waiting")
	waiting.Annotations = map[string]string{desiredSuspendAnnotation: "false"}
	waiting.Spec.Suspend = ptr.To(true)
	require.NoError(t, store.Create(ctx, waiting))
	web.Annotations = map[string]string{desiredReplicasAnnotation: "0"}
	require.NoError(t, store.Update(ctx, web))
	check(false)
	require.NoError(t, store.Get(ctx, client.ObjectKeyFromObject(waiting), waiting))
	require.True(t, *waiting.Spec.Suspend)
	require.NoError(t, store.Delete(ctx, first))
	check(false)
	require.NoError(t, store.Get(ctx, client.ObjectKeyFromObject(waiting), waiting))
	require.False(t, *waiting.Spec.Suspend)
}

func TestSharedDiskAdmissionAndPending(t *testing.T) {
	ctx := t.Context()
	scheme := runtime.NewScheme()
	require.NoError(t, clientgoscheme.AddToScheme(scheme))
	require.NoError(t, api.AddToScheme(scheme))
	const disk = corev1.ResourceEphemeralStorage
	group := (&api.AppGroup{ObjectMeta: metav1.ObjectMeta{Name: "render", Namespace: "team"}, Spec: api.AppGroupSpec{
		Scheduling: &api.SchedulingSpec{QueueingStrategy: "BestEffortFIFO", ResourceLimits: api.ResourceLimits{
			CoveredResources: []corev1.ResourceName{disk}, Resources: corev1.ResourceList{disk: resource.MustParse("5Gi")},
		}},
	}}).ClusterCopy()
	job := func(name, size string, suspend bool) *batchv1.Job {
		return &batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: name, UID: types.UID(name), Namespace: "team",
			Annotations: map[string]string{api.GroupNameKey: "team.render", desiredSuspendAnnotation: "false"}},
			Spec: batchv1.JobSpec{Suspend: ptr.To(suspend), Parallelism: ptr.To[int32](2), Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Annotations: map[string]string{rootfsSizeAnnotation: size, rootfsVolumeAnnotation: "shared"}},
			}}}
	}
	base, large, next, small := job("a", "2Gi", false), job("b", "12Gi", true), job("c", "9Gi", true), job("d", "4Gi", true)
	store := fake.NewClientBuilder().WithScheme(scheme).WithObjects(group, base, large, next, small).Build()
	r := &Reconciler{Client: store}
	run := func(allocated, left, pending string) {
		t.Helper()
		for range 6 {
			_, err := r.Reconcile(ctx, ctrl.Request{NamespacedName: client.ObjectKeyFromObject(group)})
			require.NoError(t, err)
		}
		for _, obj := range []client.Object{group, large, next, small} {
			require.NoError(t, store.Get(ctx, client.ObjectKeyFromObject(obj), obj))
		}
		usage := group.Status.Scheduling.Resources
		require.Zero(t, usage.Allocated.StorageEphemeral().Cmp(resource.MustParse(allocated)))
		require.Zero(t, usage.Remaining.StorageEphemeral().Cmp(resource.MustParse(left)))
		require.Zero(t, usage.Pending.StorageEphemeral().Cmp(resource.MustParse(pending)))
	}
	// 两次超额申请不能污染后续申请，两个排队任务共用一个卷。
	run("4Gi", "1Gi", "8Gi")
	require.True(t, *large.Spec.Suspend)
	require.True(t, *next.Spec.Suspend)
	require.False(t, *small.Spec.Suspend)
	group.Spec.Scheduling.ResourceLimits.Resources[disk] = resource.MustParse("12Gi")
	require.NoError(t, store.Update(ctx, group))
	run("12Gi", "0", "0")
	require.False(t, *large.Spec.Suspend)
	require.False(t, *next.Spec.Suspend)
	// 组内仅活跃 Pod 使用的其他卷也参与统计。
	live := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "other", Namespace: "team", Annotations: map[string]string{
		api.GroupNameKey: "team.render", rootfsSizeAnnotation: "3Gi", rootfsVolumeAnnotation: "other",
	}}}
	require.NoError(t, store.Create(ctx, live))
	run("15Gi", "-3Gi", "0")
	require.False(t, group.Status.Scheduling.Ready)
	require.Equal(t, "OverQuota", group.Status.Scheduling.Phase)
}
