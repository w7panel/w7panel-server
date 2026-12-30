package webhook

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"strconv"
	"testing"

	jsonpatch "github.com/evanphx/json-patch/v5"
	"github.com/stretchr/testify/require"
	"github.com/w7panel/w7panel/common/service/k8s/appgroup"
	addon "github.com/w7panel/w7panel/k8s/pkg/apis/addon/v1alpha1"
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
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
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
	meta := metav1.ObjectMeta{Name: "web", Namespace: "default", UID: "current", Annotations: map[string]string{api.GroupNameKey: group.GroupName()}}
	template := corev1.PodTemplateSpec{ObjectMeta: metav1.ObjectMeta{Annotations: map[string]string{api.GroupNameKey: group.GroupName()}}, Spec: corev1.PodSpec{NodeSelector: map[string]string{"pool": "blue"}}}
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
		t.Fatal("a higher replica target requires the newly limited bandwidth")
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
	changed.Spec.Template.Annotations["kubernetes.io/egress-bandwidth"] = "1M"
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
				meta := metav1.ObjectMeta{Name: "worker", Namespace: "default", UID: "new", Annotations: map[string]string{api.GroupNameKey: group.GroupName()}}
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
			if !resp.Allowed || len(resp.Patches) != 0 {
				t.Fatalf("applying a reduction should leave the template alone: %v %s", resp.Result, patch)
			}
			expansion := update(3)
			if expansion.Allowed {
				t.Fatal("expansion without the required bandwidth was allowed")
			}
		})
	}
}

func TestAppGroupCreateAddsCleanupFinalizer(t *testing.T) {
	raw := []byte(`{"apiVersion":"w7panel.com/v1alpha1","kind":"AppGroup","metadata":{"name":"team.batch","labels":{"w7panel.com/namespace":"team","w7panel.com/resource-type":"batch"},"annotations":{"note":"keep"}},"spec":{}}`)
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
	require.Len(t, response.Patches, 1)
	require.Equal(t, "/metadata/finalizers", response.Patches[0].Path)
	require.Contains(t, string(patches), api.Finalizer)
}

