package jobgroup

import (
	"testing"

	api "github.com/w7panel/w7panel/k8s/pkg/apis/jobgroup/v1alpha1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestDemandAndQuota(t *testing.T) {
	template := corev1.PodTemplateSpec{
		Spec: corev1.PodSpec{
			Containers:     []corev1.Container{{Resources: corev1.ResourceRequirements{Limits: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("500m")}}}},
			InitContainers: []corev1.Container{{Resources: corev1.ResourceRequirements{Limits: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("2")}}}},
		},
	}
	sets := []api.PodSet{{Name: "main", Replicas: 2, Template: template}}
	want, err := demand(sets, map[string]struct{}{})
	if err != nil {
		t.Fatal(err)
	}
	actualPods, actualCPU := want[pods], want[corev1.ResourceCPU]
	if actualPods.Cmp(resource.MustParse("2")) != 0 || actualCPU.Cmp(resource.MustParse("5")) != 0 {
		t.Fatalf("unexpected demand: %v", want)
	}
	rules := corev1.ResourceList{pods: resource.MustParse("1")}
	fit, err := fits(api.ResourceLimits{CoveredResources: []corev1.ResourceName{pods}, Resources: rules}, corev1.ResourceList{}, want)
	if err != nil || fit {
		t.Fatalf("expected quota rejection, fit=%v err=%v", fit, err)
	}
	rules[pods] = resource.MustParse("2")
	fit, err = fits(api.ResourceLimits{CoveredResources: []corev1.ResourceName{pods}, Resources: rules}, corev1.ResourceList{}, want)
	if err != nil || !fit {
		t.Fatalf("expected quota admission, fit=%v err=%v", fit, err)
	}
}

func TestSystemDiskUsesRootfsAnnotationsAndDeduplicatesVolumes(t *testing.T) {
	template := corev1.PodTemplateSpec{}
	template.Annotations = map[string]string{rootfsSizeAnnotation: "10Gi", rootfsVolumeAnnotation: "shared-pvc"}
	volumes := map[string]struct{}{}
	first, err := demand([]api.PodSet{{Name: "first", Replicas: 2, Template: template}}, volumes)
	if err != nil {
		t.Fatal(err)
	}
	second, err := demand([]api.PodSet{{Name: "second", Replicas: 1, Template: template}}, volumes)
	if err != nil {
		t.Fatal(err)
	}
	firstDisk, secondDisk := first[corev1.ResourceEphemeralStorage], second[corev1.ResourceEphemeralStorage]
	if firstDisk.Cmp(resource.MustParse("10Gi")) != 0 || secondDisk.Sign() != 0 {
		t.Fatalf("shared volume must be reserved once: first=%v second=%v", firstDisk, secondDisk)
	}
	podList := []corev1.Pod{
		{ObjectMeta: metav1.ObjectMeta{Name: "one", Annotations: map[string]string{rootfsSizeAnnotation: "10Gi", rootfsVolumeAnnotation: "shared-pvc"}}},
		{ObjectMeta: metav1.ObjectMeta{Name: "two", Annotations: map[string]string{rootfsSizeAnnotation: "10Gi", rootfsVolumeAnnotation: "shared-pvc"}}},
		{ObjectMeta: metav1.ObjectMeta{Name: "three", Annotations: map[string]string{rootfsSizeAnnotation: "2Gi"}}},
		{ObjectMeta: metav1.ObjectMeta{Name: "four"}},
	}
	used, err := podSystemDiskUsage(podList)
	if err != nil || used.Cmp(resource.MustParse("12Gi")) != 0 {
		t.Fatalf("unexpected actual disk usage: %v, %v", used, err)
	}
	podList[0].Annotations[rootfsSizeAnnotation] = "bad-size"
	if _, err := podSystemDiskUsage(podList); err == nil {
		t.Fatal("invalid rootfs disk size was accepted")
	}
	rules := corev1.ResourceList{corev1.ResourceEphemeralStorage: resource.MustParse("20Gi")}
	if fit, err := fits(api.ResourceLimits{CoveredResources: []corev1.ResourceName{corev1.ResourceEphemeralStorage}, Resources: rules}, corev1.ResourceList{}, corev1.ResourceList{}); err != nil || !fit {
		t.Fatalf("a Pod without rootfs annotation must not consume system disk quota: fit=%v err=%v", fit, err)
	}
}

