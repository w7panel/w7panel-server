package appgroup

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"
	api "github.com/w7panel/w7panel/k8s/pkg/apis/appgroup/v1alpha1"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
)

const resizeTarget = "team/Deployment/web"

func resizeFixture(t *testing.T) (client.WithWatch, *api.AppGroup, *appsv1.Deployment, PodResourceAdjustment) {
	t.Helper()
	scheme := runtime.NewScheme()
	require.NoError(t, api.AddToScheme(scheme))
	require.NoError(t, appsv1.AddToScheme(scheme))
	group := (&api.AppGroup{ObjectMeta: metav1.ObjectMeta{Name: "store", Namespace: "team", UID: "group-uid"}}).ClusterCopy()
	group.Spec.Scheduling = &api.SchedulingSpec{
		QueueingStrategy: "StrictFIFO", ResourceLimits: api.ResourceLimits{
			CoveredResources: []corev1.ResourceName{"cpu"}, Resources: corev1.ResourceList{"cpu": resource.MustParse("5")},
		},
		ResourceOverrides: map[string]api.PodResourceOverride{
			resizeTarget:         {Limits: map[string]string{"memory": "1Gi"}},
			"team/Deployment/db": {Limits: map[string]string{"cpu": "1"}},
		},
	}
	app := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: "team", UID: "app-uid", Labels: map[string]string{api.GroupNameKey: group.Name}}}
	app.Spec.Template.Spec.Containers = []corev1.Container{{Name: "main", Image: "app:v1"}}
	app.Spec.Template.Spec.Resources = &corev1.ResourceRequirements{Limits: corev1.ResourceList{"memory": resource.MustParse("1Gi")}}
	store := fake.NewClientBuilder().WithScheme(scheme).WithObjects(group, app).Build()
	require.NoError(t, store.Get(t.Context(), client.ObjectKeyFromObject(app), app))
	change := PodResourceAdjustment{UID: app.UID, ResourceVersion: app.ResourceVersion, GroupUID: group.UID, Changes: api.PodResourceOverride{Limits: map[string]string{"cpu": "2"}}}
	return store, group, app, change
}

func TestAdjustPodResources(t *testing.T) {
	c, g, app, edit := resizeFixture(t)
	key := client.ObjectKeyFromObject(app)
	ctx := t.Context()
	saved, err := AdjustPodResources(ctx, c, key, "Deployment", edit)
	require.NoError(t, err)
	require.NoError(t, c.Get(ctx, client.ObjectKeyFromObject(g), g))
	policy := g.Spec.Scheduling
	require.Equal(t, "5", policy.ResourceLimits.Resources.Cpu().String())
	require.Equal(t, "StrictFIFO", policy.QueueingStrategy)
	require.Equal(t, "1", policy.ResourceOverrides["team/Deployment/db"].Limits["cpu"])
	require.Equal(t, map[string]string{"cpu": "2", "memory": "1Gi"}, policy.ResourceOverrides[resizeTarget].Limits)
	require.NoError(t, c.Get(ctx, key, app))
	require.Equal(t, "2", app.Spec.Template.Spec.Resources.Limits.Cpu().String())
	require.Equal(t, "1Gi", app.Spec.Template.Spec.Resources.Limits.Memory().String())
	require.Equal(t, app.ResourceVersion, saved.GetResourceVersion())

	// Full application edits update the same record and keep unrelated template changes.
	edit.ResourceVersion = saved.GetResourceVersion()
	edit.Workload = saved.DeepCopy()
	require.NoError(t, unstructured.SetNestedField(edit.Workload.Object, "new", "spec", "template", "metadata", "annotations", "note"))
	edit.Changes = api.PodResourceOverride{Limits: map[string]string{"memory": ""}, Requests: map[string]string{"cpu": "500m"}}
	_, err = AdjustPodResources(ctx, c, key, "Deployment", edit)
	require.NoError(t, err)
	require.NoError(t, c.Get(ctx, key, app))
	require.Equal(t, "new", app.Spec.Template.Annotations["note"])
	require.Equal(t, "app:v1", app.Spec.Template.Spec.Containers[0].Image)
	require.Equal(t, "500m", app.Spec.Template.Spec.Resources.Requests.Cpu().String())
	require.NotContains(t, app.Spec.Template.Spec.Resources.Limits, corev1.ResourceMemory)
	require.NoError(t, c.Get(ctx, client.ObjectKeyFromObject(g), g))
	require.Equal(t, map[string]string{"cpu": "2", "memory": ""}, g.Spec.Scheduling.ResourceOverrides[resizeTarget].Limits)
	require.Equal(t, "500m", g.Spec.Scheduling.ResourceOverrides[resizeTarget].Requests["cpu"])
}