func TestExistingJobCannotChangeAppGroup(t *testing.T) {
	m := NewResourceMutator(nil, nil)
	for _, old := range []string{"", "other"} {
		req := admission.Request{AdmissionRequest: admissionv1.AdmissionRequest{Operation: admissionv1.Update}}
		_, response := m.batchGroupForRequest(t.Context(), req, &metav1.ObjectMeta{Annotations: map[string]string{api.GroupNameKey: "render"}}, &metav1.ObjectMeta{Annotations: map[string]string{api.GroupNameKey: old}}, false, false)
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
	group.Spec.Scheduling.ResourceLimits = api.ResourceLimits{
		CoveredResources: []corev1.ResourceName{"ingress-bandwidth"}, Resources: corev1.ResourceList{"ingress-bandwidth": resource.MustParse("2M")},
	}
	if err := store.Update(t.Context(), group); err != nil {
		t.Fatal(err)
	}
	for _, n := range []int32{4, 0} {
		scale.Spec.Replicas = n
		raw, _ := json.Marshal(scale)
		response = mutator.handleGroupedScale(t.Context(), admission.Request{AdmissionRequest: admissionv1.AdmissionRequest{
			Namespace: "default", Name: "app", Resource: metav1.GroupVersionResource{Resource: "deployments"}, Operation: admissionv1.Update, Object: runtime.RawExtension{Raw: raw},
		}})
		if response.Allowed != (n == 0) {
			t.Fatalf("scale to %d with missing ingress limit: %+v", n, response.Result)
		}
		if err := store.Get(t.Context(), types.NamespacedName{Namespace: "default", Name: "app"}, deployment); err != nil {
			t.Fatal(err)
		}
		if (n == 4 && deployment.Annotations[desiredReplicasAnnotation] != "3") || (n == 0 && deployment.Annotations[desiredReplicasAnnotation] != "0") {
			t.Fatalf("wrong target after scale to %d: %v", n, deployment.Annotations)
		}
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
	group := &api.AppGroup{ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{api.ResourceTypeLabel: "batch", api.NamespaceLabel: "testing"}, Name: "testing.batch"}, Spec: api.AppGroupSpec{Scheduling: &api.SchedulingSpec{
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

func TestGroupedPodPreservesDeclaredAffinity(t *testing.T) {
	t.Setenv("LXCFS_ENABLED", "false")
	scheme := runtime.NewScheme()
	if err := api.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	group := &api.AppGroup{ObjectMeta: metav1.ObjectMeta{Name: "suite", Namespace: "team"},
		Spec: api.AppGroupSpec{Scheduling: &api.SchedulingSpec{PlacementStrategy: "binpack"}}}
	m := NewResourceMutator(fake.NewClientBuilder().WithScheme(scheme).WithObjects(group.ClusterCopy()).Build(), nil)
	for _, kind := range []string{"Job", "ReplicaSet", "StatefulSet", "DaemonSet"} {
		pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{
			Namespace: group.Namespace, Annotations: map[string]string{api.GroupNameKey: group.GroupName()},
			OwnerReferences: []metav1.OwnerReference{{Kind: kind, Controller: ptr.To(true)}},
		}, Spec: corev1.PodSpec{Affinity: &corev1.Affinity{NodeAffinity: &corev1.NodeAffinity{}}}}
		raw, err := json.Marshal(pod)
		if err != nil {
			t.Fatal(err)
		}
		response := m.Handle(t.Context(), admission.Request{AdmissionRequest: admissionv1.AdmissionRequest{
			Operation: admissionv1.Create, Kind: metav1.GroupVersionKind{Kind: "Pod"}, Namespace: group.Namespace, Object: runtime.RawExtension{Raw: raw},
		}})
		if !response.Allowed || len(response.Patches) != 0 {
			t.Fatalf("%s Pod placement was changed: %+v", kind, response)
		}
	}
}

func TestJobLimitsAcrossQueueStrategies(t *testing.T) {
	for _, strategy := range []string{"Disabled", "StrictFIFO", "BestEffortFIFO"} {
		t.Run(strategy, func(t *testing.T) {
			g, _, c, m := newQuotaDeployment(t)
			g.Spec.Scheduling.QueueingStrategy = strategy
			require.NoError(t, c.Update(t.Context(), g))
			job := &batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: "task", Namespace: "team", UID: "task",
				Annotations: map[string]string{api.GroupNameKey: g.GroupName()}}}
			job.Spec.Template.Spec.Containers = []corev1.Container{{Name: "worker", Image: "demo"}}
			job.Spec.Template.Spec.InitContainers = []corev1.Container{{Name: "init", Image: "demo"}}
			paused := job.DeepCopy()
			paused.Spec.Suspend = ptr.To(true)
			require.True(t, groupRequest(t, m, "Job", paused, nil).Allowed)
			resume := paused.DeepCopy()
			resume.Spec.Suspend = ptr.To(false)
			require.False(t, groupRequest(t, m, "Job", resume, paused).Allowed)
			require.False(t, groupRequest(t, m, "Job", job, nil).Allowed)
			require.NoError(t, c.Get(t.Context(), client.ObjectKeyFromObject(g), g))
			require.Empty(t, g.Annotations["w7panel.com/template-reservations"])
			g.Spec.Scheduling.ResourceLimits.CoveredResources = nil
			require.NoError(t, c.Update(t.Context(), g))
			require.True(t, groupRequest(t, m, "Job", job, nil).Allowed)
			require.False(t, ptr.Deref(job.Spec.Suspend, false))
		})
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
	if found, err := m.appGroup(ctx, ns, api.ClusterName(ns, name)); err != nil || found.Name != name || found.Namespace != ns {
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
	req.Operation = admissionv1.Update
	req.OldObject = raw(group)
	req.Object = raw(invalid)
	if m.Handle(ctx, req).Allowed {
		t.Fatal("namespace reassignment accepted")
	}
	req.Operation = admissionv1.Delete
	req.Object = runtime.RawExtension{}
	req.OldObject = raw(group)
	pvc := &corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Name: "data", Namespace: ns, Annotations: map[string]string{api.GroupNameKey: api.ClusterName(ns, name)}}}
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
	job := &batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: "done", Namespace: ns, Annotations: map[string]string{api.GroupNameKey: api.ClusterName(ns, name)}}, Spec: batchv1.JobSpec{Suspend: &paused}}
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
	meta := metav1.ObjectMeta{Name: "task", Namespace: "default", UID: "j1", Annotations: map[string]string{api.GroupNameKey: group.GroupName()}}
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
	resp := request("Job", job, increased)
	require.False(t, resp.Allowed)
	require.Contains(t, resp.Result.Message, "pods 配额不足")
	paused := job.DeepCopy()
	paused.Spec.Suspend = ptr.To(true)
	resp = request("Job", job, paused)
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
	cron := &batchv1.CronJob{ObjectMeta: meta, Spec: batchv1.CronJobSpec{JobTemplate: batchv1.JobTemplateSpec{ObjectMeta: metav1.ObjectMeta{Annotations: map[string]string{api.GroupNameKey: group.GroupName()}}, Spec: job.Spec}}}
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
	// A newly covered direction is required on creation, resume and expansion.
	stopped := cron.DeepCopy()
	stopped.Spec.Suspend = ptr.To(true)
	unchanged(request("CronJob", cron, stopped))
	for _, resp := range []admission.Response{
		request("Job", nil, job), request("Job", paused, job), request("Job", job, before),
		request("CronJob", nil, cron), request("CronJob", stopped, cron), request("CronJob", cron, scheduled),
	} {
		if resp.Allowed || !bytes.Contains([]byte(resp.Result.Message), []byte("kubernetes.io/egress-bandwidth")) {
			t.Fatalf("missing bandwidth was not rejected: %+v", resp.Result)
		}
	}
	changed := scheduled.DeepCopy()
	changed.Spec.JobTemplate.Spec.Template.Annotations = map[string]string{"kubernetes.io/egress-bandwidth": "1M"}
	unchanged(request("CronJob", cron, changed))
	if request("CronJob", changed, cron).Allowed {
		t.Fatal("removing a required bandwidth annotation was allowed")
	}
	for _, invalid := range []string{"bad", "-1M", "0"} {
		changed.Spec.JobTemplate.Spec.Template.Annotations["kubernetes.io/egress-bandwidth"] = invalid
		if request("CronJob", cron, changed).Allowed {
			t.Fatalf("invalid bandwidth %q accepted", invalid)
		}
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
	if template.Annotations[api.GroupNameKey] != group.GroupName() || len(template.Spec.Template.Spec.NodeSelector) != 1 || len(template.Spec.Template.Spec.Tolerations) != 0 {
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
	meta := metav1.ObjectMeta{Name: "web", Namespace: ns, Annotations: map[string]string{api.GroupNameKey: group.GroupName()}}
	template := corev1.PodTemplateSpec{Spec: corev1.PodSpec{Containers: []corev1.Container{{
		Name: "main", Resources: corev1.ResourceRequirements{Limits: corev1.ResourceList{"cpu": resource.MustParse("500m")}},
	}}}}
	app := &appsv1.Deployment{ObjectMeta: *meta.DeepCopy(), Spec: appsv1.DeploymentSpec{Template: template, Replicas: ptr.To[int32](2)}}
	mutate("Deployment", app, nil)
	mutate("Deployment", app, nil) // generic and group webhooks, stale informer
	require.Equal(t, "0", app.Spec.Strategy.RollingUpdate.MaxSurge.String())
	require.Equal(t, "1", app.Spec.Strategy.RollingUpdate.MaxUnavailable.String())
	if *app.Spec.Replicas != 0 || app.Annotations[desiredReplicasAnnotation] != "2" || app.Annotations[api.GroupNameKey] != group.GroupName() || app.Spec.Template.Annotations[api.GroupNameKey] != group.GroupName() {
		t.Fatalf("release Deployment missing binding: %+v", app)
	}
	podLevel := &appsv1.Deployment{ObjectMeta: *meta.DeepCopy(), Spec: appsv1.DeploymentSpec{Replicas: ptr.To[int32](2)}}
	podLevel.Spec.Template.Spec = corev1.PodSpec{
		Resources:      &corev1.ResourceRequirements{Limits: corev1.ResourceList{"cpu": resource.MustParse("500m")}},
		Containers:     []corev1.Container{{Name: "web"}},
		InitContainers: []corev1.Container{{Name: "setup"}},
	}
	mutate("Deployment", podLevel, nil)
	require.Zero(t, *podLevel.Spec.Replicas)
	require.EqualValues(t, 500, podLevel.Spec.Template.Spec.Resources.Limits.Cpu().MilliValue())
	old := &appsv1.StatefulSet{ObjectMeta: *meta.DeepCopy(), Spec: appsv1.StatefulSetSpec{Template: template, Replicas: ptr.To[int32](1)}}
	next := old.DeepCopy()
	old.Annotations = nil
	next.Spec.Replicas = ptr.To[int32](3)
	mutate("StatefulSet", next, old)
	if *next.Spec.Replicas != 1 || next.Annotations[desiredReplicasAnnotation] != "3" || next.Spec.Template.Annotations[api.GroupNameKey] != group.GroupName() {
		t.Fatalf("binding disrupted existing replicas: %+v", next)
	}
	for _, suspend := range []bool{false, true} {
		job := &batchv1.Job{ObjectMeta: *meta.DeepCopy(), Spec: batchv1.JobSpec{Template: template, Suspend: &suspend}}
		want := map[bool]string{true: "true", false: "false"}[suspend]
		mutate("Job", job, nil)
		if !*job.Spec.Suspend || job.Annotations[desiredSuspendAnnotation] != want || job.Annotations[api.GroupNameKey] != group.GroupName() || job.Spec.Template.Annotations[api.GroupNameKey] != group.GroupName() {
			t.Fatalf("release Job lost scheduling intent: %+v", job)
		}
	}
	hook := &batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: "hook", Namespace: ns, Labels: map[string]string{api.GroupNameKey: group.GroupName()}, Annotations: map[string]string{"helm.sh/hook": "pre-install"}}}
	mutate("Job", hook, nil)
	if hook.Spec.Suspend != nil || hook.Annotations[api.GroupNameKey] != "" {
		t.Fatal("label-only Hook was queued")
	}
	build := &batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: "build", Namespace: ns, Labels: map[string]string{
		api.GroupNameKey: group.GroupName(), "w7.cc/job-source": "appgroup",
	}}}
	build.Spec.Template.Labels = build.Labels
	mutate("Job", build, nil)
	if build.Spec.Suspend != nil || build.Annotations[api.GroupNameKey] != "" || build.Spec.Template.Annotations[api.GroupNameKey] != "" {
		t.Fatal("installation build should only carry application labels")
	}
	group.Status.Scheduling = &api.SchedulingStatus{Items: []api.AppGroupItem{{Kind: "Deployment", Name: "web", UID: "web", DesiredReplicas: 3, AdmittedReplicas: 1}}}
	stored := &api.AppGroup{}
	if err := live.Get(t.Context(), api.ClusterKey(ns, group.Name), stored); err != nil {
		t.Fatal(err)
	}
	stored.Status = group.Status
	if err := live.Update(t.Context(), stored); err != nil {
		t.Fatal(err)
	}
	activeJob := &batchv1.Job{ObjectMeta: *meta.DeepCopy(), Spec: batchv1.JobSpec{Template: template, Suspend: ptr.To(false)}}
	stoppedJob := activeJob.DeepCopy()
	stoppedJob.Annotations[addon.ResumeAnnotation] = `{"0":false}`
	stoppedJob.Spec.Suspend = ptr.To(true)
	mutate("Job", stoppedJob, activeJob)
	if !*stoppedJob.Spec.Suspend || stoppedJob.Annotations[desiredSuspendAnnotation] != "" {
		t.Fatal("installation suspension must not turn into a user pause")
	}
	resumedJob := activeJob.DeepCopy()
	mutate("Job", resumedJob, stoppedJob)
	if !*resumedJob.Spec.Suspend || resumedJob.Annotations[desiredSuspendAnnotation] != "false" {
		t.Fatal("resumed Job needs a new admission decision")
	}
	active := &appsv1.Deployment{ObjectMeta: *meta.DeepCopy(), Spec: appsv1.DeploymentSpec{Template: template, Replicas: ptr.To[int32](1)}}
	active.UID = "web"
	stopped := active.DeepCopy()
	stopped.Spec.Replicas = ptr.To[int32](0)
	stopped.Annotations[addon.ResumeAnnotation] = `{"0":1}`
	mutate("Deployment", stopped, active)
	if *stopped.Spec.Replicas != 0 || stopped.Annotations[desiredReplicasAnnotation] != "" {
		t.Fatal("suspension changed the requested replica count")
	}
	resumed := active.DeepCopy()
	mutate("Deployment", resumed, stopped)
	if *resumed.Spec.Replicas != 0 || resumed.Annotations[desiredReplicasAnnotation] != "" {
		t.Fatal("resume should let the scheduler re-admit the original target")
	}
	plain := &appsv1.Deployment{ObjectMeta: *meta.DeepCopy(), Spec: appsv1.DeploymentSpec{Replicas: ptr.To[int32](2)}}
	plain.Annotations[api.GroupNameKey] = direct.GroupName()
	mutate("Deployment", plain, nil)
	require.Nil(t, plain.Spec.Strategy.RollingUpdate)
	if *plain.Spec.Replicas != 2 || plain.Spec.Template.Annotations[api.GroupNameKey] != direct.GroupName() {
		t.Fatalf("unlimited installation must join the group without waiting: %+v", plain)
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

func TestBoundDeploymentReadsLiveGroupBeforeScaling(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := api.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	group := &api.AppGroup{ObjectMeta: metav1.ObjectMeta{Name: "suite", Namespace: "default"}, Spec: api.AppGroupSpec{Scheduling: &api.SchedulingSpec{ResourceLimits: api.ResourceLimits{
		CoveredResources: []corev1.ResourceName{corev1.ResourcePods}, Resources: corev1.ResourceList{corev1.ResourcePods: resource.MustParse("1")},
	}}}}
	cache := fake.NewClientBuilder().WithScheme(scheme).Build()
	live := fake.NewClientBuilder().WithScheme(scheme).WithObjects(group.ClusterCopy()).Build()
	m := NewResourceMutatorWithReader(cache, nil, live)
	d := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: "default", Annotations: map[string]string{api.GroupNameKey: group.GroupName()}}, Spec: appsv1.DeploymentSpec{Replicas: ptr.To[int32](1)}}
	update := func(n int32) admission.Response {
		old, _ := json.Marshal(d)
		next := d.DeepCopy()
		next.Spec.Replicas = &n
		current, _ := json.Marshal(next)
		return m.Handle(t.Context(), admission.Request{AdmissionRequest: admissionv1.AdmissionRequest{
			Namespace: d.Namespace, Kind: metav1.GroupVersionKind{Kind: "Deployment"}, Operation: admissionv1.Update,
			OldObject: runtime.RawExtension{Raw: old}, Object: runtime.RawExtension{Raw: current},
		}})
	}
	resp := update(3)
	patch, _ := json.Marshal(resp.Patches)
	if !resp.Allowed || !containsPatch(patch, "desired-replicas", "3") || !containsPatch(patch, "/spec/replicas", "1") {
		t.Fatalf("expansion skipped admission with empty cache: %+v", resp)
	}
	if err := live.Delete(t.Context(), group.ClusterCopy()); err != nil {
		t.Fatal(err)
	}
	if err := cache.Create(t.Context(), group.ClusterCopy()); err != nil {
		t.Fatal(err)
	}
	if update(3).Allowed || !update(0).Allowed || !update(1).Allowed {
		t.Fatal("a stale group must not authorize expansion or prevent cleanup")
	}
}