func TestImageBuildGroupRequiresStrictPodsQuota(t *testing.T) {
	group := &api.JobGroup{Spec: api.JobGroupSpec{QueueingStrategy: "StrictFIFO", ResourceLimits: api.ResourceLimits{CoveredResources: []corev1.ResourceName{pods}, Resources: corev1.ResourceList{pods: resource.MustParse("1")}}}}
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
		t.Fatal("queueing without a quota must have no effect")
	}
	group.Spec.ResourceLimits = api.ResourceLimits{CoveredResources: []corev1.ResourceName{pods}, Resources: corev1.ResourceList{pods: resource.MustParse("1")}}
	group.Spec.QueueingStrategy = "Disabled"
	if QueueingEnabled(group) {
		t.Fatal("Disabled must bypass quota checks")
	}
	group.Spec.QueueingStrategy = "BestEffortFIFO"
	if !QueueingEnabled(group) {
		t.Fatal("BestEffortFIFO must enable quota checks")
	}
	group.Spec.QueueingStrategy = "Disabled"
	group.Name = "image-build"
	if err := ValidateGroup(group); err == nil {
		t.Fatal("image-build must keep queueing")
	}
}

func TestCoveredResourceLimits(t *testing.T) {
	group := &api.JobGroup{Spec: api.JobGroupSpec{ResourceLimits: api.ResourceLimits{CoveredResources: []corev1.ResourceName{pods, corev1.ResourceCPU}, Resources: corev1.ResourceList{pods: resource.MustParse("1"), corev1.ResourceCPU: resource.MustParse("2")}}}}
	if err := ValidateGroup(group); err != nil {
		t.Fatal(err)
	}
	group.Spec.ResourceLimits.Resources[pods] = resource.MustParse("0")
	if err := ValidateGroup(group); err == nil {
		t.Fatal("zero quota was accepted")
	}
	group.Spec.ResourceLimits = api.ResourceLimits{}
	if QueueingEnabled(group) {
		t.Fatal("empty limits must disable queueing")
	}
	limits := api.ResourceLimits{
		CoveredResources: []corev1.ResourceName{corev1.ResourceCPU},
		Resources: corev1.ResourceList{
			corev1.ResourceCPU:    resource.MustParse("1"),
			corev1.ResourceMemory: resource.MustParse("1Gi"),
		},
	}
	fit, err := fits(limits, nil, corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("500m"), corev1.ResourceMemory: resource.MustParse("2Gi")})
	if err != nil || !fit {
		t.Fatalf("uncovered memory must not limit admission: fit=%v err=%v", fit, err)
	}
	limits.CoveredResources = append(limits.CoveredResources, corev1.ResourceMemory)
	fit, err = fits(limits, nil, corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("500m"), corev1.ResourceMemory: resource.MustParse("2Gi")})
	if err != nil || fit {
		t.Fatalf("covered memory must limit admission: fit=%v err=%v", fit, err)
	}
}

func TestPriorityAdmissionWithoutCPULimit(t *testing.T) {
	limits := api.ResourceLimits{CoveredResources: []corev1.ResourceName{pods, corev1.ResourceCPU}, Resources: corev1.ResourceList{pods: resource.MustParse("1"), corev1.ResourceCPU: resource.MustParse("1")}}
	template := corev1.PodTemplateSpec{Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "main"}}}}
	if !priorityAdmission(limits, "Deployment", template) {
		t.Fatal("Pod without a CPU limit must have priority admission")
	}
	if err := ValidateTemplate(&api.JobGroup{Spec: api.JobGroupSpec{ResourceLimits: limits}}, template); err != nil {
		t.Fatal(err)
	}
	if !priorityAdmission(limits, "DaemonSet", template) {
		t.Fatal("DaemonSet must have priority admission")
	}
	group := &api.JobGroup{Spec: api.JobGroupSpec{ResourceLimits: limits}}
	used := corev1.ResourceList{pods: resource.MustParse("1")}
	entry := &groupedResource{object: &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "special"}}, kind: "Deployment", template: template}
	if admitted, err := (&Reconciler{}).admitOne(group, entry, used, map[string]struct{}{}); err != nil || !admitted {
		t.Fatalf("unlimited CPU Pod must be admitted: admitted=%v err=%v", admitted, err)
	}
	if count := used[pods]; count.Cmp(resource.MustParse("2")) != 0 {
		t.Fatalf("priority Pod count = %v", count)
	}
}
