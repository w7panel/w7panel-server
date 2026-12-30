package appgroup

import (
	"testing"

	"github.com/stretchr/testify/require"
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
	entry := &groupedResource{object: &corev1.Pod{}, template: template}
	want, err := entry.demand(2, diskVolumes{})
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
	template.Spec.Containers = []corev1.Container{{Resources: corev1.ResourceRequirements{
		Limits: corev1.ResourceList{corev1.ResourceEphemeralStorage: resource.MustParse("40Gi")},
	}}}
	native, err := podResources(template)
	require.NoError(t, err)
	require.NotContains(t, native, ResourceRootfsDiskSize)
	require.Equal(t, "40Gi", native.StorageEphemeral().String())
	template.Annotations = map[string]string{rootfsSizeAnnotation: "10Gi", rootfsVolumeAnnotation: "shared-pvc"}
	volumes := diskVolumes{}
	first, err := (&groupedResource{object: &corev1.Pod{}, template: template}).demand(2, volumes)
	if err != nil {
		t.Fatal(err)
	}
	second, err := (&groupedResource{object: &corev1.Pod{}, template: template}).demand(1, volumes)
	if err != nil {
		t.Fatal(err)
	}
	firstDisk, secondDisk := first[ResourceRootfsDiskSize], second[ResourceRootfsDiskSize]
	require.Equal(t, "80Gi", first.StorageEphemeral().String(), "原生临时存储按副本计算，不参与共享系统盘去重")
	require.Equal(t, "40Gi", template.Spec.Containers[0].Resources.Limits.StorageEphemeral().String())
	if firstDisk.Cmp(resource.MustParse("10Gi")) != 0 || secondDisk.Sign() != 0 {
		t.Fatalf("shared volume must be reserved once: first=%v second=%v", firstDisk, secondDisk)
	}
	podList := []corev1.Pod{
		{ObjectMeta: metav1.ObjectMeta{Name: "one", Annotations: map[string]string{rootfsSizeAnnotation: "10Gi", rootfsVolumeAnnotation: "shared-pvc"}}},
		{ObjectMeta: metav1.ObjectMeta{Name: "two", Annotations: map[string]string{rootfsSizeAnnotation: "10Gi", rootfsVolumeAnnotation: "shared-pvc"}}},
		{ObjectMeta: metav1.ObjectMeta{Name: "three", Annotations: map[string]string{rootfsSizeAnnotation: "2Gi"}}},
		{ObjectMeta: metav1.ObjectMeta{Name: "four"}},
		{ObjectMeta: metav1.ObjectMeta{Name: "done", Annotations: map[string]string{rootfsSizeAnnotation: "5Gi"}}, Status: corev1.PodStatus{Phase: corev1.PodSucceeded}},
	}
	live := diskVolumes{}
	private, err := privateDisksByController(podList, nil, live)
	used := private["pod/three"]
	used.Add(live["shared-pvc"])
	if err != nil || used.Cmp(resource.MustParse("12Gi")) != 0 {
		t.Fatalf("unexpected actual disk usage: %v, %v", used, err)
	}
	podList[0].Annotations[rootfsSizeAnnotation] = "bad-size"
	if _, err := privateDisksByController(podList, nil, live); err == nil {
		t.Fatal("invalid rootfs disk size was accepted")
	}
	rules := corev1.ResourceList{ResourceRootfsDiskSize: resource.MustParse("20Gi")}
	if fit, err := fits(api.ResourceLimits{CoveredResources: []corev1.ResourceName{ResourceRootfsDiskSize}, Resources: rules}, corev1.ResourceList{}, corev1.ResourceList{}); err != nil || !fit {
		t.Fatalf("a Pod without rootfs annotation must not consume system disk quota: fit=%v err=%v", fit, err)
	}
}

