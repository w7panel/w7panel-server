package webhook

import (
	"testing"

	"github.com/stretchr/testify/require"
	api "github.com/w7panel/w7panel/k8s/pkg/apis/appgroup/v1alpha1"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

func TestPodOverridesBeforeAdmission(t *testing.T) {
	group, current, store, m := newQuotaDeployment(t)
	group.Spec.Scheduling.ResourceOverrides = map[string]api.PodResourceOverride{
		"team/Deployment/web": {
			Limits:   map[string]string{"cpu": "500m"},
			Requests: map[string]string{"memory": ""},
			Annotations: map[string]string{
				"kubernetes.io/ingress-bandwidth": "10M", "kubernetes.io/egress-bandwidth": "",
				"sysrunc.io/rootfs-disk-size": "5Gi",
			},
		},
	}
	require.NoError(t, store.Update(t.Context(), group))
	// 组总额 1 核。制品给出的 3 核会超额，按用户的 500m 应允许更新。
	for _, memory := range []string{"1Gi", "2Gi"} {
		next := current.DeepCopy()
		pod := &next.Spec.Template
		pod.Spec.Containers[0].Image = "web:" + memory
		pod.Spec.InitContainers = []corev1.Container{{Name: "init", Image: "init:v2"}}
		pod.Spec.Resources = &corev1.ResourceRequirements{
			Limits:   corev1.ResourceList{"cpu": resource.MustParse("3"), "memory": resource.MustParse(memory)},
			Requests: corev1.ResourceList{"cpu": resource.MustParse("250m"), "memory": resource.MustParse("128Mi")},
		}
		pod.Annotations["kubernetes.io/egress-bandwidth"] = "200M"
		pod.Annotations["custom"] = "keep"
		resp := groupRequest(t, m, "Deployment", next, current)
		require.True(t, resp.Allowed, resp.Result)
		require.Equal(t, "500m", pod.Spec.Resources.Limits.Cpu().String())
		require.Equal(t, memory, pod.Spec.Resources.Limits.Memory().String())
		require.Equal(t, "250m", pod.Spec.Resources.Requests.Cpu().String())
		require.NotContains(t, pod.Spec.Resources.Requests, corev1.ResourceMemory)
		require.Equal(t, "10M", pod.Annotations["kubernetes.io/ingress-bandwidth"])
		require.NotContains(t, pod.Annotations, "kubernetes.io/egress-bandwidth")
		require.Equal(t, "5Gi", pod.Annotations["sysrunc.io/rootfs-disk-size"])
		require.Equal(t, "keep", pod.Annotations["custom"])
		require.Equal(t, "web:"+memory, pod.Spec.Containers[0].Image)
		require.Equal(t, "500m", pod.Spec.Containers[0].Resources.Limits.Cpu().String())
		require.Equal(t, "init:v2", pod.Spec.InitContainers[0].Image)
		current = next
	}

	// 唯一变化被还原时，也必须返回补丁，不能放行传入的原对象。
	next := current.DeepCopy()
	next.Spec.Template.Spec.Resources.Limits["cpu"] = resource.MustParse("3")
	resp := groupRequest(t, m, "Deployment", next, current)
	require.True(t, resp.Allowed, resp.Result)
	require.NotEmpty(t, resp.Patches)
	require.Equal(t, "500m", next.Spec.Template.Spec.Resources.Limits.Cpu().String())
	require.NoError(t, store.Get(t.Context(), client.ObjectKeyFromObject(group), group))
	require.Empty(t, group.Annotations["w7panel.com/template-reservations"])

	// 更新手动记录后，以新值计算增量，仍要遵守准入上限。
	group.Spec.Scheduling.ResourceOverrides["team/Deployment/web"] = api.PodResourceOverride{Limits: map[string]string{"cpu": "2"}}
	require.NoError(t, store.Update(t.Context(), group))
	next = current.DeepCopy()
	next.Spec.Template.Spec.Containers[0].Image = "web:rejected"
	require.False(t, groupRequest(t, m, "Deployment", next, current).Allowed)
	next = current.DeepCopy()
	next.Labels = map[string]string{"other": "change"}
	require.True(t, groupRequest(t, m, "Deployment", next, current).Allowed)
	require.Equal(t, "500m", next.Spec.Template.Spec.Resources.Limits.Cpu().String())
}

func TestPodOverridesWithoutQuota(t *testing.T) {
	group, deploy, store, m := newQuotaDeployment(t)
	group.Spec.Scheduling = &api.SchedulingSpec{ResourceOverrides: map[string]api.PodResourceOverride{
		"team/StatefulSet/web": {Limits: map[string]string{"memory": "2Gi"}},
		"team/DaemonSet/web":   {Limits: map[string]string{"cpu": "1"}},
	}}
	group.Status.Scheduling = nil
	require.NoError(t, store.Update(t.Context(), group))
	deploy.Spec.Template.Spec.Containers[0].Resources = corev1.ResourceRequirements{}
	require.True(t, groupRequest(t, m, "Deployment", deploy, nil).Allowed)
	require.Nil(t, deploy.Spec.Template.Spec.Resources)
	require.EqualValues(t, 1, *deploy.Spec.Replicas)
	stateful := &appsv1.StatefulSet{ObjectMeta: *deploy.ObjectMeta.DeepCopy()}
	require.True(t, groupRequest(t, m, "StatefulSet", stateful, nil).Allowed)
	require.Equal(t, "2Gi", stateful.Spec.Template.Spec.Resources.Limits.Memory().String())
	daemon := &appsv1.DaemonSet{ObjectMeta: *deploy.ObjectMeta.DeepCopy()}
	require.True(t, groupRequest(t, m, "DaemonSet", daemon, nil).Allowed)
	require.Equal(t, "1", daemon.Spec.Template.Spec.Resources.Limits.Cpu().String())

	// 清空后，原声明不应随下一次模板更新重新生效。
	group.Spec.Scheduling.ResourceOverrides["team/DaemonSet/web"] = api.PodResourceOverride{Limits: map[string]string{"cpu": ""}}
	require.NoError(t, store.Update(t.Context(), group))
	changed := daemon.DeepCopy()
	changed.Spec.Template.Spec.Resources.Limits["cpu"] = resource.MustParse("2")
	resp := groupRequest(t, m, "DaemonSet", changed, daemon)
	require.True(t, resp.Allowed, resp.Result)
	require.Nil(t, changed.Spec.Template.Spec.Resources)
}

func TestPodOverridesValidation(t *testing.T) {
	_, _, _, m := newQuotaDeployment(t)
	for _, tt := range []struct {
		target  string
		edit    api.PodResourceOverride
		allowed bool
	}{
		{"team/Deployment/web", api.PodResourceOverride{Requests: map[string]string{"cpu": "100m", "memory": ""}}, true},
		{"team/StatefulSet/web", api.PodResourceOverride{Limits: map[string]string{"cpu": "invalid"}}, false},
		{"team/DaemonSet/web", api.PodResourceOverride{Limits: map[string]string{"memory": "-1Gi"}}, false},
		{"team/Deployment/web", api.PodResourceOverride{Requests: map[string]string{"nvidia.com/gpu": "2"}}, false},
		{"team/Deployment/web", api.PodResourceOverride{Annotations: map[string]string{api.GroupNameKey: "other"}}, false},
		{"team/Deployment/web", api.PodResourceOverride{Annotations: map[string]string{"sysrunc.io/rootfs-disk-size": "0"}}, false},
		{"other/Deployment/web", api.PodResourceOverride{}, false},
		{"team/Job/web", api.PodResourceOverride{}, false},
		{"team/Deployment/../../other", api.PodResourceOverride{}, false},
	} {
		group := (&api.AppGroup{ObjectMeta: metav1.ObjectMeta{Namespace: "team", Name: "sample"}}).ClusterCopy()
		group.Spec.Scheduling = &api.SchedulingSpec{ResourceOverrides: map[string]api.PodResourceOverride{tt.target: tt.edit}}
		resp := groupRequest(t, m, "AppGroup", group, nil)
		require.Equal(t, tt.allowed, resp.Allowed, "%v: %v", tt, resp.Result)
	}
}
