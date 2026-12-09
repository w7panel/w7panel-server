package webhook

import (
	"bytes"
	"context"
	"encoding/json"
	"testing"

	api "github.com/w7panel/w7panel/k8s/pkg/apis/appgroup/v1alpha1"
	jobgroupapi "github.com/w7panel/w7panel/k8s/pkg/apis/jobgroup/v1alpha1"
	admissionv1 "k8s.io/api/admission/v1"
	appsv1 "k8s.io/api/apps/v1"
	autoscalingv1 "k8s.io/api/autoscaling/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"
)

func TestGroupedDeploymentStartsAtZero(t *testing.T) {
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
		ResourceLimits: api.ResourceLimits{CoveredResources: []corev1.ResourceName{"pods"}, Resources: corev1.ResourceList{"pods": resource.MustParse("2")}},
	}}
	replicas := int32(3)
	deployment := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "app", Namespace: "default", Annotations: map[string]string{api.Annotation: "batch"}}, Spec: appsv1.DeploymentSpec{
		Replicas: &replicas,
		Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "main", Image: "busybox"}}}},
	}}
	raw, err := json.Marshal(deployment)
	if err != nil {
		t.Fatal(err)
	}
	mutator := NewResourceMutator(fake.NewClientBuilder().WithScheme(scheme).WithObjects(group).Build(), nil)
	response := mutator.handleGroupedApp(context.Background(), admission.Request{AdmissionRequest: admissionv1.AdmissionRequest{
		Namespace: "default", Operation: admissionv1.Create, Kind: metav1.GroupVersionKind{Kind: "Deployment"}, Object: runtime.RawExtension{Raw: raw},
	}}, group)
	if !response.Allowed {
		t.Fatalf("grouped Deployment was rejected: %s", response.Result.Message)
	}
	patches, err := json.Marshal(response.Patches)
	if err != nil {
		t.Fatal(err)
	}
	if !json.Valid(patches) || !containsPatch(patches, "/spec/replicas", "0") || !containsPatch(patches, "desired-replicas", "3") {
		t.Fatalf("Deployment did not retain desired replicas while starting at zero: %s", patches)
	}
	zero := int32(0)
	deployment.Spec.Replicas = &zero
	deployment.Annotations[desiredReplicasAnnotation] = "3"
	raw, err = json.Marshal(deployment)
	if err != nil {
		t.Fatal(err)
	}
	response = mutator.handleGroupedApp(context.Background(), admission.Request{AdmissionRequest: admissionv1.AdmissionRequest{
		Namespace: "default", Operation: admissionv1.Create, Kind: metav1.GroupVersionKind{Kind: "Deployment"}, Object: runtime.RawExtension{Raw: raw},
	}}, group)
	patches, err = json.Marshal(response.Patches)
	if err != nil {
		t.Fatal(err)
	}
	if !response.Allowed || bytes.Contains(patches, []byte("desired-replicas")) {
		t.Fatalf("reinvoked webhook changed the original desired replicas: %+v", response)
	}
}

