package k8s

import (
	"testing"

	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
)

func TestPodMetadataReadOnly(t *testing.T) {
	pod := &corev1.Pod{}
	require.Empty(t, PodRuntimeAnnotation(pod, "inject-root-ca"))
	require.Empty(t, PodGroupLabel(pod))
	pod.Labels = map[string]string{"w7.cc/group-name": "old"}
	pod.Annotations = map[string]string{"w7.cc/lxcfs": "true", "w7panel.com/inject-root-ca": "true"}
	before := pod.DeepCopy()
	require.Equal(t, "old", PodGroupLabel(pod))
	require.Equal(t, "true", PodRuntimeAnnotation(pod, "lxcfs"))
	require.Empty(t, PodRuntimeAnnotation(pod, "inject-root-ca"))
	require.Equal(t, before, pod)
	pod.Labels["w7panel.com/group-name"] = "current"
	pod.Annotations["app.w7panel.com/lxcfs"] = ""
	require.Equal(t, "current", PodGroupLabel(pod))
	require.Empty(t, PodRuntimeAnnotation(pod, "lxcfs"))
}
