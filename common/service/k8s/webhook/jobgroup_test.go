package webhook

import (
	"context"
	"encoding/json"
	"testing"

	api "github.com/w7panel/w7panel/k8s/pkg/apis/jobgroup/v1alpha1"
	admissionv1 "k8s.io/api/admission/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"
)

func TestGroupedJobRequiresExistingGroup(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := api.AddToScheme(scheme); err != nil {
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
	group := &api.JobGroup{ObjectMeta: metav1.ObjectMeta{Name: "batch"}}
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
	group := &api.JobGroup{
		ObjectMeta: metav1.ObjectMeta{Name: "test", Namespace: "default"},
		Spec: api.JobGroupSpec{QueueingStrategy: "Disabled", ResourceLimits: []api.ResourceLimit{{
			CoveredResources: []corev1.ResourceName{corev1.ResourceCPU},
			Resources:        corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("1")},
		}}},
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
	group.Spec.ResourceLimits = nil
	mutator = NewResourceMutator(fake.NewClientBuilder().WithScheme(scheme).WithObjects(group).Build(), nil)
	if response := mutator.handleJobGroupJob(context.Background(), request); !response.Allowed {
		t.Fatalf("unlimited queue rejected task: %s", response.Result.Message)
	}
	group.Spec.ResourceLimits = []api.ResourceLimit{{CoveredResources: []corev1.ResourceName{corev1.ResourceCPU}, Resources: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("1")}}}
	group.Spec.QueueingStrategy = "BestEffortFIFO"
	mutator = NewResourceMutator(fake.NewClientBuilder().WithScheme(scheme).WithObjects(group).Build(), nil)
	if response := mutator.handleJobGroupJob(context.Background(), request); response.Allowed {
		t.Fatal("enabled queue accepted task without CPU limit")
	}
}