func TestGroupedStatefulSetMetadataUpdateKeepsDesiredReplicas(t *testing.T) {
	zero, one := int32(0), int32(1)
	group := &api.AppGroup{ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{api.ResourceTypeLabel: "batch"}, Name: "batch"}, Spec: api.AppGroupSpec{QueueingStrategy: "BestEffortFIFO", ResourceLimits: api.ResourceLimits{CoveredResources: []corev1.ResourceName{"pods"}, Resources: corev1.ResourceList{"pods": resource.MustParse("1")}}}, Status: api.AppGroupStatus{Scheduling: &jobgroupapi.JobGroupStatus{Items: []api.AppGroupItem{{Kind: "StatefulSet", Name: "app", UID: "test-uid", AdmittedReplicas: 1}}}}}
	stateful := &appsv1.StatefulSet{ObjectMeta: metav1.ObjectMeta{Name: "app", Namespace: "default", UID: "test-uid", Annotations: map[string]string{api.Annotation: "batch", desiredReplicasAnnotation: "1"}}, Spec: appsv1.StatefulSetSpec{Replicas: &zero}}
	old, err := json.Marshal(stateful)
	if err != nil {
		t.Fatal(err)
	}
	stateful.Labels = map[string]string{"updated": "true"}
	current, err := json.Marshal(stateful)
	if err != nil {
		t.Fatal(err)
	}
	mutator := NewResourceMutator(nil, nil)
	response := mutator.handleGroupedApp(context.Background(), admission.Request{AdmissionRequest: admissionv1.AdmissionRequest{
		Operation: admissionv1.Update, Kind: metav1.GroupVersionKind{Kind: "StatefulSet"}, Object: runtime.RawExtension{Raw: current}, OldObject: runtime.RawExtension{Raw: old},
	}}, group)
	patches, err := json.Marshal(response.Patches)
	if err != nil {
		t.Fatal(err)
	}
	if !response.Allowed || !containsPatch(patches, "/spec/replicas", "1") || bytes.Contains(patches, []byte("desired-replicas")) {
		t.Fatalf("metadata update lost StatefulSet desired replicas: %+v, patches: %s", response, patches)
	}
	stateful.Spec.Replicas = &one
	old, err = json.Marshal(stateful)
	if err != nil {
		t.Fatal(err)
	}
	stateful.Spec.Replicas = &zero
	current, err = json.Marshal(stateful)
	if err != nil {
		t.Fatal(err)
	}
	response = mutator.handleGroupedApp(context.Background(), admission.Request{AdmissionRequest: admissionv1.AdmissionRequest{
		Operation: admissionv1.Update, Kind: metav1.GroupVersionKind{Kind: "StatefulSet"}, Object: runtime.RawExtension{Raw: current}, OldObject: runtime.RawExtension{Raw: old},
	}}, group)
	patches, err = json.Marshal(response.Patches)
	if err != nil {
		t.Fatal(err)
	}
	if !response.Allowed || !containsPatch(patches, "desired-replicas", "0") {
		t.Fatalf("explicit scale to zero did not update desired replicas: %+v, patches: %s", response, patches)
	}
}

func TestJobGroupCreateAddsCleanupFinalizer(t *testing.T) {
	raw := []byte(`{"apiVersion":"w7panel.com/v1alpha1","kind":"AppGroup","metadata":{"name":"batch","namespace":"default","labels":{"w7panel.com/resource-type":"batch"}},"spec":{}}`)
	mutator := NewResourceMutator(nil, nil)
	response := mutator.handleJobGroup(context.Background(), admission.Request{AdmissionRequest: admissionv1.AdmissionRequest{
		Namespace: "default", Operation: admissionv1.Create, Object: runtime.RawExtension{Raw: raw},
	}})
	if !response.Allowed {
		t.Fatalf("group creation was rejected: %s", response.Result.Message)
	}
	patches, err := json.Marshal(response.Patches)
	if err != nil {
		t.Fatal(err)
	}
	if len(response.Patches) != 1 || response.Patches[0].Path != "/metadata/finalizers" || !bytes.Contains(patches, []byte(api.Finalizer)) {
		t.Fatalf("creation must only add the cleanup finalizer: %s", patches)
	}
}

func TestLegacyJobGroupCanJoinSameAppGroup(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := api.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	group := &api.AppGroup{ObjectMeta: metav1.ObjectMeta{Name: "image-build", Namespace: "default", Labels: map[string]string{api.ResourceTypeLabel: "batch"}}}
	mutator := NewResourceMutator(fake.NewClientBuilder().WithScheme(scheme).WithObjects(group).Build(), nil)
	for _, kind := range []string{"Job", "CronJob"} {
		for _, oldGroup := range []string{"image-build", "other"} {
			meta := metav1.ObjectMeta{Name: "build", Namespace: "default", Annotations: map[string]string{"w7panel.com/jobgroup": oldGroup}}
			current := meta.DeepCopy()
			current.Annotations[api.Annotation] = "image-build"
			var oldRaw, currentRaw []byte
			if kind == "Job" {
				oldRaw, _ = json.Marshal(&batchv1.Job{ObjectMeta: meta})
				currentRaw, _ = json.Marshal(&batchv1.Job{ObjectMeta: *current})
			} else {
				oldRaw, _ = json.Marshal(&batchv1.CronJob{ObjectMeta: meta})
				currentRaw, _ = json.Marshal(&batchv1.CronJob{ObjectMeta: *current})
			}
			req := admission.Request{AdmissionRequest: admissionv1.AdmissionRequest{Namespace: "default", Operation: admissionv1.Update, Object: runtime.RawExtension{Raw: currentRaw}, OldObject: runtime.RawExtension{Raw: oldRaw}}}
			var response admission.Response
			if kind == "Job" {
				response = mutator.handleJobGroupJob(context.Background(), req)
			} else {
				response = mutator.handleJobGroupCronJob(context.Background(), req)
			}
			if response.Allowed != (oldGroup == "image-build") {
				t.Fatalf("%s migration from %q: allowed=%t", kind, oldGroup, response.Allowed)
			}
		}
	}
}