func TestPodQuotaMustBeWhole(t *testing.T) {
	group := &api.AppGroup{Spec: api.AppGroupSpec{Scheduling: &api.SchedulingSpec{}}}
	limits := &group.Spec.Scheduling.ResourceLimits
	limits.CoveredResources = []corev1.ResourceName{pods, corev1.ResourceCPU}
	limits.Resources = corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("500m")}
	for _, raw := range []string{"0", "-1", "1.5", "500m", "1.000000001"} {
		limits.Resources[pods] = resource.MustParse(raw)
		require.Error(t, ValidateGroup(group), raw)
	}
	for _, raw := range []string{"1", "2.0", "2000m", "1k"} {
		limits.Resources[pods] = resource.MustParse(raw)
		require.NoError(t, ValidateGroup(group), raw)
	}
	limits.CoveredResources = []corev1.ResourceName{corev1.ResourceCPU}
	limits.Resources[pods] = resource.MustParse("1.5")
	require.NoError(t, ValidateGroup(group))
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
	if QueueingEnabled(group) || !QuotaEnabled(group) {
		t.Fatal("Disabled must turn off waiting without removing the pods quota")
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

func TestRequiredResourcesPerContainerAndDirection(t *testing.T) {
	for _, name := range []corev1.ResourceName{"cpu", "memory", "ingress-bandwidth", "egress-bandwidth"} {
		t.Run(string(name), func(t *testing.T) {
			limits := api.ResourceLimits{CoveredResources: []corev1.ResourceName{name}, Resources: corev1.ResourceList{name: resource.MustParse("10")}}
			group := &api.AppGroup{Spec: api.AppGroupSpec{Scheduling: &api.SchedulingSpec{ResourceLimits: limits}}}
			c := func(name string) corev1.Container {
				return corev1.Container{Name: name, Resources: corev1.ResourceRequirements{
					Limits: corev1.ResourceList{"cpu": resource.MustParse("1"), "memory": resource.MustParse("1")},
				}}
			}
			template := corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Annotations: map[string]string{"kubernetes.io/ingress-bandwidth": "1", "kubernetes.io/egress-bandwidth": "1"}},
				Spec:       corev1.PodSpec{Containers: []corev1.Container{c("main"), c("worker")}, InitContainers: []corev1.Container{c("init")}},
			}
			check := func(pod corev1.PodTemplateSpec, valid bool) {
				t.Helper()
				err := ValidateTemplate(group, pod)
				if valid {
					require.NoError(t, err)
				} else {
					require.ErrorContains(t, err, string(name))
				}
				usage := &groupUsage{allocated: corev1.ResourceList{}, volumes: diskVolumes{}}
				ok, err := usage.reserve(limits, &groupedResource{object: &corev1.Pod{}, template: pod}, 1)
				require.NoError(t, err)
				require.Equal(t, valid, ok)
				if !valid {
					require.Empty(t, usage.allocated)
				}
			}
			check(template, true)
			switch name {
			case "cpu", "memory":
				for _, container := range []*corev1.Container{&template.Spec.Containers[1], &template.Spec.InitContainers[0]} {
					container.Resources.Requests = corev1.ResourceList{name: resource.MustParse("1")}
					delete(container.Resources.Limits, name)
					check(template, false)
					container.Resources.Limits[name] = resource.MustParse("0")
					check(template, false)
					container.Resources.Limits[name] = resource.MustParse("1")
				}
			default:
				key := "kubernetes.io/" + string(name)
				delete(template.Annotations, key)
				check(template, false)
				template.Annotations[key] = "0"
				check(template, false)
				template.Annotations = map[string]string{key: "1"}
				check(template, true)
			}
		})
	}
}

