package appgroup

import (
	"testing"

	api "github.com/w7panel/w7panel/k8s/pkg/apis/appgroup/v1alpha1"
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
	fit, err := fits(api.ResourceLimits{CoveredResources: []corev1.ResourceName{pods}, Resources: rules}, corev1.ResourceList{}, want, false)
	if err != nil || fit {
		t.Fatalf("expected quota rejection, fit=%v err=%v", fit, err)
	}
	rules[pods] = resource.MustParse("2")
	fit, err = fits(api.ResourceLimits{CoveredResources: []corev1.ResourceName{pods}, Resources: rules}, corev1.ResourceList{}, want, false)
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
	if fit, err := fits(api.ResourceLimits{CoveredResources: []corev1.ResourceName{corev1.ResourceEphemeralStorage}, Resources: rules}, corev1.ResourceList{}, corev1.ResourceList{}, false); err != nil || !fit {
		t.Fatalf("a Pod without rootfs annotation must not consume system disk quota: fit=%v err=%v", fit, err)
	}
}

func TestImageBuildGroupRequiresStrictPodsQuota(t *testing.T) {
	group := &api.AppGroup{Spec: api.AppGroupSpec{Scheduling: &api.SchedulingSpec{QueueingStrategy: "StrictFIFO", ResourceLimits: api.ResourceLimits{CoveredResources: []corev1.ResourceName{pods}, Resources: corev1.ResourceList{pods: resource.MustParse("1")}}}}}
	group.Name = "image-build"
	if err := ValidateGroup(group); err != nil {
		t.Fatal(err)
	}
	group.Spec.Scheduling.QueueingStrategy = "BestEffortFIFO"
	if err := ValidateGroup(group); err == nil {
		t.Fatal("image-build accepted an unsupported queueing strategy")
	}
}

func TestPlacementStrategyValidation(t *testing.T) {
	group := &api.AppGroup{Spec: api.AppGroupSpec{Scheduling: &api.SchedulingSpec{PlacementStrategy: "spread"}}}
	if err := ValidateGroup(group); err != nil {
		t.Fatal(err)
	}
	group.Spec.Scheduling.PlacementStrategy = "invalid"
	if err := ValidateGroup(group); err == nil {
		t.Fatal("unsupported placement strategy was accepted")
	}
}

func TestQueueingSwitch(t *testing.T) {
	group := &api.AppGroup{}
	if QueueingEnabled(group) {
		t.Fatal("queueing without a quota must have no effect")
	}
	group.Spec.Scheduling = &api.SchedulingSpec{}
	group.Spec.Scheduling.ResourceLimits = api.ResourceLimits{CoveredResources: []corev1.ResourceName{pods}, Resources: corev1.ResourceList{pods: resource.MustParse("1")}}
	group.Spec.Scheduling.QueueingStrategy = "Disabled"
	if QueueingEnabled(group) {
		t.Fatal("Disabled must bypass quota checks")
	}
	group.Spec.Scheduling.QueueingStrategy = "BestEffortFIFO"
	if !QueueingEnabled(group) {
		t.Fatal("BestEffortFIFO must enable quota checks")
	}
	group.Spec.Scheduling.QueueingStrategy = "Disabled"
	group.Name = "image-build"
	if err := ValidateGroup(group); err == nil {
		t.Fatal("image-build must keep queueing")
	}
}

func TestCoveredResourceLimits(t *testing.T) {
	group := &api.AppGroup{Spec: api.AppGroupSpec{Scheduling: &api.SchedulingSpec{ResourceLimits: api.ResourceLimits{CoveredResources: []corev1.ResourceName{pods, corev1.ResourceCPU}, Resources: corev1.ResourceList{pods: resource.MustParse("1"), corev1.ResourceCPU: resource.MustParse("2")}}}}}
	if err := ValidateGroup(group); err != nil {
		t.Fatal(err)
	}
	group.Spec.Scheduling.ResourceLimits.Resources[pods] = resource.MustParse("0")
	if err := ValidateGroup(group); err == nil {
		t.Fatal("zero quota was accepted")
	}
	group.Spec.Scheduling.ResourceLimits = api.ResourceLimits{}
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
	fit, err := fits(limits, nil, corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("500m"), corev1.ResourceMemory: resource.MustParse("2Gi")}, false)
	if err != nil || !fit {
		t.Fatalf("uncovered memory must not limit admission: fit=%v err=%v", fit, err)
	}
	limits.CoveredResources = append(limits.CoveredResources, corev1.ResourceMemory)
	fit, err = fits(limits, nil, corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("500m"), corev1.ResourceMemory: resource.MustParse("2Gi")}, false)
	if err != nil || fit {
		t.Fatalf("covered memory must limit admission: fit=%v err=%v", fit, err)
	}
}