func TestAppGroupResourceTypeCannotChange(t *testing.T) {
	mutator := NewResourceMutator(nil, nil)
	old := &api.AppGroup{ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{api.ResourceTypeLabel: "batch"}}}
	current := old.DeepCopy()
	current.Labels[api.ResourceTypeLabel] = "apps"
	oldRaw, _ := json.Marshal(old)
	currentRaw, _ := json.Marshal(current)
	response := mutator.handleJobGroup(context.Background(), admission.Request{AdmissionRequest: admissionv1.AdmissionRequest{
		Operation: admissionv1.Update, Object: runtime.RawExtension{Raw: currentRaw}, OldObject: runtime.RawExtension{Raw: oldRaw},
	}})
	if response.Allowed {
		t.Fatal("batch AppGroup was converted to an application")
	}
}

func TestAdmittedJobCanResumeFromAggregateWorkload(t *testing.T) {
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
		ResourceLimits: api.ResourceLimits{CoveredResources: []corev1.ResourceName{"pods"}, Resources: corev1.ResourceList{"pods": resource.MustParse("1")}},
	}, Status: api.AppGroupStatus{Scheduling: &jobgroupapi.JobGroupStatus{Items: []api.AppGroupItem{{Kind: "Job", Name: "task", UID: "job-uid", AdmittedReplicas: 1}}}}}
	workload := &api.Workload{ObjectMeta: metav1.ObjectMeta{Name: "batch", Namespace: "default", Annotations: map[string]string{api.Annotation: "batch"}}, Spec: api.WorkloadSpec{
		PodSets: []api.PodSet{{Name: "Job/task", Replicas: 1}},
	}}
	resume, paused := false, true
	job := &batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: "task", Namespace: "default", UID: "job-uid", Annotations: map[string]string{api.Annotation: "batch"}}, Spec: batchv1.JobSpec{
		Suspend: &resume, Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "main", Image: "busybox"}}}},
	}}
	old := job.DeepCopy()
	old.Spec.Suspend = &paused
	raw, _ := json.Marshal(job)
	oldRaw, _ := json.Marshal(old)
	mutator := NewResourceMutator(fake.NewClientBuilder().WithScheme(scheme).WithObjects(group, workload).Build(), nil)
	response := mutator.handleJobGroupJob(context.Background(), admission.Request{AdmissionRequest: admissionv1.AdmissionRequest{
		Namespace: "default", Operation: admissionv1.Update, Object: runtime.RawExtension{Raw: raw}, OldObject: runtime.RawExtension{Raw: oldRaw},
	}})
	if !response.Allowed {
		t.Fatalf("admitted Job could not resume: %s", response.Result.Message)
	}
}

