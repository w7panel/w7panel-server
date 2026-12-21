package webhook

import (
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/w7panel/w7panel/common/service/k8s/appgroup"
	api "github.com/w7panel/w7panel/k8s/pkg/apis/appgroup/v1alpha1"
	apps "k8s.io/api/apps/v1"
	batch "k8s.io/api/batch/v1"
	v1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

func syncQuotaFixture(t *testing.T, g *api.AppGroup, c client.Client, obs ...client.Object) {
	t.Helper()
	r := &appgroup.Reconciler{Client: c}
	for range 7 {
		_, err := r.Reconcile(t.Context(), ctrl.Request{NamespacedName: client.ObjectKeyFromObject(g)})
		require.NoError(t, err)
	}
	for _, o := range append(obs, g) {
		require.NoError(t, c.Get(t.Context(), client.ObjectKeyFromObject(o), o))
	}
}

func TestTwoTemplateChanges(t *testing.T) {
	g, d, c, m := newQuotaDeployment(t)
	d.Spec.Template.Spec.Containers[0].Resources.Limits["cpu"] = resource.MustParse("250m")
	require.NoError(t, c.Update(t.Context(), d))
	b := d.DeepCopy()
	b.Name, b.UID, b.ResourceVersion = "worker", "worker", ""
	b.Spec.Template.Labels["app"] = "worker"
	b.Spec.Selector.MatchLabels["app"] = "worker"
	require.NoError(t, c.Create(t.Context(), b))
	syncQuotaFixture(t, g, c, d, b)
	require.EqualValues(t, 500, g.Status.Scheduling.Resources.Remaining.Cpu().MilliValue())
	for _, o := range []*apps.Deployment{d, b} {
		next := o.DeepCopy()
		next.Spec.Template.Spec.Containers[0].Resources.Limits["cpu"] = resource.MustParse("750m")
		resp := groupRequest(t, m, "Deployment", next, o)
		require.Equal(t, o == d, resp.Allowed)
		if resp.Allowed {
			require.True(t, groupRequest(t, m, "Deployment", next, o).Allowed)
			require.NoError(t, c.Update(t.Context(), next))
		}
	}
	syncQuotaFixture(t, g, c, d, b)
	p := deploymentChild(t, c, d)
	podResp := groupRequest(t, m, "Pod", p, nil)
	s := g.Status.Scheduling
	require.True(t, podResp.Allowed)
	require.Zero(t, s.Resources.Remaining.Cpu().Sign())
	require.Empty(t, g.Annotations["w7panel.com/template-reservations"])
}

func TestLegacyHelmDaemon(t *testing.T) {
	g, d, c, m := newQuotaDeployment(t)
	require.NoError(t, c.Delete(t.Context(), d))
	require.NoError(t, c.Delete(t.Context(), g))
	d.Spec.Template.Annotations = nil
	ds := &apps.DaemonSet{ObjectMeta: meta.ObjectMeta{Name: "agent", Namespace: "team", UID: "ds", Annotations: map[string]string{"meta.helm.sh/release-name": "q"}}, Spec: apps.DaemonSetSpec{Template: d.Spec.Template, Selector: d.Spec.Selector}}
	require.True(t, groupRequest(t, m, "DaemonSet", ds, nil).Allowed)
	require.NoError(t, c.Create(t.Context(), ds))
	g.ResourceVersion = ""
	g.Status.Scheduling = nil
	g.Spec.Scheduling.ResourceLimits.Resources["cpu"] = resource.MustParse("500m")
	require.NoError(t, c.Create(t.Context(), g))
	for _, name := range []string{"a", "b"} {
		n := &v1.Node{ObjectMeta: meta.ObjectMeta{Name: name}, Status: v1.NodeStatus{Conditions: []v1.NodeCondition{{Type: v1.NodeReady, Status: v1.ConditionTrue}}}}
		require.NoError(t, c.Create(t.Context(), n))
	}
	syncQuotaFixture(t, g, c, ds)
	item := schedulingItem(g, "DaemonSet", ds.Name, ds.UID)
	require.NotNil(t, item)
	require.Equal(t, []string{"a"}, item.AdmittedNodes)
	p := &v1.Pod{ObjectMeta: ds.Spec.Template.ObjectMeta, Spec: ds.Spec.Template.Spec}
	p.Name, p.Namespace, p.Spec.NodeName = "outside", "team", "b"
	p.OwnerReferences = []meta.OwnerReference{{Kind: "DaemonSet", Name: ds.Name, UID: ds.UID, Controller: ptr.To(true)}}
	resp := groupRequest(t, m, "Pod", p, nil)
	require.False(t, resp.Allowed)
	p.Spec.NodeName = "a"
	require.True(t, groupRequest(t, m, "Pod", p, nil).Allowed)
	require.Equal(t, g.LogicalCopy().Name, p.Annotations[api.GroupNameKey])
	p.Annotations = nil // 已有 Pod 没有经过新准入，重算也必须找到它。
	p.Spec.NodeName = "b"
	require.NoError(t, c.Create(t.Context(), p))
	syncQuotaFixture(t, g, c, ds)
	require.Equal(t, []string{"b"}, schedulingItem(g, "DaemonSet", ds.Name, ds.UID).AdmittedNodes)
}

func TestHelmCancelScale(t *testing.T) {
	g, d, c, m := newQuotaDeployment(t)
	d.Annotations = map[string]string{"meta.helm.sh/release-name": "q", "meta.helm.sh/release-namespace": "team"}
	d.Spec.Template.Annotations = nil
	require.NoError(t, c.Update(t.Context(), d))
	syncQuotaFixture(t, g, c, d)
	for _, want := range []int32{3, 2} {
		next := d.DeepCopy()
		next.Spec.Replicas = ptr.To(want)
		if want == 2 {
			next.Annotations[desiredReplicasAnnotation] = "2"
		}
		require.True(t, groupRequest(t, m, "Deployment", next, d).Allowed)
		require.NoError(t, c.Update(t.Context(), next))
		syncQuotaFixture(t, g, c, d)
		item := schedulingItem(g, "Deployment", d.Name, d.UID)
		require.Equal(t, want, item.DesiredReplicas)
		require.EqualValues(t, 2, *d.Spec.Replicas)
		if want == 3 {
			renamed := d.DeepCopy()
			renamed.Annotations["title"] = "new"
			require.True(t, groupRequest(t, m, "Deployment", renamed, d).Allowed)
			require.NoError(t, c.Update(t.Context(), renamed))
			syncQuotaFixture(t, g, c, d)
			require.EqualValues(t, 3, schedulingItem(g, "Deployment", d.Name, d.UID).DesiredReplicas)
		}
	}
	g.Spec.Scheduling.ResourceLimits.Resources["cpu"] = resource.MustParse("1500m")
	require.NoError(t, c.Update(t.Context(), g))
	syncQuotaFixture(t, g, c, d)
	require.EqualValues(t, 2, *d.Spec.Replicas)
}

func TestCronAutoBindingSource(t *testing.T) {
	_, d, c, m := newQuotaDeployment(t)
	cron := &batch.CronJob{ObjectMeta: meta.ObjectMeta{Name: "cron", Namespace: "team", UID: "cron", Annotations: map[string]string{"meta.helm.sh/release-name": "q"}}}
	cron.Spec.Schedule = "0 * * * *"
	cron.Spec.JobTemplate.Spec.Template = d.Spec.Template
	cron.Spec.JobTemplate.Spec.Template.Annotations = nil
	cron.Spec.JobTemplate.Spec.Template.Spec.RestartPolicy = "Never"
	require.True(t, groupRequest(t, m, "CronJob", cron, nil).Allowed)
	require.NoError(t, c.Create(t.Context(), cron))
	j := &batch.Job{ObjectMeta: meta.ObjectMeta{Name: "nightly", Namespace: "team", UID: "nightly", Annotations: cron.Spec.JobTemplate.Annotations, OwnerReferences: []meta.OwnerReference{{Kind: "CronJob", Name: cron.Name, UID: cron.UID, Controller: ptr.To(true)}}}, Spec: cron.Spec.JobTemplate.Spec}
	require.True(t, groupRequest(t, m, "Job", j, nil).Allowed)
	require.Empty(t, appgroup.SchedulingAnnotations(j)[api.GroupNameKey], "automatic child classified as explicitly bound")
}

func TestNoMetricsResize(t *testing.T) {
	g, d, c, m := newQuotaDeployment(t)
	g.Status.Scheduling.Resources = &api.ResourceUsage{Allocated: v1.ResourceList{"cpu": resource.MustParse("500m")}, Remaining: v1.ResourceList{"cpu": resource.MustParse("500m")}, Used: nil}
	pod := deploymentChild(t, c, d)
	pod.Status.Phase = v1.PodRunning
	require.NoError(t, c.Create(t.Context(), pod))
	g.Status.Scheduling.Items = append(g.Status.Scheduling.Items, api.AppGroupItem{Kind: "Pod", Name: pod.Name, Phase: "Associated"})
	require.NoError(t, c.Update(t.Context(), g))
	next := d.DeepCopy()
	next.Spec.Template.Spec.Containers[0].Resources.Limits["cpu"] = resource.MustParse("1")
	resp := groupRequest(t, m, "Deployment", next, d)
	require.False(t, resp.Allowed)
	less := d.DeepCopy()
	less.Spec.Template.Spec.Containers[0].Resources.Limits["cpu"] = resource.MustParse("250m")
	require.True(t, groupRequest(t, m, "Deployment", less, d).Allowed)
	g.Status.Scheduling.Resources.Used = v1.ResourceList{"cpu": resource.MustParse("100m")}
	require.NoError(t, c.Update(t.Context(), g))
	require.True(t, groupRequest(t, m, "Deployment", next, d).Allowed)
}

func TestTwoDiskChanges(t *testing.T) {
	for _, tc := range []struct {
		name           string
		shared, resync bool
	}{
		{"different-lag", false, false}, {"different-synced", false, true}, {"same-lag", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const disk = v1.ResourceEphemeralStorage
			const key = "sysrunc.io/rootfs-disk-size"
			const volume = "sysrunc.io/rootfs-disk-volume"
			g, a, c, m := newQuotaDeployment(t)
			g.Spec.Scheduling.ResourceLimits = api.ResourceLimits{CoveredResources: []v1.ResourceName{disk}, Resources: v1.ResourceList{disk: resource.MustParse("6Gi")}}
			require.NoError(t, c.Update(t.Context(), g))
			a.Spec.Template.Annotations[key] = "2Gi"
			a.Spec.Template.Annotations[volume] = "vol-a"
			require.NoError(t, c.Update(t.Context(), a))
			b := a.DeepCopy()
			b.Name, b.UID, b.ResourceVersion = "worker", "worker", ""
			b.Spec.Template.Labels["app"] = "worker"
			b.Spec.Selector.MatchLabels["app"] = "worker"
			if !tc.shared {
				b.Spec.Template.Annotations[volume] = "vol-b"
			}
			require.NoError(t, c.Create(t.Context(), b))
			syncQuotaFixture(t, g, c, a, b)
			for _, o := range []*apps.Deployment{a, b} {
				next := o.DeepCopy()
				next.Spec.Template.Annotations[key] = "4Gi"
				resp := groupRequest(t, m, "Deployment", next, o)
				require.Equal(t, o == a || tc.shared, resp.Allowed)
				if resp.Allowed {
					require.NoError(t, c.Update(t.Context(), next))
				}
				if tc.resync {
					syncQuotaFixture(t, g, c, a, b)
				}
			}
			syncQuotaFixture(t, g, c, a, b)
			r := g.Status.Scheduling.Resources
			require.GreaterOrEqual(t, r.Remaining.StorageEphemeral().Sign(), 0)
			want := "6Gi"
			if tc.shared {
				want = "4Gi"
			}
			require.Zero(t, r.Allocated.StorageEphemeral().Cmp(resource.MustParse(want)))
		})
	}
}