func TestDaemonSetPodUsesLiveAdmittedNodes(t *testing.T) {
	t.Setenv("LXCFS_ENABLED", "false")
	scheme := runtime.NewScheme()
	require.NoError(t, clientgoscheme.AddToScheme(scheme))
	if err := api.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	group := &api.AppGroup{ObjectMeta: metav1.ObjectMeta{Name: "suite", Namespace: "team"}, Spec: api.AppGroupSpec{
		Scheduling: &api.SchedulingSpec{ResourceLimits: api.ResourceLimits{CoveredResources: []corev1.ResourceName{"pods"}, Resources: corev1.ResourceList{"pods": resource.MustParse("1")}}},
	}, Status: api.AppGroupStatus{Scheduling: &api.SchedulingStatus{Items: []api.AppGroupItem{{Kind: "DaemonSet", Name: "agent", UID: "agent", AdmittedReplicas: 1, AdmittedNodes: []string{"a"}}}}}}
	cache := fake.NewClientBuilder().WithScheme(scheme).Build()
	ds := &appsv1.DaemonSet{ObjectMeta: metav1.ObjectMeta{Namespace: "team", Name: "agent", UID: "agent", Annotations: map[string]string{api.GroupNameKey: "team.suite"}}}
	live := fake.NewClientBuilder().WithScheme(scheme).WithObjects(group.ClusterCopy(), ds).Build()
	m := NewResourceMutatorWithReader(cache, nil, live)
	for _, node := range []string{"a", "b"} {
		pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{
			Namespace: "team", Annotations: map[string]string{api.GroupNameKey: "team.suite"},
			OwnerReferences: []metav1.OwnerReference{{Kind: "DaemonSet", Name: "agent", UID: "agent", Controller: ptr.To(true)}},
		}}
		// Kubernetes 的 DaemonSet 控制器在 Pod 调度前通过节点亲和性指定目标。
		pod.Spec.Affinity = &corev1.Affinity{NodeAffinity: &corev1.NodeAffinity{
			RequiredDuringSchedulingIgnoredDuringExecution: &corev1.NodeSelector{NodeSelectorTerms: []corev1.NodeSelectorTerm{{
				MatchFields: []corev1.NodeSelectorRequirement{{Key: "metadata.name", Operator: corev1.NodeSelectorOpIn, Values: []string{node}}},
			}}},
		}}
		data, err := json.Marshal(pod)
		if err != nil {
			t.Fatal(err)
		}
		resp := m.Handle(t.Context(), admission.Request{AdmissionRequest: admissionv1.AdmissionRequest{Operation: admissionv1.Create, Namespace: "team", Kind: metav1.GroupVersionKind{Kind: "Pod"}, Object: runtime.RawExtension{Raw: data}}})
		if resp.Allowed != (node == "a") {
			t.Fatalf("node=%s, allowed=%v, result=%v", node, resp.Allowed, resp.Result)
		}
	}
}