func TestScaleStoresDesiredAndClampsActual(t *testing.T) {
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
		ResourceLimits: api.ResourceLimits{CoveredResources: []corev1.ResourceName{"pods"}, Resources: corev1.ResourceList{"pods": resource.MustParse("2")}},
	}, Status: api.AppGroupStatus{Scheduling: &jobgroupapi.JobGroupStatus{Items: []api.AppGroupItem{{Kind: "Deployment", Name: "app", UID: "app-uid", AdmittedReplicas: 1}}}}}
	replicas := int32(1)
	deployment := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "app", Namespace: "default", UID: "app-uid", Annotations: map[string]string{api.Annotation: "batch"}}, Spec: appsv1.DeploymentSpec{Replicas: &replicas}}
	store := fake.NewClientBuilder().WithScheme(scheme).WithObjects(group, deployment).Build()
	scale := &autoscalingv1.Scale{Spec: autoscalingv1.ScaleSpec{Replicas: 3}}
	raw, _ := json.Marshal(scale)
	mutator := NewResourceMutator(store, nil)
	response := mutator.handleJobGroupScale(context.Background(), admission.Request{AdmissionRequest: admissionv1.AdmissionRequest{
		Namespace: "default", Name: "app", Resource: metav1.GroupVersionResource{Resource: "deployments"}, Operation: admissionv1.Update, Object: runtime.RawExtension{Raw: raw},
	}})
	if !response.Allowed {
		t.Fatalf("scale request was rejected: %s", response.Result.Message)
	}
	if err := store.Get(context.Background(), types.NamespacedName{Namespace: "default", Name: "app"}, deployment); err != nil {
		t.Fatal(err)
	}
	if deployment.Annotations[desiredReplicasAnnotation] != "3" {
		t.Fatalf("scale request lost desired replicas: %+v", deployment.Annotations)
	}
	patches, _ := json.Marshal(response.Patches)
	if !containsPatch(patches, "/spec/replicas", "1") {
		t.Fatalf("scale request exceeded admitted replicas: %s", patches)
	}
}

func TestQueuedJobResumeKeepsActualSuspended(t *testing.T) {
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
		ResourceLimits: api.ResourceLimits{CoveredResources: []corev1.ResourceName{"pods"}, Resources: corev1.ResourceList{"pods": resource.MustParse("1")}},
	}}
	resume, paused := false, true
	job := &batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: "task", Namespace: "default", UID: "job-uid", Annotations: map[string]string{api.Annotation: "batch"}}, Spec: batchv1.JobSpec{
		Suspend: &resume, Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "main", Image: "busybox"}}}},
	}}
	old := job.DeepCopy()
	old.Spec.Suspend = &paused
	raw, _ := json.Marshal(job)
	oldRaw, _ := json.Marshal(old)
	mutator := NewResourceMutator(fake.NewClientBuilder().WithScheme(scheme).WithObjects(group).Build(), nil)
	response := mutator.handleJobGroupJob(context.Background(), admission.Request{AdmissionRequest: admissionv1.AdmissionRequest{
		Namespace: "default", Operation: admissionv1.Update, Object: runtime.RawExtension{Raw: raw}, OldObject: runtime.RawExtension{Raw: oldRaw},
	}})
	if !response.Allowed {
		t.Fatalf("queued resume request was rejected: %s", response.Result.Message)
	}
	patches, _ := json.Marshal(response.Patches)
	if !containsPatch(patches, "/spec/suspend", "true") || !containsPatch(patches, "desired-suspend", "false") {
		t.Fatalf("queued Job was unsuspended before admission: %s", patches)
	}
}

func TestDirectGroupedPodCannotBypassQuota(t *testing.T) {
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
	group := &api.AppGroup{ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{api.ResourceTypeLabel: "batch"}, Name: "batch", Namespace: "testing"}, Spec: api.AppGroupSpec{
		ResourceLimits: api.ResourceLimits{CoveredResources: []corev1.ResourceName{"pods"}, Resources: corev1.ResourceList{"pods": resource.MustParse("1")}},
	}}
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "direct", Namespace: "testing", Annotations: map[string]string{api.Annotation: "batch"}}}
	raw, _ := json.Marshal(pod)
	mutator := NewResourceMutator(fake.NewClientBuilder().WithScheme(scheme).WithObjects(group).Build(), nil)
	response := mutator.handlePod(context.Background(), admission.Request{AdmissionRequest: admissionv1.AdmissionRequest{
		Namespace: "testing", Operation: admissionv1.Create, Object: runtime.RawExtension{Raw: raw},
	}})
	if response.Allowed {
		t.Fatal("direct grouped Pod bypassed JobGroup quota")
	}
}

func containsPatch(patches []byte, path, value string) bool {
	return bytes.Contains(patches, []byte(path)) && bytes.Contains(patches, []byte(value))
}