func TestMissingLimitsRespectOtherQuotas(t *testing.T) {
	for _, missing := range []corev1.ResourceName{corev1.ResourceCPU, corev1.ResourceMemory} {
		limits := api.ResourceLimits{CoveredResources: []corev1.ResourceName{missing, pods}, Resources: corev1.ResourceList{pods: resource.MustParse("1"), missing: resource.MustParse("1")}}
		template := corev1.PodTemplateSpec{Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "main"}}}}
		group := &api.AppGroup{Spec: api.AppGroupSpec{Scheduling: &api.SchedulingSpec{ResourceLimits: limits}}}
		if err := ValidateTemplate(group, template); err != nil {
			t.Fatal(err)
		}
		for _, kind := range []string{"Job", "Deployment", "StatefulSet", "DaemonSet"} {
			used := corev1.ResourceList{}
			entry := &groupedResource{object: &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "special"}}, kind: kind, template: template}
			for _, want := range []bool{true, kind == "DaemonSet"} {
				if admitted, err := (&Reconciler{}).admitOne(group, entry, used, map[string]struct{}{}); err != nil || admitted != want {
					t.Fatalf("%s without %s: admitted=%v, want=%v err=%v", kind, missing, admitted, want, err)
				}
			}
		}
	}
}

func TestReleaseModulesShareOnlyDeclaredResources(t *testing.T) {
	group := &api.AppGroup{ObjectMeta: metav1.ObjectMeta{Name: "suite"}, Spec: api.AppGroupSpec{
		Install: &api.InstallSpec{Type: api.HELM},
		Scheduling: &api.SchedulingSpec{ResourceLimits: api.ResourceLimits{
			CoveredResources: []corev1.ResourceName{"cpu", "nvidia.com/gpu", "ingress-bandwidth", "egress-bandwidth"},
			Resources:        corev1.ResourceList{"cpu": resource.MustParse("1500m"), "nvidia.com/gpu": resource.MustParse("1"), "ingress-bandwidth": resource.MustParse("2M"), "egress-bandwidth": resource.MustParse("2M")},
		}},
	}}
	used := corev1.ResourceList{}
	admit := func(kind string, resources corev1.ResourceList, want bool) {
		t.Helper()
		entry := &groupedResource{object: &corev1.Pod{}, kind: kind, template: corev1.PodTemplateSpec{
			ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{groupNameKey: group.Name}},
			Spec:       corev1.PodSpec{Containers: []corev1.Container{{Resources: corev1.ResourceRequirements{Limits: resources}}}},
		}}
		if err := ValidateTemplate(group, entry.template); err != nil {
			t.Fatal(err)
		}
		if ok, err := (&Reconciler{}).admitOne(group, entry, used, map[string]struct{}{}); err != nil || ok != want {
			t.Fatalf("admit %s=%v, want %v, err=%v, used=%v", kind, ok, want, err, used)
		}
	}
	admit("Deployment", corev1.ResourceList{"cpu": resource.MustParse("1")}, true)
	admit("Job", corev1.ResourceList{"cpu": resource.MustParse("500m"), "nvidia.com/gpu": resource.MustParse("1")}, true)
	admit("Job", corev1.ResourceList{"nvidia.com/gpu": resource.MustParse("1")}, false)
	admit("Deployment", corev1.ResourceList{"cpu": resource.MustParse("500m")}, false)
	if err := ValidateTemplate(group, corev1.PodTemplateSpec{}); err == nil {
		t.Fatal("an unrelated template lost its required resource checks")
	}
}