func TestRequiredLimitsAcrossWorkloads(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := api.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	group := &api.AppGroup{ObjectMeta: metav1.ObjectMeta{Name: "suite", Namespace: "team"}, Spec: api.AppGroupSpec{
		Install: &api.InstallSpec{Type: api.ZPK},
		Scheduling: &api.SchedulingSpec{ResourceLimits: api.ResourceLimits{
			CoveredResources: []corev1.ResourceName{"cpu", "memory", "ingress-bandwidth", "egress-bandwidth"},
			Resources:        corev1.ResourceList{"cpu": resource.MustParse("1"), "memory": resource.MustParse("1Gi"), "ingress-bandwidth": resource.MustParse("2M"), "egress-bandwidth": resource.MustParse("2M")},
		}},
	}}
	m := NewResourceMutator(fake.NewClientBuilder().WithScheme(scheme).WithObjects(group.ClusterCopy()).Build(), nil)
	meta := metav1.ObjectMeta{Name: "test", Namespace: "team", Annotations: map[string]string{api.GroupNameKey: "team.suite"}}
	for _, kind := range []string{"Deployment", "StatefulSet", "DaemonSet", "Job", "CronJob"} {
		t.Run(kind, func(t *testing.T) {
			template := corev1.PodTemplateSpec{ObjectMeta: metav1.ObjectMeta{
				Labels: map[string]string{api.GroupNameKey: "team.suite"}, Annotations: map[string]string{"kubernetes.io/egress-bandwidth": "1M"},
			}}
			template.Spec.Containers = []corev1.Container{{Name: "worker", Resources: corev1.ResourceRequirements{Requests: corev1.ResourceList{"cpu": resource.MustParse("100m")}}}}
			template.Spec.InitContainers = []corev1.Container{{Name: "init"}}
			create := func() admission.Response {
				var obj any
				switch kind {
				case "Deployment":
					obj = &appsv1.Deployment{ObjectMeta: meta, Spec: appsv1.DeploymentSpec{Template: template}}
				case "StatefulSet":
					obj = &appsv1.StatefulSet{ObjectMeta: meta, Spec: appsv1.StatefulSetSpec{Template: template}}
				case "DaemonSet":
					obj = &appsv1.DaemonSet{ObjectMeta: meta, Spec: appsv1.DaemonSetSpec{Template: template}}
				case "Job":
					obj = &batchv1.Job{ObjectMeta: meta, Spec: batchv1.JobSpec{Template: template}}
				case "CronJob":
					obj = &batchv1.CronJob{ObjectMeta: meta, Spec: batchv1.CronJobSpec{JobTemplate: batchv1.JobTemplateSpec{Spec: batchv1.JobSpec{Template: template}}}}
				}
				raw, _ := json.Marshal(obj)
				return m.Handle(t.Context(), admission.Request{AdmissionRequest: admissionv1.AdmissionRequest{
					Operation: admissionv1.Create, Namespace: "team", Kind: metav1.GroupVersionKind{Kind: kind}, Object: runtime.RawExtension{Raw: raw},
				}})
			}
			reject := func(field string) {
				t.Helper()
				resp := create()
				require.False(t, resp.Allowed)
				require.Contains(t, resp.Result.Message, field)
			}
			reject("limits.cpu")
			template.Spec.Resources = &corev1.ResourceRequirements{Limits: corev1.ResourceList{"cpu": resource.MustParse("500m")}}
			reject("limits.memory")
			template.Spec.Resources.Limits["memory"] = resource.MustParse("256Mi")
			reject("kubernetes.io/ingress-bandwidth")
			template.Annotations["kubernetes.io/ingress-bandwidth"] = "1M"
			if resp := create(); !resp.Allowed {
				t.Fatalf("valid template rejected: %+v", resp.Result)
			}
		})
	}
}

func TestHelmReleaseAdmission(t *testing.T) {
	const ns, release = "team", "suite"
	scheme := runtime.NewScheme()
	require.NoError(t, clientgoscheme.AddToScheme(scheme))
	require.NoError(t, api.AddToScheme(scheme))
	group := (&api.AppGroup{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: release}, Spec: api.AppGroupSpec{
		Scheduling: &api.SchedulingSpec{ResourceLimits: api.ResourceLimits{
			CoveredResources: []corev1.ResourceName{"pods"}, Resources: corev1.ResourceList{"pods": resource.MustParse("1")},
		}},
	}}).ClusterCopy()
	meta := metav1.ObjectMeta{Name: "web", Namespace: ns, UID: "web", Annotations: map[string]string{
		"meta.helm.sh/release-name": release, "meta.helm.sh/release-namespace": ns,
	}}
	web := &appsv1.Deployment{ObjectMeta: *meta.DeepCopy(), Spec: appsv1.DeploymentSpec{Replicas: ptr.To[int32](1)}}
	store := fake.NewClientBuilder().WithScheme(scheme).WithObjects(group, web).Build()
	m := NewResourceMutator(store, nil)
	mutate := func(kind string, obj, previous any) admission.Response {
		t.Helper()
		return groupRequest(t, m, kind, obj, previous)
	}
	app := web.DeepCopy()
	require.True(t, mutate("Deployment", app, nil).Allowed)
	require.Zero(t, *app.Spec.Replicas)
	require.Equal(t, "1", app.Annotations[desiredReplicasAnnotation])
	require.Equal(t, api.ClusterName(ns, release), app.Spec.Template.Annotations[api.GroupNameKey])
	require.True(t, mutate("Deployment", app, nil).Allowed)
	require.Equal(t, "1", app.Annotations[desiredReplicasAnnotation])
	changed := app.DeepCopy()
	changed.Annotations[api.SkipAppGroupScheduling] = "true"
	require.False(t, mutate("Deployment", changed, app).Allowed)
	for _, key := range []string{api.GroupNameKey, "meta.helm.sh/release-name"} {
		changed = app.DeepCopy()
		changed.Annotations[key] = "elsewhere"
		require.False(t, mutate("Deployment", changed, app).Allowed)
	}
	stateful := &appsv1.StatefulSet{ObjectMeta: *meta.DeepCopy(), Spec: appsv1.StatefulSetSpec{Replicas: ptr.To[int32](2)}}
	delete(stateful.Annotations, "meta.helm.sh/release-namespace")
	require.True(t, mutate("StatefulSet", stateful, nil).Allowed)
	require.Zero(t, *stateful.Spec.Replicas)
	require.Equal(t, api.ClusterName(ns, release), stateful.Spec.Template.Annotations[api.GroupNameKey])
	daemon := &appsv1.DaemonSet{ObjectMeta: *meta.DeepCopy()}
	require.True(t, mutate("DaemonSet", daemon, nil).Allowed)
	require.Equal(t, api.ClusterName(ns, release), daemon.Spec.Template.Annotations[api.GroupNameKey])
	scale := &autoscalingv1.Scale{Spec: autoscalingv1.ScaleSpec{Replicas: 4}}
	require.True(t, mutate("Scale", scale, &autoscalingv1.Scale{}).Allowed)
	require.EqualValues(t, 1, scale.Spec.Replicas)
	require.NoError(t, store.Get(t.Context(), types.NamespacedName{Namespace: ns, Name: meta.Name}, web))
	require.Equal(t, "4", web.Annotations[desiredReplicasAnnotation])

	cron := &batchv1.CronJob{ObjectMeta: *meta.DeepCopy()}
	require.True(t, mutate("CronJob", cron, nil).Allowed)
	require.Empty(t, cron.Spec.JobTemplate.Annotations[api.GroupNameKey])
	require.Equal(t, release, cron.Spec.JobTemplate.Annotations["meta.helm.sh/release-name"])
	job := &batchv1.Job{ObjectMeta: *meta.DeepCopy()}
	// 归组只取决于归属注解和制品写入的跳过标记。
	job.Annotations["helm.sh/hook"] = "test"
	job.Labels = map[string]string{"w7panel.com/build-image": "true"}
	require.True(t, mutate("Job", job, nil).Allowed)
	require.True(t, *job.Spec.Suspend)
	require.Equal(t, "false", job.Annotations[desiredSuspendAnnotation])
	require.Equal(t, api.ClusterName(ns, release), job.Spec.Template.Annotations[api.GroupNameKey])
	require.True(t, mutate("Job", job, nil).Allowed)
	require.Equal(t, "false", job.Annotations[desiredSuspendAnnotation])
	for key, value := range map[string]string{
		"meta.helm.sh/release-name": "missing", "meta.helm.sh/release-namespace": "other",
		api.SkipAppGroupScheduling: "true",
	} {
		unbound := &batchv1.Job{ObjectMeta: *meta.DeepCopy()}
		unbound.Annotations[key] = value
		resp := mutate("Job", unbound, nil)
		require.True(t, resp.Allowed, key)
		require.Empty(t, resp.Patches, key)
	}
	explicit := &batchv1.Job{ObjectMeta: *meta.DeepCopy()}
	explicit.Annotations[api.GroupNameKey] = "missing"
	require.False(t, mutate("Job", explicit, nil).Allowed)
	pod := &corev1.Pod{ObjectMeta: *meta.DeepCopy()}
	require.False(t, mutate("Pod", pod, nil).Allowed)
	pod.Annotations[api.SkipAppGroupScheduling] = "true"
	require.True(t, mutate("Pod", pod, nil).Allowed)
}

