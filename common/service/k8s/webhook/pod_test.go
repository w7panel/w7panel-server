package webhook

import (
	"maps"
	"testing"

	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestLxcfsAnnotationEnabled(t *testing.T) {
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{
		Annotations: map[string]string{"app.w7panel.com/lxcfs": "true"},
	}}

	if !isLxcfsAnnotationEnabled(pod) {
		t.Fatal("expected lxcfs annotation to be enabled")
	}
}

func TestInjectLxcfs(t *testing.T) {
	pod := &corev1.Pod{
		Spec: corev1.PodSpec{
			Containers: []corev1.Container{{Name: "app"}},
		},
	}

	if !injectLxcfs(pod) {
		t.Fatal("expected lxcfs injection to modify pod")
	}
	if len(pod.Spec.Volumes) != len(volumesTemplate) {
		t.Fatalf("volumes = %d, want %d", len(pod.Spec.Volumes), len(volumesTemplate))
	}
	if len(pod.Spec.Containers[0].VolumeMounts) != len(volumeMountsTemplate) {
		t.Fatalf("volume mounts = %d, want %d", len(pod.Spec.Containers[0].VolumeMounts), len(volumeMountsTemplate))
	}

	if injectLxcfs(pod) {
		t.Fatal("expected repeated lxcfs injection to be a no-op")
	}
	if len(pod.Spec.Volumes) != len(volumesTemplate) {
		t.Fatalf("volumes after repeated injection = %d, want %d", len(pod.Spec.Volumes), len(volumesTemplate))
	}
	if len(pod.Spec.Containers[0].VolumeMounts) != len(volumeMountsTemplate) {
		t.Fatalf("volume mounts after repeated injection = %d, want %d", len(pod.Spec.Containers[0].VolumeMounts), len(volumeMountsTemplate))
	}
}

func TestPodRuntimeMetadata(t *testing.T) {
	pod := &corev1.Pod{}
	pod.Annotations = map[string]string{"app.w7panel.com/inject-root-ca": "true", "app.w7panel.com/lxcfs": "true", "app.w7panel.com/root-ca-bundle-image": "current"}
	if !isRootCAInjectionEnabled(pod) || !isLxcfsAnnotationEnabled(pod) || rootCABundleImage(pod) != "current" {
		t.Fatal("Pod settings ignored")
	}
}

func TestPodRuntimeLegacyTemplate(t *testing.T) {
	t.Setenv("LXCFS_ENABLED", "false")
	m := NewResourceMutator(nil, nil)
	template := corev1.PodTemplateSpec{
		ObjectMeta: metav1.ObjectMeta{Annotations: map[string]string{
			"w7.cc/create-pod": "false", "w7.cc/lxcfs": "true",
			"w7.cc/inject-root-ca": "true", "w7.cc/root-ca-bundle-image": "legacy:1",
		}},
		Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "app"}}},
	}
	admit := func() *corev1.Pod {
		t.Helper()
		pod := &corev1.Pod{ObjectMeta: *template.ObjectMeta.DeepCopy(), Spec: *template.Spec.DeepCopy()}
		before := maps.Clone(pod.Annotations)
		response := groupRequest(t, m, "Pod", pod, nil)
		require.True(t, response.Allowed, "%v", response.Result)
		require.Equal(t, before, pod.Annotations)
		return pod
	}
	blocked := &corev1.Pod{ObjectMeta: *template.ObjectMeta.DeepCopy()}
	require.False(t, groupRequest(t, m, "Pod", blocked, nil).Allowed)
	template.Annotations["app.w7panel.com/create-pod"] = "true"
	pod := admit()
	require.Len(t, pod.Spec.InitContainers, 1)
	require.Equal(t, "legacy:1", pod.Spec.InitContainers[0].Image)
	require.True(t, hasVolume(pod.Spec.Volumes, "lxcfs-proc-cpuinfo"))

	template.Annotations["app.w7panel.com/root-ca-bundle-image"] = "current:2"
	template.Annotations["app.w7panel.com/lxcfs"] = "false"
	pod = admit()
	require.Equal(t, "current:2", pod.Spec.InitContainers[0].Image)
	require.False(t, hasVolume(pod.Spec.Volumes, "lxcfs-proc-cpuinfo"))

	template.Annotations["app.w7panel.com/inject-root-ca"] = ""
	pod = admit()
	require.Empty(t, pod.Spec.InitContainers)
	require.Empty(t, pod.Spec.Volumes)
}
