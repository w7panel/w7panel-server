package webhook

import (
	"bytes"
	"context"
	"encoding/json"
	"testing"

	jsonpatch "github.com/evanphx/json-patch/v5"
	api "github.com/w7panel/w7panel/k8s/pkg/apis/appgroup/v1alpha1"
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
	"k8s.io/utils/ptr"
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
	group := &api.AppGroup{ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{api.ResourceTypeLabel: "batch", api.NamespaceLabel: "default"}, Name: "batch"}, Spec: api.AppGroupSpec{Scheduling: &api.SchedulingSpec{
		ResourceLimits: api.ResourceLimits{CoveredResources: []corev1.ResourceName{"pods"}, Resources: corev1.ResourceList{"pods": resource.MustParse("2")}},
	}}}
	replicas := int32(3)
	deployment := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "app", Namespace: "default", Annotations: map[string]string{api.GroupNameKey: "batch"}}, Spec: appsv1.DeploymentSpec{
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
	group := &api.AppGroup{ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{api.ResourceTypeLabel: "batch"}, Name: "batch"}, Spec: api.AppGroupSpec{Scheduling: &api.SchedulingSpec{QueueingStrategy: "BestEffortFIFO", ResourceLimits: api.ResourceLimits{CoveredResources: []corev1.ResourceName{"pods"}, Resources: corev1.ResourceList{"pods": resource.MustParse("1")}}}}, Status: api.AppGroupStatus{Scheduling: &api.SchedulingStatus{Items: []api.AppGroupItem{{Kind: "StatefulSet", Name: "app", UID: "test-uid", AdmittedReplicas: 1}}}}}
	stateful := &appsv1.StatefulSet{ObjectMeta: metav1.ObjectMeta{Name: "app", Namespace: "default", UID: "test-uid", Annotations: map[string]string{api.GroupNameKey: "batch", desiredReplicasAnnotation: "1"}}, Spec: appsv1.StatefulSetSpec{Replicas: &zero}}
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
	if !response.Allowed || len(response.Patches) != 0 {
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

func TestGroupedMetadataDoesNotApplyPendingReplicasOrPlacement(t *testing.T) {
	scheme := runtime.NewScheme()
	for _, add := range []func(*runtime.Scheme) error{clientgoscheme.AddToScheme, api.AddToScheme} {
		if err := add(scheme); err != nil {
			t.Fatal(err)
		}
	}
	group := &api.AppGroup{ObjectMeta: metav1.ObjectMeta{Name: "render", Labels: map[string]string{api.NamespaceLabel: "default", api.ResourceTypeLabel: "batch"}}}
	group.Spec.Scheduling = &api.SchedulingSpec{}
	group.Spec.Scheduling.NodeLabels = map[string]string{"pool": "green"}
	group.Spec.Scheduling.Tolerations = []corev1.Toleration{{Key: "new", Operator: "Exists"}}
	group.Spec.Scheduling.ResourceLimits = api.ResourceLimits{CoveredResources: []corev1.ResourceName{"egress-bandwidth"}, Resources: corev1.ResourceList{"egress-bandwidth": resource.MustParse("5M")}}
	group.Status.Scheduling = &api.SchedulingStatus{Items: []api.AppGroupItem{{Kind: "Deployment", Name: "web", UID: "current", DesiredReplicas: 3, AdmittedReplicas: 2}}}
	m := NewResourceMutator(fake.NewClientBuilder().WithScheme(scheme).WithObjects(group).Build(), nil)
	update := func(kind string, old, current any) admission.Response {
		t.Helper()
		a, _ := json.Marshal(old)
		b, _ := json.Marshal(current)
		return m.Handle(t.Context(), admission.Request{AdmissionRequest: admissionv1.AdmissionRequest{Namespace: "default", Kind: metav1.GroupVersionKind{Kind: kind}, Operation: admissionv1.Update, OldObject: runtime.RawExtension{Raw: a}, Object: runtime.RawExtension{Raw: b}}})
	}
	meta := metav1.ObjectMeta{Name: "web", Namespace: "default", UID: "current", Annotations: map[string]string{api.GroupNameKey: group.Name}}
	template := corev1.PodTemplateSpec{ObjectMeta: metav1.ObjectMeta{Annotations: map[string]string{api.GroupNameKey: group.Name}}, Spec: corev1.PodSpec{NodeSelector: map[string]string{"pool": "blue"}}}
	deploy := &appsv1.Deployment{ObjectMeta: meta, Spec: appsv1.DeploymentSpec{Replicas: ptr.To[int32](1), Template: template}}
	for _, pending := range []bool{false, true} {
		before := deploy.DeepCopy()
		if pending {
			before.Annotations[desiredReplicasAnnotation] = "3"
		}
		after := before.DeepCopy()
		after.Annotations["title"] = "updated"
		if resp := update("Deployment", before, after); !resp.Allowed || len(resp.Patches) > 0 {
			t.Fatalf("metadata changed pending replicas or placement: %v %v", resp.Result, resp.Patches)
		}
	}
	daemon := &appsv1.DaemonSet{ObjectMeta: meta, Spec: appsv1.DaemonSetSpec{Template: template}}
	edited := daemon.DeepCopy()
	edited.Labels = map[string]string{"new": "label"}
	if resp := update("DaemonSet", daemon, edited); !resp.Allowed || len(resp.Patches) > 0 {
		t.Fatalf("metadata changed daemon placement: %v %v", resp.Result, resp.Patches)
	}
	expanded := deploy.DeepCopy()
	expanded.Annotations[desiredReplicasAnnotation] = "4"
	if update("Deployment", deploy, expanded).Allowed {
		t.Fatal("explicit expansion must still validate bandwidth")
	}
	reduced := deploy.DeepCopy()
	reduced.Spec.Replicas = ptr.To[int32](0)
	resp := update("Deployment", deploy, reduced)
	patches, _ := json.Marshal(resp.Patches)
	if !resp.Allowed || !containsPatch(patches, "desired-replicas", "0") || !containsPatch(patches, "/spec/replicas", "1") {
		t.Fatalf("scale-down applied a pending expansion: %v %s", resp.Result, patches)
	}
	changed := deploy.DeepCopy()
	changed.Spec.Template.Spec.Containers = []corev1.Container{{Name: "worker", Image: "busybox"}}
	resp = update("Deployment", deploy, changed)
	patches, _ = json.Marshal(resp.Patches)
	if !resp.Allowed || !containsPatch(patches, "/spec/template/spec/nodeSelector/pool", "green") || !bytes.Contains(patches, []byte("tolerations")) {
		t.Fatalf("template edit missed current placement: %v %s", resp.Result, patches)
	}
}

func TestBoundWorkloadCanScaleDownAfterQuotaChange(t *testing.T) {
	group := &api.AppGroup{ObjectMeta: metav1.ObjectMeta{Name: "batch"}}
	group.Spec.Scheduling = &api.SchedulingSpec{}
	group.Spec.Scheduling.NodeLabels = map[string]string{"pool": "new"}
	group.Spec.Scheduling.Tolerations = []corev1.Toleration{{Key: "added", Operator: "Exists"}}
	group.Spec.Scheduling.ResourceLimits = api.ResourceLimits{CoveredResources: []corev1.ResourceName{"egress-bandwidth"}, Resources: corev1.ResourceList{"egress-bandwidth": resource.MustParse("5M")}}
	m := NewResourceMutator(nil, nil)
	for _, kind := range []string{"Deployment", "StatefulSet"} {
		t.Run(kind, func(t *testing.T) {
			raw := func(n int32) runtime.RawExtension {
				meta := metav1.ObjectMeta{Name: "worker", Namespace: "default", UID: "new", Annotations: map[string]string{api.GroupNameKey: group.Name}}
				var obj any = &appsv1.Deployment{ObjectMeta: meta, Spec: appsv1.DeploymentSpec{Replicas: &n}}
				if kind == "StatefulSet" {
					obj = &appsv1.StatefulSet{ObjectMeta: meta, Spec: appsv1.StatefulSetSpec{Replicas: &n}}
				}
				data, _ := json.Marshal(obj)
				return runtime.RawExtension{Raw: data}
			}
			update := func(n int32) admission.Response {
				return m.handleGroupedApp(t.Context(), admission.Request{AdmissionRequest: admissionv1.AdmissionRequest{
					Operation: admissionv1.Update, Kind: metav1.GroupVersionKind{Kind: kind}, Object: raw(n), OldObject: raw(2),
				}}, group)
			}
			group.Status.Scheduling = &api.SchedulingStatus{Items: []api.AppGroupItem{{Kind: kind, Name: "worker", UID: "gone"}}}
			resp := update(1)
			patch, _ := json.Marshal(resp.Patches)
			if !resp.Allowed || !containsPatch(patch, "desired-replicas", "1") || !containsPatch(patch, "/spec/replicas", "2") || bytes.Contains(patch, []byte("/spec/template")) {
				t.Fatalf("scale-down lost or picked a stale snapshot: %v %s", resp.Result, patch)
			}
			group.Status.Scheduling.Items[0].UID = "new"
			group.Status.Scheduling.Items[0].AdmittedReplicas = 1
			resp = update(1)
			patch, _ = json.Marshal(resp.Patches)
			if !resp.Allowed || len(resp.Patches) != 0 || update(3).Allowed {
				t.Fatalf("current policy must allow applying the reduction and reject an expansion: %v %s", resp.Result, patch)
			}
		})
	}
}

func TestAppGroupCreateAddsCleanupFinalizer(t *testing.T) {
	raw := []byte(`{"apiVersion":"w7panel.com/v1alpha1","kind":"AppGroup","metadata":{"name":"batch","namespace":"default","labels":{"w7panel.com/resource-type":"batch"}},"spec":{}}`)
	mutator := NewResourceMutator(nil, nil)
	response := mutator.handleAppGroup(context.Background(), admission.Request{AdmissionRequest: admissionv1.AdmissionRequest{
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

func TestExistingJobCannotChangeAppGroup(t *testing.T) {
	m := NewResourceMutator(nil, nil)
	for _, old := range []string{"", "other"} {
		req := admission.Request{AdmissionRequest: admissionv1.AdmissionRequest{Operation: admissionv1.Update}}
		_, response := m.batchGroupForRequest(t.Context(), req, map[string]string{api.GroupNameKey: "render"}, map[string]string{api.GroupNameKey: old}, false, false)
		if response.Allowed {
			t.Fatal("changed group accepted")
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
	response := mutator.handleAppGroup(context.Background(), admission.Request{AdmissionRequest: admissionv1.AdmissionRequest{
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
	group := &api.AppGroup{ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{api.ResourceTypeLabel: "batch", api.NamespaceLabel: "default"}, Name: "batch"}, Spec: api.AppGroupSpec{Scheduling: &api.SchedulingSpec{
		ResourceLimits: api.ResourceLimits{CoveredResources: []corev1.ResourceName{"pods"}, Resources: corev1.ResourceList{"pods": resource.MustParse("1")}},
	}}, Status: api.AppGroupStatus{Scheduling: &api.SchedulingStatus{Items: []api.AppGroupItem{{Kind: "Job", Name: "task", UID: "job-uid", AdmittedReplicas: 1}}}}}
	workload := &api.Workload{ObjectMeta: metav1.ObjectMeta{Name: "batch", Labels: map[string]string{api.NamespaceLabel: "default"}, Annotations: map[string]string{api.GroupNameKey: "batch"}}, Spec: api.WorkloadSpec{
		PodSets: []api.PodSet{{Name: "Job/task", Replicas: 1}},
	}}
	resume, paused := false, true
	job := &batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: "task", Namespace: "default", UID: "job-uid", Annotations: map[string]string{api.GroupNameKey: "batch"}}, Spec: batchv1.JobSpec{
		Suspend: &resume, Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "main", Image: "busybox"}}}},
	}}
	old := job.DeepCopy()
	old.Spec.Suspend = &paused
	raw, _ := json.Marshal(job)
	oldRaw, _ := json.Marshal(old)
	mutator := NewResourceMutator(fake.NewClientBuilder().WithScheme(scheme).WithObjects(group, workload).Build(), nil)
	response := mutator.handleGroupedJob(context.Background(), admission.Request{AdmissionRequest: admissionv1.AdmissionRequest{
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
	group := &api.AppGroup{ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{api.ResourceTypeLabel: "batch", api.NamespaceLabel: "default"}, Name: "batch"}, Spec: api.AppGroupSpec{Scheduling: &api.SchedulingSpec{
		ResourceLimits: api.ResourceLimits{CoveredResources: []corev1.ResourceName{"pods"}, Resources: corev1.ResourceList{"pods": resource.MustParse("2")}},
	}}, Status: api.AppGroupStatus{Scheduling: &api.SchedulingStatus{Items: []api.AppGroupItem{{Kind: "Deployment", Name: "app", UID: "app-uid", AdmittedReplicas: 2}}}}}
	replicas := int32(1)
	deployment := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "app", Namespace: "default", UID: "app-uid", Annotations: map[string]string{api.GroupNameKey: "batch"}}, Spec: appsv1.DeploymentSpec{Replicas: &replicas}}
	store := fake.NewClientBuilder().WithScheme(scheme).WithObjects(group, deployment).Build()
	scale := &autoscalingv1.Scale{Spec: autoscalingv1.ScaleSpec{Replicas: 3}}
	raw, _ := json.Marshal(scale)
	mutator := NewResourceMutator(store, nil)
	response := mutator.handleGroupedScale(context.Background(), admission.Request{AdmissionRequest: admissionv1.AdmissionRequest{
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
		t.Fatalf("scale request applied a pending admission: %s", patches)
	}
	group.Status.Scheduling.Items[0].UID = "gone"
	group.Status.Scheduling.Items[0].AdmittedReplicas = 0
	if err := store.Update(t.Context(), group); err != nil {
		t.Fatal(err)
	}
	response = mutator.handleGroupedScale(t.Context(), admission.Request{AdmissionRequest: admissionv1.AdmissionRequest{
		Namespace: "default", Name: "app", Resource: metav1.GroupVersionResource{Resource: "deployments"}, Operation: admissionv1.Update, Object: runtime.RawExtension{Raw: raw}, DryRun: ptr.To(true),
	}})
	patches, _ = json.Marshal(response.Patches)
	if !response.Allowed || !containsPatch(patches, "/spec/replicas", "1") {
		t.Fatalf("stale scale snapshot replaced live replicas: %v %s", response.Result, patches)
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
	group := &api.AppGroup{ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{api.ResourceTypeLabel: "batch", api.NamespaceLabel: "default"}, Name: "batch"}, Spec: api.AppGroupSpec{Scheduling: &api.SchedulingSpec{
		ResourceLimits: api.ResourceLimits{CoveredResources: []corev1.ResourceName{"pods"}, Resources: corev1.ResourceList{"pods": resource.MustParse("1")}},
	}}}
	resume, paused := false, true
	job := &batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: "task", Namespace: "default", UID: "job-uid", Annotations: map[string]string{api.GroupNameKey: "batch"}}, Spec: batchv1.JobSpec{
		Suspend: &resume, Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "main", Image: "busybox"}}}},
	}}
	old := job.DeepCopy()
	old.Spec.Suspend = &paused
	raw, _ := json.Marshal(job)
	oldRaw, _ := json.Marshal(old)
	mutator := NewResourceMutator(fake.NewClientBuilder().WithScheme(scheme).WithObjects(group).Build(), nil)
	response := mutator.handleGroupedJob(context.Background(), admission.Request{AdmissionRequest: admissionv1.AdmissionRequest{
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
	group := &api.AppGroup{ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{api.ResourceTypeLabel: "batch", api.NamespaceLabel: "testing"}, Name: "w7ns.testing.batch"}, Spec: api.AppGroupSpec{Scheduling: &api.SchedulingSpec{
		ResourceLimits: api.ResourceLimits{CoveredResources: []corev1.ResourceName{"pods"}, Resources: corev1.ResourceList{"pods": resource.MustParse("1")}},
	}}}
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "direct", Namespace: "testing", Annotations: map[string]string{api.GroupNameKey: "batch"}}}
	raw, _ := json.Marshal(pod)
	mutator := NewResourceMutator(fake.NewClientBuilder().WithScheme(scheme).WithObjects(group).Build(), nil)
	response := mutator.handlePod(context.Background(), admission.Request{AdmissionRequest: admissionv1.AdmissionRequest{
		Namespace: "testing", Operation: admissionv1.Create, Object: runtime.RawExtension{Raw: raw},
	}})
	if response.Allowed {
		t.Fatal("direct grouped Pod bypassed AppGroup quota")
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
	job := &batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: "test", Namespace: "default", Annotations: map[string]string{api.GroupNameKey: "missing"}}, Spec: batchv1.JobSpec{Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "test", Image: "busybox"}}, RestartPolicy: corev1.RestartPolicyNever}}}}
	raw, err := json.Marshal(job)
	if err != nil {
		t.Fatal(err)
	}
	mutator := NewResourceMutator(fake.NewClientBuilder().WithScheme(scheme).Build(), nil)
	response := mutator.handleGroupedJob(context.Background(), admission.Request{AdmissionRequest: admissionv1.AdmissionRequest{Namespace: "default", Operation: admissionv1.Create, Object: runtime.RawExtension{Raw: raw}}})
	if response.Allowed {
		t.Fatal("grouped Job was admitted without a AppGroup")
	}
}