func groupRequest(t *testing.T, m *ResourceMutator, kind string, obj, old any) admission.Response {
	t.Helper()
	raw, err := json.Marshal(obj)
	require.NoError(t, err)
	req := admissionv1.AdmissionRequest{Operation: admissionv1.Create, Namespace: "team", Kind: metav1.GroupVersionKind{Kind: kind}, Object: runtime.RawExtension{Raw: raw}}
	if old != nil {
		req.Operation = admissionv1.Update
		req.OldObject.Raw, err = json.Marshal(old)
		require.NoError(t, err)
	}
	if kind == "Scale" {
		req.Resource.Resource = "deployments"
		req.Name = "web"
	}
	resp := m.Handle(t.Context(), admission.Request{AdmissionRequest: req})
	if resp.Allowed && len(resp.Patches) > 0 {
		data, err := json.Marshal(resp.Patches)
		require.NoError(t, err)
		patch, err := jsonpatch.DecodePatch(data)
		require.NoError(t, err)
		out, err := patch.Apply(raw)
		require.NoError(t, err)
		// 补丁结果是完整对象。复用旧切片会让空 NodeSelectorTerm 残留已删除的匹配条件。
		reflect.ValueOf(obj).Elem().SetZero()
		require.NoError(t, json.Unmarshal(out, obj))
	}
	return resp
}

func TestInactiveTemplateAdmission(t *testing.T) {
	scheme := runtime.NewScheme()
	require.NoError(t, api.AddToScheme(scheme))
	group := (&api.AppGroup{ObjectMeta: metav1.ObjectMeta{Name: "suite", Namespace: "team"}, Spec: api.AppGroupSpec{Scheduling: &api.SchedulingSpec{ResourceLimits: api.ResourceLimits{
		CoveredResources: []corev1.ResourceName{"cpu", "egress-bandwidth"}, Resources: corev1.ResourceList{"cpu": resource.MustParse("1"), "egress-bandwidth": resource.MustParse("2M")},
	}}}}).ClusterCopy()
	m := NewResourceMutator(fake.NewClientBuilder().WithScheme(scheme).WithObjects(group).Build(), nil)
	template := corev1.PodTemplateSpec{ObjectMeta: metav1.ObjectMeta{Annotations: map[string]string{api.GroupNameKey: "team.suite"}}, Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "run"}}}}
	meta := metav1.ObjectMeta{Name: "task", Namespace: "team"}
	job := &batchv1.Job{ObjectMeta: meta, Spec: batchv1.JobSpec{Suspend: ptr.To(true), Template: template}}
	require.True(t, groupRequest(t, m, "Job", job, nil).Allowed)
	require.Equal(t, "true", job.Annotations[desiredSuspendAnnotation])
	resume := job.DeepCopy()
	resume.Spec.Suspend = ptr.To(false)
	require.False(t, groupRequest(t, m, "Job", resume, job).Allowed)
	queued := job.DeepCopy()
	queued.Annotations[desiredSuspendAnnotation] = "false"
	require.False(t, groupRequest(t, m, "Job", queued, nil).Allowed)
	queued.Spec.Parallelism = ptr.To[int32](0)
	require.True(t, groupRequest(t, m, "Job", queued, nil).Allowed)
	next := queued.DeepCopy()
	next.Spec.Parallelism = ptr.To[int32](1)
	require.False(t, groupRequest(t, m, "Job", next, queued).Allowed)
	cron := &batchv1.CronJob{ObjectMeta: meta, Spec: batchv1.CronJobSpec{Suspend: ptr.To(true), JobTemplate: batchv1.JobTemplateSpec{Spec: batchv1.JobSpec{Template: template}}}}
	require.True(t, groupRequest(t, m, "CronJob", cron, nil).Allowed)
	require.Equal(t, "team.suite", cron.Spec.JobTemplate.Annotations[api.GroupNameKey])
	run := cron.DeepCopy()
	run.Spec.Suspend = ptr.To(false)
	require.False(t, groupRequest(t, m, "CronJob", run, cron).Allowed)
	for _, kind := range []string{"Deployment", "StatefulSet"} {
		app := &appsv1.Deployment{ObjectMeta: meta, Spec: appsv1.DeploymentSpec{Replicas: ptr.To[int32](0), Template: *template.DeepCopy()}}
		require.True(t, groupRequest(t, m, kind, app, nil).Allowed, kind)
		require.Equal(t, "0", app.Annotations[desiredReplicasAnnotation])
		start := app.DeepCopy()
		start.Spec.Replicas = ptr.To[int32](1)
		require.False(t, groupRequest(t, m, kind, start, app).Allowed, kind)
		start.Spec.Template.Spec.Resources = &corev1.ResourceRequirements{Limits: corev1.ResourceList{"cpu": resource.MustParse("1")}}
		require.False(t, groupRequest(t, m, kind, start, app).Allowed, kind)
		start.Spec.Template.Annotations["kubernetes.io/egress-bandwidth"] = "1M"
		require.True(t, groupRequest(t, m, kind, start, app).Allowed, kind)
		require.Zero(t, *start.Spec.Replicas)
		require.Equal(t, "1", start.Annotations[desiredReplicasAnnotation])
		bad := app.DeepCopy()
		bad.Spec.Template.Annotations["kubernetes.io/egress-bandwidth"] = "bad"
		require.False(t, groupRequest(t, m, kind, bad, nil).Allowed)
	}
}

func TestPodAdmissionSharesControllerSlots(t *testing.T) {
	t.Setenv("LXCFS_ENABLED", "false")
	scheme := runtime.NewScheme()
	require.NoError(t, clientgoscheme.AddToScheme(scheme))
	require.NoError(t, api.AddToScheme(scheme))
	meta := func(name string) metav1.ObjectMeta {
		return metav1.ObjectMeta{Namespace: "team", Name: name, UID: types.UID(name), Labels: map[string]string{"app": "test"}}
	}
	owned := func(name, kind, parent string) metav1.ObjectMeta {
		obj := meta(name)
		obj.OwnerReferences = []metav1.OwnerReference{{Kind: kind, Name: parent, UID: types.UID(parent), Controller: ptr.To(true)}}
		return obj
	}
	for _, kind := range []string{"Deployment", "StatefulSet", "Job", "DaemonSet"} {
		t.Run(kind, func(t *testing.T) {
			group := (&api.AppGroup{ObjectMeta: meta("suite"), Spec: api.AppGroupSpec{Scheduling: &api.SchedulingSpec{ResourceLimits: api.ResourceLimits{
				CoveredResources: []corev1.ResourceName{"pods"}, Resources: corev1.ResourceList{"pods": resource.MustParse("1")},
			}}}}).ClusterCopy()
			item := api.AppGroupItem{Kind: kind, Name: "web", UID: "web", AdmittedReplicas: 1, AdmittedNodes: []string{"a"}}
			group.Status.Scheduling = &api.SchedulingStatus{Items: []api.AppGroupItem{item}}
			template := corev1.PodTemplateSpec{ObjectMeta: metav1.ObjectMeta{Annotations: map[string]string{api.GroupNameKey: "team.suite"}}}
			selector := &metav1.LabelSelector{MatchLabels: map[string]string{"app": "test"}}
			builder := fake.NewClientBuilder().WithScheme(scheme).WithObjects(group)
			old := &corev1.Pod{ObjectMeta: owned("prior", kind, "web"), Status: corev1.PodStatus{Phase: corev1.PodRunning}}
			pod := &corev1.Pod{ObjectMeta: owned("next", kind, "web")}
			switch kind {
			case "Deployment":
				builder.WithObjects(&appsv1.Deployment{ObjectMeta: meta("web"), Spec: appsv1.DeploymentSpec{Selector: selector, Template: template}},
					&appsv1.ReplicaSet{ObjectMeta: owned("v1", "Deployment", "web")}, &appsv1.ReplicaSet{ObjectMeta: owned("v2", "Deployment", "web")})
				old.ObjectMeta = owned("prior", "ReplicaSet", "v1")
				pod.ObjectMeta = owned("next", "ReplicaSet", "v2")
			case "StatefulSet":
				builder.WithObjects(&appsv1.StatefulSet{ObjectMeta: meta("web"), Spec: appsv1.StatefulSetSpec{Selector: selector, Template: template}})
			case "Job":
				builder.WithObjects(&batchv1.Job{ObjectMeta: meta("web"), Spec: batchv1.JobSpec{Selector: selector, Template: template}})
			case "DaemonSet":
				builder.WithObjects(&appsv1.DaemonSet{ObjectMeta: meta("web"), Spec: appsv1.DaemonSetSpec{Selector: selector, Template: template}})
				pod.Spec.NodeName, old.Spec.NodeName = "a", "a"
			}
			pod.Annotations = template.Annotations
			old.Annotations = template.Annotations
			old.Finalizers = []string{"example.com/hold"}
			live := builder.WithObjects(old, &corev1.Pod{ObjectMeta: owned("unrelated", kind, "other")}).Build()
			m := NewResourceMutatorWithReader(fake.NewClientBuilder().WithScheme(scheme).Build(), nil, live)
			check := func(want bool) {
				t.Helper()
				resp := groupRequest(t, m, "Pod", pod, nil)
				require.Equal(t, want, resp.Allowed, "%v", resp.Result)
			}
			check(false)
			require.NoError(t, live.Delete(t.Context(), old))
			check(false)
			require.NoError(t, live.Get(t.Context(), types.NamespacedName{Name: old.Name, Namespace: old.Namespace}, old))
			old.Status.Phase = corev1.PodSucceeded
			require.NoError(t, live.Status().Update(t.Context(), old))
			check(true)
			pod.OwnerReferences[0].UID = "replaced"
			check(false)
		})
	}
}