func TestPodLimitsPerResource(t *testing.T) {
	limits := api.ResourceLimits{
		CoveredResources: []corev1.ResourceName{"cpu", "memory", "egress-bandwidth", "nvidia.com/gpu"},
		Resources: corev1.ResourceList{
			"cpu": resource.MustParse("1"), "memory": resource.MustParse("2Gi"),
			"egress-bandwidth": resource.MustParse("10M"), "nvidia.com/gpu": resource.MustParse("2"),
		},
	}
	group := &api.AppGroup{Spec: api.AppGroupSpec{Scheduling: &api.SchedulingSpec{ResourceLimits: limits}}}
	template := corev1.PodTemplateSpec{
		ObjectMeta: metav1.ObjectMeta{Annotations: map[string]string{"kubernetes.io/egress-bandwidth": "5M"}},
		Spec: corev1.PodSpec{
			Resources: &corev1.ResourceRequirements{Limits: corev1.ResourceList{"cpu": resource.MustParse("500m"), "memory": resource.MustParse("1Gi")}},
			Containers: []corev1.Container{
				{Name: "main", Resources: corev1.ResourceRequirements{Limits: corev1.ResourceList{"cpu": resource.MustParse("200m"), "nvidia.com/gpu": resource.MustParse("1")}}},
				{Name: "sidecar"},
			},
			InitContainers: []corev1.Container{{Name: "init"}},
		},
	}
	require.NoError(t, ValidateTemplate(group, template))
	entry := &groupedResource{object: &corev1.Pod{}, template: template}
	usage := &groupUsage{allocated: corev1.ResourceList{}, volumes: diskVolumes{}}
	ok, err := usage.reserve(limits, entry, 2)
	require.NoError(t, err)
	require.True(t, ok)
	for name, want := range limits.Resources {
		require.Zero(t, want.Cmp(usage.allocated[name]), name)
	}
	ok, err = usage.reserve(limits, entry, 1)
	require.NoError(t, err)
	require.False(t, ok)

	template.Spec.Resources.Limits["memory"] = resource.MustParse("0")
	require.ErrorContains(t, ValidateTemplate(group, template), "spec.resources.limits.memory")
	delete(template.Spec.Resources.Limits, "memory")
	template.Spec.Resources.Requests = corev1.ResourceList{"memory": resource.MustParse("1Gi")}
	require.ErrorContains(t, ValidateTemplate(group, template), "limits.memory")
	for _, c := range []*corev1.Container{&template.Spec.Containers[0], &template.Spec.Containers[1], &template.Spec.InitContainers[0]} {
		c.Resources.Limits = corev1.ResourceList{"memory": resource.MustParse("100Mi")}
	}
	require.NoError(t, ValidateTemplate(group, template))
	perPod, err := podResources(template)
	require.NoError(t, err)
	require.EqualValues(t, 500, perPod.Cpu().MilliValue())
	require.Zero(t, perPod.Memory().Cmp(resource.MustParse("300Mi")))
}

func TestMissingLimitsRespectOtherQuotas(t *testing.T) {
	limits := api.ResourceLimits{CoveredResources: []corev1.ResourceName{"nvidia.com/gpu", ResourceRootfsDiskSize, pods},
		Resources: corev1.ResourceList{"nvidia.com/gpu": resource.MustParse("1"), ResourceRootfsDiskSize: resource.MustParse("1Gi"), pods: resource.MustParse("1")}}
	group := &api.AppGroup{Spec: api.AppGroupSpec{Scheduling: &api.SchedulingSpec{ResourceLimits: limits}}}
	entry := &groupedResource{object: &corev1.Pod{}, template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "main"}}}}}
	require.NoError(t, ValidateTemplate(group, entry.template))
	usage := &groupUsage{allocated: corev1.ResourceList{}, volumes: diskVolumes{}}
	for _, want := range []bool{true, false} {
		admitted, err := usage.reserve(limits, entry, 1)
		require.NoError(t, err)
		require.Equal(t, want, admitted)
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
	usage := &groupUsage{allocated: corev1.ResourceList{}, volumes: diskVolumes{}}
	admit := func(kind string, resources corev1.ResourceList, want bool) {
		t.Helper()
		entry := &groupedResource{object: &corev1.Pod{}, kind: kind, template: corev1.PodTemplateSpec{
			ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{groupNameKey: group.Name}, Annotations: map[string]string{
				"kubernetes.io/ingress-bandwidth": "500k", "kubernetes.io/egress-bandwidth": "500k",
			}},
			Spec: corev1.PodSpec{Containers: []corev1.Container{{Resources: corev1.ResourceRequirements{Limits: resources}}}},
		}}
		if err := ValidateTemplate(group, entry.template); err != nil {
			t.Fatal(err)
		}
		if ok, err := usage.reserve(group.Spec.Scheduling.ResourceLimits, entry, 1); err != nil || ok != want {
			t.Fatalf("admit %s=%v, want %v, err=%v, used=%v", kind, ok, want, err, usage.allocated)
		}
	}
	admit("Deployment", corev1.ResourceList{"cpu": resource.MustParse("1")}, true)
	admit("Job", corev1.ResourceList{"cpu": resource.MustParse("250m"), "nvidia.com/gpu": resource.MustParse("1")}, true)
	admit("Job", corev1.ResourceList{"cpu": resource.MustParse("1m"), "nvidia.com/gpu": resource.MustParse("1")}, false)
	admit("Deployment", corev1.ResourceList{"cpu": resource.MustParse("500m")}, false)
	group.Spec.Install = nil
	admit("Job", corev1.ResourceList{"cpu": resource.MustParse("250m")}, true)
	admit("Job", corev1.ResourceList{"cpu": resource.MustParse("1m")}, false)
}