func TestAdjustPodResourcesRejectsStaleInputs(t *testing.T) {
	c, g, app, change := resizeFixture(t)
	for _, modify := range []func(*PodResourceAdjustment){
		func(x *PodResourceAdjustment) { x.UID = "replaced" },
		func(x *PodResourceAdjustment) { x.ResourceVersion = "old" },
		func(x *PodResourceAdjustment) { x.GroupUID = "wrong" },
		func(x *PodResourceAdjustment) { x.Workload = &unstructured.Unstructured{} },
		func(x *PodResourceAdjustment) { x.Changes.Annotations = map[string]string{api.GroupNameKey: "outside"} },
	} {
		edit := change
		modify(&edit)
		_, err := AdjustPodResources(t.Context(), c, client.ObjectKeyFromObject(app), "Deployment", edit)
		require.Error(t, err)
	}
	require.NoError(t, c.Get(t.Context(), client.ObjectKeyFromObject(g), g))
	require.NotContains(t, g.Spec.Scheduling.ResourceOverrides[resizeTarget].Limits, "cpu")
}

func TestAdjustPodResourcesFailure(t *testing.T) {
	for _, mode := range []string{"denied", "conflict", "pruned", "timeout", "concurrent", "new"} {
		t.Run(mode, func(t *testing.T) {
			store, g, app, edit := resizeFixture(t)
			ctx := t.Context()
			if mode == "new" {
				require.NoError(t, store.Get(ctx, client.ObjectKeyFromObject(g), g))
				g.Spec.Scheduling = nil
				require.NoError(t, store.Update(ctx, g))
			}
			workloadAttempts := 0
			c := interceptor.NewClient(store, interceptor.Funcs{
				Patch: func(ctx context.Context, c client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
					if group, ok := obj.(*api.AppGroup); ok {
						if mode == "pruned" {
							group.UID = g.UID
							return nil
						}
						return c.Patch(ctx, obj, patch, opts...)
					}
					workloadAttempts++
					require.NoError(t, c.Get(ctx, client.ObjectKeyFromObject(g), g))
					require.Equal(t, "2", g.Spec.Scheduling.ResourceOverrides[resizeTarget].Limits["cpu"])
					switch mode {
					case "timeout":
						return context.DeadlineExceeded
					case "concurrent":
						g.Spec.Scheduling.ResourceOverrides[resizeTarget].Limits["cpu"] = "3"
						require.NoError(t, c.Update(ctx, g))
					case "conflict":
						return apierrors.NewConflict(appsv1.Resource("deployments"), "web", errors.New("stale"))
					}
					return apierrors.NewForbidden(appsv1.Resource("deployments"), "web", errors.New("denied"))
				},
			})
			_, err := AdjustPodResources(ctx, c, client.ObjectKeyFromObject(app), "Deployment", edit)
			require.Error(t, err)
			require.NoError(t, store.Get(ctx, client.ObjectKeyFromObject(g), g))
			values := g.Spec.SchedulingPolicy().ResourceOverrides
			if mode == "pruned" {
				require.Zero(t, workloadAttempts)
				require.ErrorContains(t, err, "CRD")
				return
			}
			require.Equal(t, 1, workloadAttempts)
			switch mode {
			case "concurrent":
				require.ErrorContains(t, err, "未能恢复")
				require.Equal(t, "3", values[resizeTarget].Limits["cpu"])
			case "timeout":
				require.ErrorContains(t, err, "未知")
				require.Equal(t, "2", values[resizeTarget].Limits["cpu"])
			case "new":
				require.NotContains(t, values, resizeTarget)
				require.Nil(t, g.Spec.Scheduling)
			default:
				require.Equal(t, map[string]string{"memory": "1Gi"}, values[resizeTarget].Limits)
			}
		})
	}
}