func TestGroupScopeNamespaceLabel(t *testing.T) {
	mutator := NewResourceMutator(nil, nil)
	for _, kind := range []string{"AppGroup", "Workload"} {
		t.Run(kind, func(t *testing.T) {
			object := func(namespace string) runtime.RawExtension {
				meta := metav1.PartialObjectMetadata{
					TypeMeta:   metav1.TypeMeta{APIVersion: "w7panel.com/v1alpha1", Kind: kind},
					ObjectMeta: metav1.ObjectMeta{Name: "w7ns.k3k-admin.seller-demo-94d075a67043", Labels: map[string]string{api.NamespaceLabel: namespace}},
				}
				raw, err := json.Marshal(meta)
				require.NoError(t, err)
				return runtime.RawExtension{Raw: raw}
			}
			req := admission.Request{AdmissionRequest: admissionv1.AdmissionRequest{
				Kind:      metav1.GroupVersionKind{Group: "w7panel.com", Version: "v1alpha1", Kind: kind},
				Operation: admissionv1.Create, Object: object("k3k-admin"),
			}}
			require.True(t, mutator.Handle(t.Context(), req).Allowed)
			for _, ns := range []string{"", "BAD.NS"} {
				invalid := req
				invalid.Object = object(ns)
				require.False(t, mutator.Handle(t.Context(), invalid).Allowed)
			}
			req.Operation = admissionv1.Update
			req.OldObject = req.Object
			response := mutator.Handle(t.Context(), req)
			require.True(t, response.Allowed)
			require.Empty(t, response.Patches)
			req.Object = object("other")
			require.False(t, mutator.Handle(t.Context(), req).Allowed)
		})
	}
}

func newQuotaDeployment(t *testing.T) (*api.AppGroup, *appsv1.Deployment, client.WithWatch, *ResourceMutator) {
	t.Setenv("LXCFS_ENABLED", "false")
	s := runtime.NewScheme()
	require.NoError(t, clientgoscheme.AddToScheme(s))
	require.NoError(t, api.AddToScheme(s))
	g := (&api.AppGroup{ObjectMeta: metav1.ObjectMeta{Name: "q", Namespace: "team", UID: "g"}, Spec: api.AppGroupSpec{Scheduling: &api.SchedulingSpec{ResourceLimits: api.ResourceLimits{CoveredResources: []corev1.ResourceName{"cpu"}, Resources: corev1.ResourceList{"cpu": resource.MustParse("1")}}}}}).ClusterCopy()
	g.Status.Scheduling = &api.SchedulingStatus{Items: []api.AppGroupItem{{Kind: "Deployment", Name: "web", UID: "web", AdmittedReplicas: 1, DesiredReplicas: 1, Phase: "Admitted"}}}
	d := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: "team", UID: "web", Annotations: map[string]string{api.GroupNameKey: "team.q"}}, Spec: appsv1.DeploymentSpec{Replicas: ptr.To[int32](1), Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": "web"}}}}
	d.Spec.Template.Annotations = map[string]string{api.GroupNameKey: "team.q"}
	d.Spec.Template.Labels = map[string]string{"app": "web"}
	d.Spec.Template.Spec.Containers = []corev1.Container{{Name: "main", Image: "demo", Resources: corev1.ResourceRequirements{Limits: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("500m")}}}}
	c := fake.NewClientBuilder().WithScheme(s).WithObjects(g, d).Build()
	return g, d, c, NewResourceMutator(c, nil)
}

func TestRunningTemplateQuota(t *testing.T) {
	g, d, c, m := newQuotaDeployment(t)
	g.Status.Scheduling.Resources = &api.ResourceUsage{Allocated: corev1.ResourceList{"cpu": resource.MustParse("800m")}, Remaining: corev1.ResourceList{"cpu": resource.MustParse("200m")}}
	require.NoError(t, c.Update(t.Context(), g))
	for _, tt := range []struct {
		cpu     string
		allowed bool
	}{{"2", false}, {"701m", false}, {"700m", true}, {"250m", true}} {
		next := d.DeepCopy()
		next.Spec.Template.Spec.Containers[0].Resources.Limits["cpu"] = resource.MustParse(tt.cpu)
		resp := groupRequest(t, m, "Deployment", next, d)
		require.Equal(t, tt.allowed, resp.Allowed, tt.cpu)
	}
	pod := deploymentChild(t, c, d)
	pod.Spec.Containers[0].Resources.Limits["cpu"] = resource.MustParse("2")
	require.False(t, groupRequest(t, m, "Pod", pod, nil).Allowed)
	pod.Spec.Containers[0].Resources.Limits["cpu"] = resource.MustParse("500m")
	require.True(t, groupRequest(t, m, "Pod", pod, nil).Allowed)
}

func deploymentChild(t *testing.T, c client.Client, d *appsv1.Deployment) *corev1.Pod {
	t.Helper()
	rs := &appsv1.ReplicaSet{ObjectMeta: metav1.ObjectMeta{Name: "web-v2", Namespace: d.Namespace, UID: "rs",
		OwnerReferences: []metav1.OwnerReference{{Kind: "Deployment", UID: d.UID, Name: d.Name, Controller: ptr.To(true)}}}}
	require.NoError(t, c.Create(t.Context(), rs))
	template := d.Spec.Template.DeepCopy()
	p := &corev1.Pod{ObjectMeta: template.ObjectMeta, Spec: template.Spec}
	p.Name, p.Namespace = "next", d.Namespace
	p.OwnerReferences = []metav1.OwnerReference{{Kind: "ReplicaSet", Name: rs.Name, UID: rs.UID, Controller: ptr.To(true)}}
	return p
}

func TestScaleRequiresCurrentIdentity(t *testing.T) {
	_, d, c, m := newQuotaDeployment(t)
	for _, metadata := range []metav1.ObjectMeta{
		{UID: "previous", ResourceVersion: d.ResourceVersion},
		{UID: d.UID, ResourceVersion: "stale"},
	} {
		scale := &autoscalingv1.Scale{ObjectMeta: metadata, Spec: autoscalingv1.ScaleSpec{Replicas: 2}}
		old := scale.DeepCopy()
		old.Spec.Replicas = 1
		require.False(t, groupRequest(t, m, "Scale", scale, old).Allowed)
		require.NoError(t, c.Get(t.Context(), client.ObjectKeyFromObject(d), d))
		require.Empty(t, d.Annotations[desiredReplicasAnnotation])
	}
}