func TestAppGroupPlacementOnPodOnly(t *testing.T) {
	group := &api.AppGroup{ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{api.ResourceTypeLabel: "batch"}, Name: "batch"}}
	pod := &corev1.Pod{Spec: corev1.PodSpec{Affinity: &corev1.Affinity{NodeAffinity: &corev1.NodeAffinity{}}}}
	if !injectAppGroupPlacement(pod, group) {
		t.Fatal("default binpack did not mutate Pod")
	}
	if pod.Labels[api.GroupNameKey] != "batch" || pod.Spec.Affinity.NodeAffinity == nil {
		t.Fatal("group label or existing affinity lost")
	}
	terms := pod.Spec.Affinity.PodAffinity.RequiredDuringSchedulingIgnoredDuringExecution
	if len(terms) != 1 || terms[0].TopologyKey != "kubernetes.io/hostname" || terms[0].LabelSelector.MatchExpressions[0].Values[0] != "batch" {
		t.Fatalf("unexpected Pod affinity: %+v", terms)
	}
	group.Spec.Scheduling = &api.SchedulingSpec{PlacementStrategy: "spread"}
	spread := &corev1.Pod{}
	if injectAppGroupPlacement(spread, group) || spread.Labels != nil || spread.Spec.Affinity != nil {
		t.Fatal("spread mutated Pod")
	}
	jobTemplate := &corev1.PodTemplateSpec{}
	injectAppGroup(jobTemplate, group)
	if jobTemplate.Annotations[api.GroupNameKey] != "batch" || jobTemplate.Labels != nil || jobTemplate.Spec.Affinity != nil {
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
	group := &api.AppGroup{
		ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{api.ResourceTypeLabel: "batch", api.NamespaceLabel: "default"}, Name: "test"},
		Spec:       api.AppGroupSpec{Scheduling: &api.SchedulingSpec{QueueingStrategy: "Disabled", ResourceLimits: api.ResourceLimits{CoveredResources: []corev1.ResourceName{corev1.ResourceCPU}, Resources: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("1")}}}},
	}
	job := &batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: "task", Namespace: "default", Annotations: map[string]string{api.GroupNameKey: "test"}}, Spec: batchv1.JobSpec{Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "test", Image: "busybox"}}, RestartPolicy: corev1.RestartPolicyNever}}}}
	raw, err := json.Marshal(job)
	if err != nil {
		t.Fatal(err)
	}
	mutator := NewResourceMutator(fake.NewClientBuilder().WithScheme(scheme).WithObjects(group).Build(), nil)
	request := admission.Request{AdmissionRequest: admissionv1.AdmissionRequest{Namespace: "default", Operation: admissionv1.Create, Object: runtime.RawExtension{Raw: raw}}}
	if response := mutator.handleGroupedJob(context.Background(), request); !response.Allowed {
		t.Fatalf("disabled queue rejected task: %s", response.Result.Message)
	}
	group.Spec.Scheduling.ResourceLimits = api.ResourceLimits{}
	mutator = NewResourceMutator(fake.NewClientBuilder().WithScheme(scheme).WithObjects(group).Build(), nil)
	if response := mutator.handleGroupedJob(context.Background(), request); !response.Allowed {
		t.Fatalf("unlimited queue rejected task: %s", response.Result.Message)
	}
	group.Spec.Scheduling.ResourceLimits = api.ResourceLimits{CoveredResources: []corev1.ResourceName{corev1.ResourceCPU}, Resources: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("1")}}
	group.Spec.Scheduling.QueueingStrategy = "BestEffortFIFO"
	mutator = NewResourceMutator(fake.NewClientBuilder().WithScheme(scheme).WithObjects(group).Build(), nil)
	if response := mutator.handleGroupedJob(context.Background(), request); !response.Allowed {
		t.Fatal("enabled queue must prioritize task without CPU limit")
	}
}