func TestGroupedJobRequiresExistingGroup(t *testing.T) {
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
	job := &batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: "test", Namespace: "default", Annotations: map[string]string{api.Annotation: "missing"}}, Spec: batchv1.JobSpec{Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "test", Image: "busybox"}}, RestartPolicy: corev1.RestartPolicyNever}}}}
	raw, err := json.Marshal(job)
	if err != nil {
		t.Fatal(err)
	}
	mutator := NewResourceMutator(fake.NewClientBuilder().WithScheme(scheme).Build(), nil)
	response := mutator.handleJobGroupJob(context.Background(), admission.Request{AdmissionRequest: admissionv1.AdmissionRequest{Namespace: "default", Operation: admissionv1.Create, Object: runtime.RawExtension{Raw: raw}}})
	if response.Allowed {
		t.Fatal("grouped Job was admitted without a JobGroup")
	}
}

func TestJobGroupPlacementOnPodOnly(t *testing.T) {
	group := &api.AppGroup{ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{api.ResourceTypeLabel: "batch"}, Name: "batch"}}
	pod := &corev1.Pod{Spec: corev1.PodSpec{Affinity: &corev1.Affinity{NodeAffinity: &corev1.NodeAffinity{}}}}
	if !injectJobGroupPlacement(pod, group) {
		t.Fatal("default binpack did not mutate Pod")
	}
	if pod.Labels[api.Annotation] != "batch" || pod.Spec.Affinity.NodeAffinity == nil {
		t.Fatal("group label or existing affinity lost")
	}
	terms := pod.Spec.Affinity.PodAffinity.RequiredDuringSchedulingIgnoredDuringExecution
	if len(terms) != 1 || terms[0].TopologyKey != "kubernetes.io/hostname" || terms[0].LabelSelector.MatchExpressions[0].Values[0] != "batch" {
		t.Fatalf("unexpected Pod affinity: %+v", terms)
	}
	group.Spec.PlacementStrategy = "spread"
	spread := &corev1.Pod{}
	if injectJobGroupPlacement(spread, group) || spread.Labels != nil || spread.Spec.Affinity != nil {
		t.Fatal("spread mutated Pod")
	}
	jobTemplate := &corev1.PodTemplateSpec{}
	injectJobGroup(jobTemplate, group)
	if jobTemplate.Annotations[api.Annotation] != "batch" || jobTemplate.Labels != nil || jobTemplate.Spec.Affinity != nil {
		t.Fatal("Job template must carry only group annotation")
	}
}

func TestDisabledQueueAcceptsJobWithoutQuotaResources(t *testing.T) {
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
		ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{api.ResourceTypeLabel: "batch"}, Name: "test", Namespace: "default"},
		Spec:       api.AppGroupSpec{QueueingStrategy: "Disabled", ResourceLimits: api.ResourceLimits{CoveredResources: []corev1.ResourceName{corev1.ResourceCPU}, Resources: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("1")}}},
	}
	job := &batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: "task", Namespace: "default", Annotations: map[string]string{api.Annotation: "test"}}, Spec: batchv1.JobSpec{Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "test", Image: "busybox"}}, RestartPolicy: corev1.RestartPolicyNever}}}}
	raw, err := json.Marshal(job)
	if err != nil {
		t.Fatal(err)
	}
	mutator := NewResourceMutator(fake.NewClientBuilder().WithScheme(scheme).WithObjects(group).Build(), nil)
	request := admission.Request{AdmissionRequest: admissionv1.AdmissionRequest{Namespace: "default", Operation: admissionv1.Create, Object: runtime.RawExtension{Raw: raw}}}
	if response := mutator.handleJobGroupJob(context.Background(), request); !response.Allowed {
		t.Fatalf("disabled queue rejected task: %s", response.Result.Message)
	}
	group.Spec.ResourceLimits = api.ResourceLimits{}
	mutator = NewResourceMutator(fake.NewClientBuilder().WithScheme(scheme).WithObjects(group).Build(), nil)
	if response := mutator.handleJobGroupJob(context.Background(), request); !response.Allowed {
		t.Fatalf("unlimited queue rejected task: %s", response.Result.Message)
	}
	group.Spec.ResourceLimits = api.ResourceLimits{CoveredResources: []corev1.ResourceName{corev1.ResourceCPU}, Resources: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("1")}}
	group.Spec.QueueingStrategy = "BestEffortFIFO"
	mutator = NewResourceMutator(fake.NewClientBuilder().WithScheme(scheme).WithObjects(group).Build(), nil)
	if response := mutator.handleJobGroupJob(context.Background(), request); !response.Allowed {
		t.Fatal("enabled queue must prioritize task without CPU limit")
	}
}