func TestScaleConcurrentTargetChange(t *testing.T) {
	_, d, c, m := newQuotaDeployment(t)
	require.NoError(t, c.Get(t.Context(), client.ObjectKeyFromObject(d), d))
	old := &autoscalingv1.Scale{ObjectMeta: metav1.ObjectMeta{UID: d.UID, ResourceVersion: d.ResourceVersion}, Spec: autoscalingv1.ScaleSpec{Replicas: 1}}
	next := old.DeepCopy()
	next.Spec.Replicas = -1
	require.False(t, groupRequest(t, m, "Scale", next, old).Allowed)
	// 模拟另一个请求在 Webhook 读完父对象、提交 Patch 之前写入了目标。
	m.client = interceptor.NewClient(c, interceptor.Funcs{
		Patch: func(ctx context.Context, store client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
			d.Annotations[desiredReplicasAnnotation] = "3"
			require.NoError(t, store.Update(ctx, d))
			return store.Patch(ctx, obj, patch, opts...)
		},
	})
	next.Spec.Replicas = 2
	response := groupRequest(t, m, "Scale", next, old)
	require.False(t, response.Allowed)
	require.EqualValues(t, http.StatusConflict, response.Result.Code)
	require.NoError(t, c.Get(t.Context(), client.ObjectKeyFromObject(d), d))
	require.Equal(t, "3", d.Annotations[desiredReplicasAnnotation])
}

func TestHelmPodAfterGroupDeletion(t *testing.T) {
	g, d, c, m := newQuotaDeployment(t)
	d.Annotations = map[string]string{"meta.helm.sh/release-name": "q"}
	d.Spec.Template.Annotations = nil
	require.True(t, groupRequest(t, m, "Deployment", d, nil).Allowed)
	require.Equal(t, "team.q", d.Spec.Template.Annotations[api.GroupNameKey])
	require.NoError(t, c.Update(t.Context(), d))
	p := deploymentChild(t, c, d)
	require.NoError(t, c.Delete(t.Context(), g))
	require.True(t, groupRequest(t, m, "Pod", p, nil).Allowed)
	bad := p.DeepCopy()
	bad.OwnerReferences[0].UID = "previous"
	require.False(t, groupRequest(t, m, "Pod", bad, nil).Allowed)
	d.Annotations[api.GroupNameKey] = "team.q"
	require.NoError(t, c.Update(t.Context(), d))
	require.False(t, groupRequest(t, m, "Pod", p, nil).Allowed)
}

func TestManualScaleCancelsPendingReplicas(t *testing.T) {
	g, d, c, m := newQuotaDeployment(t)
	r := &appgroup.Reconciler{Client: c}
	run := func() {
		for range 7 {
			_, err := r.Reconcile(t.Context(), ctrl.Request{NamespacedName: client.ObjectKeyFromObject(g)})
			require.NoError(t, err)
		}
		for _, o := range []client.Object{g, d} {
			require.NoError(t, c.Get(t.Context(), client.ObjectKeyFromObject(o), o))
		}
	}
	change := func(n int32) {
		next := d.DeepCopy()
		next.Spec.Replicas = ptr.To(n)
		next.Annotations[desiredReplicasAnnotation] = strconv.Itoa(int(n))
		resp := groupRequest(t, m, "Deployment", next, d)
		require.True(t, resp.Allowed)
		require.NoError(t, c.Update(t.Context(), next))
		run()
	}
	change(3)
	require.EqualValues(t, 2, *d.Spec.Replicas)

	require.EqualValues(t, 3, g.Status.Scheduling.Items[0].DesiredReplicas)
	change(2)
	require.EqualValues(t, 2, g.Status.Scheduling.Items[0].DesiredReplicas)

	g.Spec.Scheduling.ResourceLimits.Resources["cpu"] = resource.MustParse("2")
	require.NoError(t, c.Update(t.Context(), g))
	run()

	require.EqualValues(t, 2, *d.Spec.Replicas)
}

func TestCronJobPredatingGroup(t *testing.T) {
	g, d, c, m := newQuotaDeployment(t)
	require.NoError(t, c.Delete(t.Context(), g))
	cron := &batchv1.CronJob{ObjectMeta: metav1.ObjectMeta{Namespace: "team", Name: "nightly", UID: "cron", Annotations: map[string]string{"meta.helm.sh/release-name": "q"}}}
	cron.Spec.Schedule = "* * * * *"
	cron.Spec.JobTemplate.Spec.Template = d.Spec.Template
	cron.Spec.JobTemplate.Spec.Template.Annotations = nil
	cron.Spec.JobTemplate.Spec.Template.Spec.RestartPolicy = "Never"
	resp := groupRequest(t, m, "CronJob", cron, nil)
	require.True(t, resp.Allowed)
	require.NoError(t, c.Create(t.Context(), cron))
	g.ResourceVersion = ""
	g.Status.Scheduling = nil
	g.Spec.Scheduling.ResourceLimits.Resources["cpu"] = resource.MustParse("500m")
	require.NoError(t, c.Create(t.Context(), g))
	r := &appgroup.Reconciler{Client: c}
	run := func() {
		for range 7 {
			_, err := r.Reconcile(t.Context(), ctrl.Request{NamespacedName: client.ObjectKeyFromObject(g)})
			require.NoError(t, err)
		}
		for _, o := range []client.Object{g, cron} {
			require.NoError(t, c.Get(t.Context(), client.ObjectKeyFromObject(o), o))
		}
	}
	run()
	require.Zero(t, g.Status.Scheduling.Resources.Remaining.Cpu().Sign())

	j := &batchv1.Job{ObjectMeta: metav1.ObjectMeta{Namespace: "team", Name: "nightly-1", UID: "job-1", Annotations: cron.Spec.JobTemplate.Annotations, OwnerReferences: []metav1.OwnerReference{{Kind: "CronJob", Name: "nightly", UID: "cron", Controller: ptr.To(true)}}}, Spec: cron.Spec.JobTemplate.Spec}
	stale := j.DeepCopy()
	stale.OwnerReferences[0].UID = "previous"
	require.Empty(t, groupRequest(t, m, "Job", stale, nil).Patches)
	skipped := j.DeepCopy()
	skipped.Annotations = map[string]string{api.SkipAppGroupScheduling: "true"}
	require.Empty(t, groupRequest(t, m, "Job", skipped, nil).Patches)
	resp = groupRequest(t, m, "Job", j, nil)
	require.Equal(t, "team.q", j.Spec.Template.Annotations[api.GroupNameKey])
	require.True(t, resp.Allowed)
	require.NoError(t, c.Create(t.Context(), j))
	run()
	require.NoError(t, c.Get(t.Context(), client.ObjectKeyFromObject(j), j))

	require.True(t, ptr.Deref(j.Spec.Suspend, false))
	item := schedulingItem(g, "Job", j.Name, j.UID)
	require.NotNil(t, item)
	require.Equal(t, "Queued", item.Phase)
	g.Spec.Scheduling.ResourceLimits.Resources["cpu"] = resource.MustParse("1")
	require.NoError(t, c.Update(t.Context(), g))
	run()
	require.NoError(t, c.Get(t.Context(), client.ObjectKeyFromObject(j), j))
	require.False(t, ptr.Deref(j.Spec.Suspend, false))
}

func TestSystemDiskScaleOut(t *testing.T) {
	for _, tt := range []struct {
		name, volume, allocated, remaining, pending string
		admitted                                    int32
	}{
		{"shared", "data", "2Gi", "3Gi", "0", 3},
		{"per-replica", "", "4Gi", "1Gi", "2Gi", 2},
	} {
		t.Run(tt.name, func(t *testing.T) {
			g, d, c, m := newQuotaDeployment(t)
			const disk = appgroup.ResourceRootfsDiskSize
			g.Spec.Scheduling.ResourceLimits = api.ResourceLimits{CoveredResources: []corev1.ResourceName{disk}, Resources: corev1.ResourceList{disk: resource.MustParse("5Gi")}}
			require.NoError(t, c.Update(t.Context(), g))
			d.Spec.Template.Annotations["sysrunc.io/rootfs-disk-size"] = "2Gi"
			if tt.volume != "" {
				d.Spec.Template.Annotations["sysrunc.io/rootfs-disk-volume"] = tt.volume
			}
			require.NoError(t, c.Update(t.Context(), d))
			next := d.DeepCopy()
			next.Spec.Replicas = ptr.To[int32](3)
			next.Annotations[desiredReplicasAnnotation] = "3"
			require.True(t, groupRequest(t, m, "Deployment", next, d).Allowed)
			require.EqualValues(t, 1, *next.Spec.Replicas)
			require.NoError(t, c.Update(t.Context(), next))
			r := &appgroup.Reconciler{Client: c}
			for range 7 {
				_, err := r.Reconcile(t.Context(), ctrl.Request{NamespacedName: client.ObjectKeyFromObject(g)})
				require.NoError(t, err)
			}
			require.NoError(t, c.Get(t.Context(), client.ObjectKeyFromObject(d), d))
			require.NoError(t, c.Get(t.Context(), client.ObjectKeyFromObject(g), g))
			require.Equal(t, tt.admitted, *d.Spec.Replicas)
			require.EqualValues(t, 3, g.Status.Scheduling.Items[0].DesiredReplicas)
			usage := g.Status.Scheduling.Resources
			require.Zero(t, usage.Allocated.Name(appgroup.ResourceRootfsDiskSize, resource.BinarySI).Cmp(resource.MustParse(tt.allocated)))
			require.Zero(t, usage.Remaining.Name(appgroup.ResourceRootfsDiskSize, resource.BinarySI).Cmp(resource.MustParse(tt.remaining)))
			require.Zero(t, usage.Pending.Name(appgroup.ResourceRootfsDiskSize, resource.BinarySI).Cmp(resource.MustParse(tt.pending)))
		})
	}
}