func TestBuildQueueDeleteUsesLiveResources(t *testing.T) {
	ctx := t.Context()
	scheme := runtime.NewScheme()
	for _, add := range []func(*runtime.Scheme) error{clientgoscheme.AddToScheme, api.AddToScheme} {
		if err := add(scheme); err != nil {
			t.Fatal(err)
		}
	}
	const ns, name = "team", "image-build"
	group := &api.AppGroup{ObjectMeta: metav1.ObjectMeta{Name: api.ClusterName(ns, name), Labels: map[string]string{api.NamespaceLabel: ns, api.ResourceTypeLabel: "apps"}}}
	group.Spec.Scheduling = &api.SchedulingSpec{}
	group.Spec.Scheduling.QueueingStrategy = "StrictFIFO"
	group.Spec.Scheduling.ResourceLimits = api.ResourceLimits{CoveredResources: []corev1.ResourceName{corev1.ResourcePods}, Resources: corev1.ResourceList{corev1.ResourcePods: resource.MustParse("1")}}
	cache := fake.NewClientBuilder().WithScheme(scheme).WithObjects(group).Build()
	live := fake.NewClientBuilder().WithScheme(scheme).WithObjects(group).Build()
	m := NewResourceMutatorWithReader(cache, nil, live)
	if found, err := m.appGroup(ctx, ns, name); err != nil || found.Name != name || found.Namespace != ns {
		t.Fatalf("group lookup: %v, %v", found, err)
	}
	raw := func(v any) runtime.RawExtension {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return runtime.RawExtension{Raw: b}
	}
	req := admission.Request{AdmissionRequest: admissionv1.AdmissionRequest{Kind: metav1.GroupVersionKind{Kind: "AppGroup"}, Operation: admissionv1.Create, Object: raw(group)}}
	if resp := m.Handle(ctx, req); !resp.Allowed {
		t.Fatalf("group rejected: %v", resp.Result)
	}
	invalid := group.DeepCopy()
	invalid.Labels[api.NamespaceLabel] = "other"
	req.Object = raw(invalid)
	if m.Handle(ctx, req).Allowed {
		t.Fatal("cross-namespace name accepted")
	}
	req.Operation = admissionv1.Delete
	req.Object = runtime.RawExtension{}
	req.OldObject = raw(group)
	pvc := &corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Name: "data", Namespace: ns, Annotations: map[string]string{api.GroupNameKey: name}}}
	if err := live.Create(ctx, pvc); err != nil {
		t.Fatal(err)
	}
	if resp := m.Handle(ctx, req); resp.Allowed || resp.Result.Code != 403 {
		t.Fatalf("missed live PVC: %+v", resp)
	}
	if err := live.Delete(ctx, pvc); err != nil {
		t.Fatal(err)
	}
	if resp := m.Handle(ctx, req); !resp.Allowed {
		t.Fatalf("empty build group cannot be closed: %v", resp.Result)
	}
	paused := false
	job := &batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: "done", Namespace: ns, Annotations: map[string]string{api.GroupNameKey: name}}, Spec: batchv1.JobSpec{Suspend: &paused}}
	job.Status.Conditions = []batchv1.JobCondition{{Type: batchv1.JobFailed, Status: corev1.ConditionTrue}}
	req = admission.Request{AdmissionRequest: admissionv1.AdmissionRequest{Kind: metav1.GroupVersionKind{Kind: "Job"}, Operation: admissionv1.Update, Namespace: ns, Object: raw(job), OldObject: raw(job)}}
	if resp := m.Handle(ctx, req); !resp.Allowed || len(resp.Patches) != 0 {
		t.Fatalf("finished Job changed: %+v", resp)
	}
}

