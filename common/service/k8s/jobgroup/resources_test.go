package jobgroup

import (
	"testing"

	api "github.com/w7panel/w7panel/k8s/pkg/apis/jobgroup/v1alpha1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
)

func TestDemandAndQuota(t *testing.T) {
	template := corev1.PodTemplateSpec{
		Spec: corev1.PodSpec{
			Containers:     []corev1.Container{{Resources: corev1.ResourceRequirements{Limits: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("500m")}}}},
			InitContainers: []corev1.Container{{Resources: corev1.ResourceRequirements{Limits: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("2")}}}},
		},
	}
	sets := []api.PodSet{{Name: "main", Replicas: 2, Template: template}}
	want, err := demand(sets)
	if err != nil {
		t.Fatal(err)
	}
	actualPods, actualCPU := want[pods], want[corev1.ResourceCPU]
	if actualPods.Cmp(resource.MustParse("2")) != 0 || actualCPU.Cmp(resource.MustParse("4")) != 0 {
		t.Fatalf("unexpected demand: %v", want)
	}
	rules := []api.ResourceLimit{{CoveredResources: []corev1.ResourceName{pods}, Resources: corev1.ResourceList{pods: resource.MustParse("1")}}}
	fit, err := fits(rules, corev1.ResourceList{}, want)
	if err != nil || fit {
		t.Fatalf("expected quota rejection, fit=%v err=%v", fit, err)
	}
	rules[0].Resources[pods] = resource.MustParse("2")
	fit, err = fits(rules, corev1.ResourceList{}, want)
	if err != nil || !fit {
		t.Fatalf("expected quota admission, fit=%v err=%v", fit, err)
	}
}

func TestImageBuildGroupRequiresStrictPodsQuota(t *testing.T) {
	on := true
	group := &api.JobGroup{Spec: api.JobGroupSpec{QueueingEnabled: &on, QueueingStrategy: "StrictFIFO", ResourceLimits: []api.ResourceLimit{{CoveredResources: []corev1.ResourceName{pods}, Resources: corev1.ResourceList{pods: resource.MustParse("1")}}}}}
	group.Name = "image-build"
	if err := ValidateGroup(group); err != nil {
		t.Fatal(err)
	}
	group.Spec.QueueingStrategy = "BestEffortFIFO"
	if err := ValidateGroup(group); err == nil {
		t.Fatal("image-build accepted an unsupported queueing strategy")
	}
}

func TestPlacementStrategyValidation(t *testing.T) {
	group := &api.JobGroup{Spec: api.JobGroupSpec{PlacementStrategy: "spread"}}
	if err := ValidateGroup(group); err != nil {
		t.Fatal(err)
	}
	group.Spec.PlacementStrategy = "invalid"
	if err := ValidateGroup(group); err == nil {
		t.Fatal("unsupported placement strategy was accepted")
	}
}

func TestQueueingSwitch(t *testing.T) {
	group := &api.JobGroup{}
	if QueueingEnabled(group) {
		t.Fatal("unset queueing switch must not enable queueing")
	}
	off := false
	group.Spec.QueueingEnabled = &off
	if QueueingEnabled(group) {
		t.Fatal("queueing switch did not disable quota checks")
	}
	on := true
	group.Spec.QueueingEnabled = &on
	if !QueueingEnabled(group) {
		t.Fatal("queueing switch did not enable quota checks")
	}
	group.Spec.QueueingEnabled = nil
	group.Name = "image-build"
	if err := ValidateGroup(group); err == nil {
		t.Fatal("image-build must keep queueing")
	}
}