func TestSharedVolumeTemplateIncrease(t *testing.T) {
	g, d, c, m := newQuotaDeployment(t)
	const disk = appgroup.ResourceRootfsDiskSize
	const size = "sysrunc.io/rootfs-disk-size"
	const volume = "sysrunc.io/rootfs-disk-volume"
	g.Spec.Scheduling.ResourceLimits = api.ResourceLimits{CoveredResources: []corev1.ResourceName{disk}, Resources: corev1.ResourceList{disk: resource.MustParse("5Gi")}}
	g.Status.Scheduling.Resources = &api.ResourceUsage{Allocated: corev1.ResourceList{disk: resource.MustParse("5Gi")}, Remaining: corev1.ResourceList{disk: resource.MustParse("0")}}
	d.Spec.Template.Annotations[volume] = "data"
	d.Spec.Template.Annotations[size] = "2Gi"
	require.NoError(t, c.Update(t.Context(), d))
	peer := d.DeepCopy()
	peer.Name, peer.UID, peer.ResourceVersion = "peer", "peer", ""
	peer.Spec.Template.Annotations[size] = "5Gi"
	require.NoError(t, c.Create(t.Context(), peer))
	g.Status.Scheduling.Items = append(g.Status.Scheduling.Items, api.AppGroupItem{Kind: "Deployment", Name: "peer", UID: "peer", AdmittedReplicas: 1})
	require.NoError(t, c.Update(t.Context(), g))
	for _, tt := range []struct {
		name, capacity string
		allowed        bool
	}{
		{"data", "4Gi", true}, {"data", "5Gi", true}, {"data", "6Gi", false}, {"other", "1Gi", false},
	} {
		next := d.DeepCopy()
		next.Spec.Template.Annotations[size] = tt.capacity
		next.Spec.Template.Annotations[volume] = tt.name
		resp := groupRequest(t, m, "Deployment", next, d)
		require.Equal(t, tt.allowed, resp.Allowed, "%s %s", tt.name, tt.capacity)
	}
	// 即使剩余容量足够，也不能为已有的共享容量再创建一笔临时预留。
	g.Spec.Scheduling.ResourceLimits.Resources[disk] = resource.MustParse("7Gi")
	g.Status.Scheduling.Resources.Remaining[disk] = resource.MustParse("2Gi")
	require.NoError(t, c.Update(t.Context(), g))
	next := d.DeepCopy()
	next.Spec.Template.Annotations[size] = "4Gi"
	require.True(t, groupRequest(t, m, "Deployment", next, d).Allowed)
	require.NoError(t, c.Get(t.Context(), client.ObjectKeyFromObject(g), g))
	require.Empty(t, g.Annotations["w7panel.com/template-reservations"])
}

func TestLegacyHelmPodAndScaleRequireLimits(t *testing.T) {
	_, d, c, m := newQuotaDeployment(t)
	d.Spec.Template.Spec.Containers[0].Resources.Limits = nil
	d.Spec.Template.Annotations = nil
	d.Annotations = map[string]string{"meta.helm.sh/release-name": "q"}
	require.NoError(t, c.Update(t.Context(), d))
	pod := deploymentChild(t, c, d)
	require.False(t, groupRequest(t, m, "Pod", pod, nil).Allowed)
	old := &autoscalingv1.Scale{Spec: autoscalingv1.ScaleSpec{Replicas: 1}}
	scale := old.DeepCopy()
	scale.Spec.Replicas = 2
	require.False(t, groupRequest(t, m, "Scale", scale, old).Allowed)
	scale.Spec.Replicas = 0
	require.True(t, groupRequest(t, m, "Scale", scale, old).Allowed)
}

func TestApplicationLabelAdmission(t *testing.T) {
	g, d, store, m := newQuotaDeployment(t)
	d.Labels = map[string]string{api.GroupNameKey: g.Name}
	d.Annotations, d.Spec.Template.Annotations = nil, nil
	require.NoError(t, store.Update(t.Context(), d))

	// 新建独立应用的顺序是先创建 Deployment，再由控制器创建分组。
	first := d.DeepCopy()
	first.Labels[api.GroupNameKey] = "team.first"
	require.True(t, groupRequest(t, m, "Deployment", first, nil).Allowed)
	require.EqualValues(t, 1, *first.Spec.Replicas)
	require.Empty(t, first.Spec.Template.Annotations[api.GroupNameKey])
	first.Annotations = map[string]string{api.GroupNameKey: "team.first"}
	require.False(t, groupRequest(t, m, "Deployment", first, nil).Allowed)

	created := d.DeepCopy()
	require.True(t, groupRequest(t, m, "Deployment", created, nil).Allowed)
	require.Zero(t, *created.Spec.Replicas)
	require.Equal(t, "1", created.Annotations[desiredReplicasAnnotation])
	require.Equal(t, g.Name, created.Spec.Template.Annotations[api.GroupNameKey])
	without := created.DeepCopy()
	without.Labels = nil
	require.False(t, groupRequest(t, m, "Deployment", without, created).Allowed)
	for _, label := range []string{"", "team.other"} {
		next := d.DeepCopy()
		next.Labels[api.GroupNameKey] = label
		require.False(t, groupRequest(t, m, "Deployment", next, d).Allowed)
	}
	skipped := d.DeepCopy()
	skipped.Annotations = map[string]string{api.SkipAppGroupScheduling: "true"}
	require.False(t, groupRequest(t, m, "Deployment", skipped, d).Allowed)

	// 仅改标题不应修改 Pod 模板，普通更新与 /scale 都只记录新目标。
	edited := d.DeepCopy()
	edited.Annotations = map[string]string{"title": "Web"}
	require.True(t, groupRequest(t, m, "Deployment", edited, d).Allowed)
	require.Equal(t, d.Spec.Template, edited.Spec.Template)
	edited.Spec.Replicas = ptr.To[int32](4)
	require.True(t, groupRequest(t, m, "Deployment", edited, d).Allowed)
	require.EqualValues(t, 1, *edited.Spec.Replicas)
	require.Equal(t, "4", edited.Annotations[desiredReplicasAnnotation])
	old := &autoscalingv1.Scale{Spec: autoscalingv1.ScaleSpec{Replicas: 1}}
	scale := old.DeepCopy()
	scale.Spec.Replicas = 3
	require.True(t, groupRequest(t, m, "Scale", scale, old).Allowed)
	require.EqualValues(t, 1, scale.Spec.Replicas)
	require.NoError(t, store.Get(t.Context(), client.ObjectKeyFromObject(d), d))
	require.Equal(t, "3", d.Annotations[desiredReplicasAnnotation])

	p := deploymentChild(t, store, d)
	require.True(t, groupRequest(t, m, "Pod", p, nil).Allowed)
	require.Equal(t, g.Name, p.Annotations[api.GroupNameKey])
	p.Spec.Containers[0].Resources.Limits["cpu"] = resource.MustParse("2")
	for _, annotations := range []map[string]string{nil, {api.GroupNameKey: "team.old"}, {api.SkipAppGroupScheduling: "true"}} {
		p.Annotations = annotations
		require.False(t, groupRequest(t, m, "Pod", p, nil).Allowed)
	}
}