func TestBatchUpdatesOnlyRecheckSchedulingChanges(t *testing.T) {
	scheme := runtime.NewScheme()
	for _, add := range []func(*runtime.Scheme) error{clientgoscheme.AddToScheme, api.AddToScheme} {
		if err := add(scheme); err != nil {
			t.Fatal(err)
		}
	}
	group := &api.AppGroup{ObjectMeta: metav1.ObjectMeta{Name: "render", Labels: map[string]string{api.NamespaceLabel: "default", api.ResourceTypeLabel: "batch"}}}
	group.Spec.Scheduling = &api.SchedulingSpec{}
	group.Spec.Scheduling.ResourceLimits = api.ResourceLimits{CoveredResources: []corev1.ResourceName{"pods"}, Resources: corev1.ResourceList{"pods": resource.MustParse("1")}}
	group.Status.Scheduling = &api.SchedulingStatus{Items: []api.AppGroupItem{{Kind: "Job", Name: "task", UID: "j1", AdmittedReplicas: 1}}}
	meta := metav1.ObjectMeta{Name: "task", Namespace: "default", UID: "j1", Annotations: map[string]string{api.GroupNameKey: group.Name}}
	job := &batchv1.Job{ObjectMeta: meta, Spec: batchv1.JobSpec{Suspend: ptr.To(false), Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "main", Image: "worker"}}}}}}
	request := func(kind string, old, current any) admission.Response {
		t.Helper()
		m := NewResourceMutator(fake.NewClientBuilder().WithScheme(scheme).WithObjects(group).Build(), nil)
		a, _ := json.Marshal(old)
		b, _ := json.Marshal(current)
		op := admissionv1.Update
		if old == nil {
			op = admissionv1.Create
		}
		return m.Handle(t.Context(), admission.Request{AdmissionRequest: admissionv1.AdmissionRequest{Namespace: "default", Kind: metav1.GroupVersionKind{Kind: kind}, Operation: op, Object: runtime.RawExtension{Raw: b}, OldObject: runtime.RawExtension{Raw: a}}})
	}
	unchanged := func(resp admission.Response) {
		t.Helper()
		if !resp.Allowed || len(resp.Patches) != 0 {
			t.Fatalf("unexpected admission change: %v %v", resp.Result, resp.Patches)
		}
	}
	for _, suspend := range []bool{false, true} {
		before := job.DeepCopy()
		before.Spec.Suspend = &suspend
		after := before.DeepCopy()
		after.Annotations["title"] = "updated"
		unchanged(request("Job", before, after))
	}
	increased := job.DeepCopy()
	increased.Spec.Parallelism = ptr.To[int32](3)
	unchanged(request("Job", job, increased))
	paused := job.DeepCopy()
	paused.Spec.Suspend = ptr.To(true)
	resp := request("Job", job, paused)
	patch, _ := json.Marshal(resp.Patches)
	if !resp.Allowed || !containsPatch(patch, "desired-suspend", "true") {
		t.Fatalf("manual pause lost: %s", patch)
	}
	group.Status.Scheduling.Items[0].AdmittedReplicas = 0
	unchanged(request("Job", job, paused))
	group.Spec.Scheduling.ResourceLimits = api.ResourceLimits{CoveredResources: []corev1.ResourceName{"egress-bandwidth"}, Resources: corev1.ResourceList{"egress-bandwidth": resource.MustParse("5M")}}
	updated := job.DeepCopy()
	updated.Labels = map[string]string{"title": "updated"}
	unchanged(request("Job", job, updated))
	cron := &batchv1.CronJob{ObjectMeta: meta, Spec: batchv1.CronJobSpec{JobTemplate: batchv1.JobTemplateSpec{ObjectMeta: metav1.ObjectMeta{Annotations: map[string]string{api.GroupNameKey: group.Name}}, Spec: job.Spec}}}
	group.Status.Scheduling.Items[0].AdmittedReplicas = 2
	before := job.DeepCopy()
	before.Spec.Parallelism = ptr.To[int32](2)
	scheduled := cron.DeepCopy()
	scheduled.Spec.JobTemplate.Spec.Parallelism = ptr.To[int32](2)
	for _, count := range []int32{1, 0} {
		reduced := before.DeepCopy()
		reduced.Spec.Parallelism = &count
		unchanged(request("Job", before, reduced))
		reduced.Spec.Suspend = ptr.To(true)
		resp := request("Job", before, reduced)
		patch, _ := json.Marshal(resp.Patches)
		if !resp.Allowed || !containsPatch(patch, "desired-suspend", "true") {
			t.Fatalf("reducing parallelism to %d and pausing failed: %v %s", count, resp.Result, patch)
		}
		next := scheduled.DeepCopy()
		next.Spec.JobTemplate.Spec.Parallelism = &count
		unchanged(request("CronJob", scheduled, next))
		next.Spec.Suspend = ptr.To(true)
		unchanged(request("CronJob", scheduled, next))
	}
	if request("Job", job, before).Allowed || request("CronJob", nil, cron).Allowed {
		t.Fatal("increasing parallelism or creating a CronJob requires current bandwidth")
	}
	limited := cron.DeepCopy()
	limited.Spec.JobTemplate.Spec.Template.Spec.Containers[0].Resources.Limits = corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("2")}
	smaller := limited.DeepCopy()
	smaller.Spec.JobTemplate.Spec.Template.Spec.Containers[0].Resources.Limits[corev1.ResourceCPU] = resource.MustParse("1")
	unchanged(request("CronJob", limited, smaller))
	if request("CronJob", smaller, limited).Allowed {
		t.Fatal("expanding resource requirements requires the current bandwidth setting")
	}
	// A lower parallelism and dropping an unmetered GPU must not trigger
	// an unrelated bandwidth requirement on this older CronJob.
	gpu := scheduled.DeepCopy()
	gpu.Spec.JobTemplate.Spec.Template.Spec.Containers[0].Resources.Limits = corev1.ResourceList{"nvidia.com/gpu": resource.MustParse("1")}
	unchanged(request("CronJob", gpu, cron))
	metered := scheduled.DeepCopy()
	metered.Spec.JobTemplate.Spec.Template.Annotations = map[string]string{"kubernetes.io/egress-bandwidth": "1M"}
	if request("CronJob", metered, cron).Allowed {
		t.Fatal("removing required bandwidth was accepted during a reduction")
	}
	stopped := cron.DeepCopy()
	stopped.Spec.Suspend = ptr.To(true)
	unchanged(request("CronJob", cron, stopped))
	if request("CronJob", stopped, cron).Allowed || request("Job", paused, job).Allowed || request("Job", nil, job).Allowed {
		t.Fatal("new and resumed work must satisfy the current bandwidth requirement")
	}
	changed := cron.DeepCopy()
	changed.Spec.JobTemplate.Spec.Parallelism = ptr.To[int32](2)
	if request("CronJob", cron, changed).Allowed {
		t.Fatal("changed demand ignored current quota")
	}
	changed.Spec.JobTemplate.Spec.Template.Annotations = map[string]string{"kubernetes.io/egress-bandwidth": "1M"}
	if !request("CronJob", cron, changed).Allowed {
		t.Fatal("valid template rejected")
	}
	changed = cron.DeepCopy()
	delete(changed.Annotations, api.GroupNameKey)
	updated.Annotations[api.GroupNameKey] = "other"
	if request("Job", job, updated).Allowed || request("CronJob", cron, changed).Allowed {
		t.Fatal("group changed during metadata update")
	}

	// Persist the actual webhook patch, then simulate a scheduled child after
	// replacing the group policy. Only the user's own selector should survive.
	create := func(kind string, in, out any) {
		t.Helper()
		resp := request(kind, nil, in)
		if !resp.Allowed {
			t.Fatalf("%s denied: %v", kind, resp.Result)
		}
		data, _ := json.Marshal(in)
		if len(resp.Patches) > 0 {
			raw, _ := json.Marshal(resp.Patches)
			patch, err := jsonpatch.DecodePatch(raw)
			if err != nil {
				t.Fatal(err)
			}
			data, err = patch.Apply(data)
			if err != nil {
				t.Fatal(err)
			}
		}
		if err := json.Unmarshal(data, out); err != nil {
			t.Fatal(err)
		}
	}
	group.Spec.Scheduling.ResourceLimits = api.ResourceLimits{}
	group.Spec.Scheduling.NodeLabels = map[string]string{"old-pool": "gpu"}
	group.Spec.Scheduling.Tolerations = []corev1.Toleration{{Key: "old", Operator: "Exists"}}
	cron.Spec.JobTemplate.Annotations = nil
	cron.Spec.JobTemplate.Spec.Template.Spec.NodeSelector = map[string]string{"own": "yes"}
	saved := &batchv1.CronJob{}
	create("CronJob", cron, saved)
	template := saved.Spec.JobTemplate
	if template.Annotations[api.GroupNameKey] != group.Name || len(template.Spec.Template.Spec.NodeSelector) != 1 || len(template.Spec.Template.Spec.Tolerations) != 0 {
		t.Fatal("CronJob persisted group placement")
	}
	group.Spec.Scheduling.NodeLabels = map[string]string{"new-pool": "cpu"}
	group.Spec.Scheduling.Tolerations = []corev1.Toleration{{Key: "new", Operator: "Exists"}}
	child := &batchv1.Job{}
	create("Job", &batchv1.Job{ObjectMeta: template.ObjectMeta, Spec: template.Spec}, child)
	spec := child.Spec.Template.Spec
	if len(spec.NodeSelector) != 2 || spec.NodeSelector["new-pool"] != "cpu" || spec.NodeSelector["own"] != "yes" || len(spec.Tolerations) != 1 || spec.Tolerations[0].Key != "new" {
		t.Fatalf("stale placement: %v %v", spec.NodeSelector, spec.Tolerations)
	}
}