func TestHelmReleaseDuringStandaloneDeletion(t *testing.T) {
	g, d, c, m := newQuotaDeployment(t)
	d.Annotations = map[string]string{"meta.helm.sh/release-name": "q"}
	d.Spec.Replicas = ptr.To[int32](0)
	require.NoError(t, c.Update(t.Context(), d))
	g.Finalizers = []string{api.Finalizer}
	require.NoError(t, c.Update(t.Context(), g))
	require.NoError(t, c.Delete(t.Context(), g))
	next := d.DeepCopy()
	next.Spec.Replicas = ptr.To[int32](1)
	require.True(t, groupRequest(t, m, "Deployment", next, d).Allowed)
	require.EqualValues(t, 1, *next.Spec.Replicas)
	job := &batch.Job{ObjectMeta: meta.ObjectMeta{Name: "work", Namespace: "team", Annotations: d.Annotations}, Spec: batch.JobSpec{Suspend: ptr.To(true)}}
	resumed := job.DeepCopy()
	resumed.Spec.Suspend = ptr.To(false)
	require.True(t, groupRequest(t, m, "Job", resumed, job).Allowed)
	// 同空间显式绑定资源仍由清理控制器删除，不能再次启动。
	d.Annotations = map[string]string{api.GroupNameKey: "q"}
	next.Annotations = d.Annotations
	require.False(t, groupRequest(t, m, "Deployment", next, d).Allowed)
}
