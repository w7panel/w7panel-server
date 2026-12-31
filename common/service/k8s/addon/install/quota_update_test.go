package install

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
	addon "github.com/w7panel/w7panel/k8s/pkg/apis/addon/v1alpha1"
	groupapi "github.com/w7panel/w7panel/k8s/pkg/apis/appgroup/v1alpha1"
	api "github.com/w7panel/w7panel/k8s/pkg/apis/bootstrapinstallation/v1alpha1"
	installapi "github.com/w7panel/w7panel/k8s/pkg/apis/zpkinstall/v1alpha1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func TestQuotaOnlyUpdate(t *testing.T) {
	ctx := t.Context()
	item := validInstallation()
	item.Generation = 2
	item.Finalizers = []string{api.InstallationFinalizer}
	item.Spec.UpdatePolicy = "Manual"
	item.Spec.Artifact.Version = "1.0.0"
	item.Status.Phase = api.BootstrapPhaseReady
	item.Status.ObservedGeneration = 1
	item.Status.AppliedConfigDigest = installConfigurationDigest(item)
	ref, err := json.Marshal(recordReference(item))
	require.NoError(t, err)
	group := &groupapi.AppGroup{}
	group.Name = item.Spec.Target.ReleaseName
	group.Namespace = "default"
	group.Annotations = map[string]string{addon.RecordAnnotation: string(ref)}
	group.Status.Install.Phase = groupapi.StatusDeployed
	group.Status.Install.Version = "1.0.0"
	group.Spec.Scheduling = &groupapi.SchedulingSpec{QueueingStrategy: "StrictFIFO", ResourceLimits: groupapi.ResourceLimits{Resources: corev1.ResourceList{"pods": resource.MustParse("5")}, CoveredResources: []corev1.ResourceName{"pods"}}}
	group.Spec.Scheduling.ResourceOverrides = map[string]groupapi.PodResourceOverride{
		"default/Deployment/web": {Limits: map[string]string{"cpu": "1500m", "memory": ""}},
	}
	group = group.ClusterCopy()
	item.Spec.Scheduling = &installapi.InstallScheduling{}
	item.Spec.Scheduling.ResourceLimits.Resources = corev1.ResourceList{"cpu": resource.MustParse("2")}
	store := fake.NewClientBuilder().WithScheme(bootstrapTestScheme(t)).WithStatusSubresource(item).WithObjects(item, group).Build()
	executor := &fakeArtifactInstaller{installed: &installedArtifact{Name: group.Name, Namespace: "default", Version: "1.0.0", State: installedArtifactReady}}
	r := &InstallationReconciler{Client: store, installer: executor, slots: newLeaseSlots(store, "default")}
	key := client.ObjectKeyFromObject(item)
	for _, cpu := range []string{"2", "4", "0"} {
		if cpu != "2" {
			item.Spec.Scheduling.ResourceLimits.Resources["cpu"] = resource.MustParse(cpu)
			item.Generation++
			require.NoError(t, store.Update(ctx, item))
		}
		_, err := r.Reconcile(ctx, ctrl.Request{NamespacedName: key})
		require.NoError(t, err)
		require.Zero(t, executor.upgradeCalls)
		require.NoError(t, store.Get(ctx, key, item))
		require.Equal(t, item.Generation, item.Status.ObservedGeneration)
		require.Equal(t, installConfigurationDigest(item), item.Status.AppliedConfigDigest)
		require.NoError(t, store.Get(ctx, client.ObjectKeyFromObject(group), group))
		limits := group.Spec.Scheduling.ResourceLimits
		require.Equal(t, "StrictFIFO", group.Spec.Scheduling.QueueingStrategy)
		require.Equal(t, map[string]string{"cpu": "1500m", "memory": ""}, group.Spec.Scheduling.ResourceOverrides["default/Deployment/web"].Limits)
		require.Contains(t, limits.CoveredResources, corev1.ResourcePods)
		if cpu == "0" {
			require.NotContains(t, limits.CoveredResources, corev1.ResourceCPU)
			require.NotContains(t, limits.Resources, corev1.ResourceCPU)
		} else {
			require.Equal(t, cpu, limits.Resources.Cpu().String())
		}
	}
	item.UID = "other"
	require.ErrorContains(t, r.applyReadyQuota(ctx, item, executor.installed), "归属不一致")
}

func TestNamespacedQuotaAndParametersAreDistinct(t *testing.T) {
	task := &installapi.Install{}
	before := installConfigurationDigest(bootstrapFor(task))
	task.Spec.Scheduling = &installapi.InstallScheduling{}
	task.Spec.Scheduling.ResourceLimits.Resources = corev1.ResourceList{"cpu": resource.MustParse("3")}
	quota := installConfigurationDigest(bootstrapFor(task))
	require.True(t, quotaOnlyChange(before, quota))
	task.Spec.InstallOptions = []installapi.InstallOption{{Identifie: "main", Replicas: 2}}
	require.False(t, quotaOnlyChange(quota, installConfigurationDigest(bootstrapFor(task))))
}