func TestInstallGroupAdmission(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := api.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	const ns = "tenant"
	group := &api.AppGroup{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "suite"}, Spec: api.AppGroupSpec{
		Install:    &api.InstallSpec{Type: api.HELM},
		Scheduling: &api.SchedulingSpec{ResourceLimits: api.ResourceLimits{CoveredResources: []corev1.ResourceName{"cpu"}, Resources: corev1.ResourceList{"cpu": resource.MustParse("2")}}},
	}}
	direct := group.DeepCopy()
	direct.Name = "direct"
	direct.Spec.Scheduling = nil
	cache := fake.NewClientBuilder().WithScheme(scheme).Build()
	live := fake.NewClientBuilder().WithScheme(scheme).WithObjects(group.ClusterCopy(), direct.ClusterCopy()).Build()
	m := NewResourceMutatorWithReader(cache, nil, live)
	mutate := func(kind string, current, previous any) {
		t.Helper()
		raw, err := json.Marshal(current)
		if err != nil {
			t.Fatal(err)
		}
		req := admission.Request{AdmissionRequest: admissionv1.AdmissionRequest{Operation: admissionv1.Create, Kind: metav1.GroupVersionKind{Kind: kind}, Namespace: ns, Object: runtime.RawExtension{Raw: raw}}}
		if previous != nil {
			req.Operation = admissionv1.Update
			req.OldObject.Raw, _ = json.Marshal(previous)
		}
		resp := m.Handle(t.Context(), req)
		if !resp.Allowed {
			t.Fatalf("%s rejected: %v", kind, resp.Result)
		}
		if len(resp.Patches) == 0 {
			return
		}
		data, _ := json.Marshal(resp.Patches)
		patch, err := jsonpatch.DecodePatch(data)
		if err != nil {
			t.Fatal(err)
		}
		out, err := patch.Apply(raw)
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(out, current); err != nil {
			t.Fatal(err)
		}
	}
	meta := metav1.ObjectMeta{Name: "web", Namespace: ns, Annotations: map[string]string{api.GroupNameKey: group.Name}}
	app := &appsv1.Deployment{ObjectMeta: *meta.DeepCopy(), Spec: appsv1.DeploymentSpec{Replicas: ptr.To[int32](2)}}
	mutate("Deployment", app, nil)
	mutate("Deployment", app, nil) // generic and group webhooks, stale informer
	if *app.Spec.Replicas != 0 || app.Annotations[desiredReplicasAnnotation] != "2" || app.Annotations[api.GroupNameKey] != group.Name || app.Spec.Template.Annotations[api.GroupNameKey] != group.Name {
		t.Fatalf("release Deployment missing binding: %+v", app)
	}
	old := &appsv1.StatefulSet{ObjectMeta: *meta.DeepCopy(), Spec: appsv1.StatefulSetSpec{Replicas: ptr.To[int32](1)}}
	next := old.DeepCopy()
	old.Annotations = nil
	next.Spec.Replicas = ptr.To[int32](3)
	mutate("StatefulSet", next, old)
	if *next.Spec.Replicas != 1 || next.Annotations[desiredReplicasAnnotation] != "3" || next.Spec.Template.Annotations[api.GroupNameKey] != group.Name {
		t.Fatalf("binding disrupted existing replicas: %+v", next)
	}
	for _, suspend := range []bool{false, true} {
		job := &batchv1.Job{ObjectMeta: *meta.DeepCopy(), Spec: batchv1.JobSpec{Suspend: &suspend}}
		want := map[bool]string{true: "true", false: "false"}[suspend]
		mutate("Job", job, nil)
		if !*job.Spec.Suspend || job.Annotations[desiredSuspendAnnotation] != want || job.Annotations[api.GroupNameKey] != group.Name || job.Spec.Template.Annotations[api.GroupNameKey] != group.Name {
			t.Fatalf("release Job lost scheduling intent: %+v", job)
		}
	}
	hook := &batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: "hook", Namespace: ns, Labels: map[string]string{api.GroupNameKey: group.Name}, Annotations: map[string]string{"helm.sh/hook": "pre-install"}}}
	mutate("Job", hook, nil)
	if hook.Spec.Suspend != nil || hook.Annotations[api.GroupNameKey] != "" {
		t.Fatal("label-only Hook was queued")
	}
	plain := &appsv1.Deployment{ObjectMeta: *meta.DeepCopy(), Spec: appsv1.DeploymentSpec{Replicas: ptr.To[int32](2)}}
	plain.Annotations[api.GroupNameKey] = direct.Name
	mutate("Deployment", plain, nil)
	if *plain.Spec.Replicas != 2 || plain.Annotations[desiredReplicasAnnotation] != "" || plain.Spec.Template.Annotations[api.GroupNameKey] != "" {
		t.Fatalf("unlimited installation was scheduled: %+v", plain)
	}
	plain.Annotations[api.GroupNameKey] = "missing"
	raw, err := json.Marshal(plain)
	if err != nil {
		t.Fatal(err)
	}
	resp := m.Handle(t.Context(), admission.Request{AdmissionRequest: admissionv1.AdmissionRequest{
		Operation: admissionv1.Create, Kind: metav1.GroupVersionKind{Kind: "Deployment"}, Namespace: ns, Object: runtime.RawExtension{Raw: raw},
	}})
	if resp.Allowed {
		t.Fatal("explicit group binding must reference an existing AppGroup")
	}
}
