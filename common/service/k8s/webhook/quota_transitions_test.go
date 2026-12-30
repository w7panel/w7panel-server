package webhook

import (
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/w7panel/w7panel/common/service/k8s/appgroup"
	addon "github.com/w7panel/w7panel/k8s/pkg/apis/addon/v1alpha1"
	api "github.com/w7panel/w7panel/k8s/pkg/apis/appgroup/v1alpha1"
	apps "k8s.io/api/apps/v1"
	batch "k8s.io/api/batch/v1"
	v1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

func TestDisabledQueueJobQuota(t *testing.T) {
	g, d, c, m := newQuotaDeployment(t)
	g.Spec.Scheduling.QueueingStrategy = "Disabled"
	require.NoError(t, c.Update(t.Context(), g))
	syncQuotaFixture(t, g, c, d)
	// 组限 1 核，已有服务占用 500m。先保存周期定义，再触发一次执行。
	cron := &batch.CronJob{ObjectMeta: meta.ObjectMeta{Name: "daily", Namespace: "team", UID: "daily", Annotations: map[string]string{api.GroupNameKey: "team.q"}}}
	cron.Spec.JobTemplate.Spec.Template = *d.Spec.Template.DeepCopy()
	require.True(t, groupRequest(t, m, "CronJob", cron, nil).Allowed)
	require.NoError(t, c.Create(t.Context(), cron))
	job := func(name string) *batch.Job {
		return &batch.Job{ObjectMeta: meta.ObjectMeta{Name: name, Namespace: "team", UID: types.UID(name),
			Annotations: map[string]string{api.GroupNameKey: "team.q"}}, Spec: *cron.Spec.JobTemplate.Spec.DeepCopy()}
	}
	a := job("a")
	a.UID = ""
	require.True(t, groupRequest(t, m, "Job", a, nil).Allowed)
	require.False(t, ptr.Deref(a.Spec.Suspend, false))
	require.True(t, groupRequest(t, m, "Job", a, nil).Allowed, "a second admission pass must not reserve again")
	b := job("b")
	b.OwnerReferences = []meta.OwnerReference{{Kind: "CronJob", Name: cron.Name, UID: cron.UID, Controller: ptr.To(true)}}
	b.Annotations = nil
	b.Spec.Template.Annotations = nil
	resp := groupRequest(t, m, "Job", b, nil)
	require.False(t, resp.Allowed, "in-flight Job has already taken the last slot")
	require.Contains(t, resp.Result.Message, "cpu 配额不足")
	a.UID = "a"
	require.NoError(t, c.Create(t.Context(), a))
	pod := &v1.Pod{ObjectMeta: meta.ObjectMeta{Name: "p", Namespace: "team", UID: "p", Annotations: a.Spec.Template.Annotations,
		OwnerReferences: []meta.OwnerReference{{Kind: "Job", Name: a.Name, UID: a.UID, Controller: ptr.To(true)}}}, Spec: a.Spec.Template.Spec}
	require.True(t, groupRequest(t, m, "Pod", pod, nil).Allowed, "a reserved Job can create its first Pod before status catches up")
	require.NoError(t, c.Create(t.Context(), pod))
	extra := pod.DeepCopy()
	extra.Name, extra.UID = "extra", "extra"
	require.False(t, groupRequest(t, m, "Pod", extra, nil).Allowed)
	require.NoError(t, c.Delete(t.Context(), pod))
	syncQuotaFixture(t, g, c, a)
	require.Empty(t, g.Annotations["w7panel.com/template-reservations"])
	require.Zero(t, g.Status.Scheduling.Resources.Remaining.Cpu().Sign())
	require.False(t, groupRequest(t, m, "Job", b, nil).Allowed)
	require.True(t, groupRequest(t, m, "CronJob", cron.DeepCopy(), nil).Allowed, "the schedule itself needs no slots")
	paused := job("paused")
	paused.Spec.Suspend = ptr.To(true)
	require.True(t, groupRequest(t, m, "Job", paused, nil).Allowed)
	resume := paused.DeepCopy()
	resume.Spec.Suspend = ptr.To(false)
	require.False(t, groupRequest(t, m, "Job", resume, paused).Allowed)
	require.NoError(t, c.Delete(t.Context(), a))
	syncQuotaFixture(t, g, c)
	require.True(t, groupRequest(t, m, "Job", resume, paused).Allowed)
}

func TestDisabledQueueGeneratedJobNames(t *testing.T) {
	g, d, c, m := newQuotaDeployment(t)
	g.Spec.Scheduling.QueueingStrategy = "Disabled"
	require.NoError(t, c.Update(t.Context(), g))
	syncQuotaFixture(t, g, c, d)
	j := &batch.Job{ObjectMeta: meta.ObjectMeta{GenerateName: "daily-", Namespace: "team", Annotations: map[string]string{api.GroupNameKey: "team.q"}},
		Spec: batch.JobSpec{Template: d.Spec.Template}}
	second := j.DeepCopy()
	require.True(t, groupRequest(t, m, "Job", j, nil).Allowed)
	require.NotEmpty(t, j.Name)
	require.True(t, groupRequest(t, m, "Job", j, nil).Allowed)
	require.False(t, groupRequest(t, m, "Job", second, nil).Allowed)
}

func TestJobParallelismNeedsAdditionalQuota(t *testing.T) {
	for _, strategy := range []string{"Disabled", "BestEffortFIFO"} {
		t.Run(strategy, func(t *testing.T) {
			g, d, c, m := newQuotaDeployment(t)
			g.Spec.Scheduling.QueueingStrategy = strategy
			require.NoError(t, c.Update(t.Context(), g))
			require.NoError(t, c.Delete(t.Context(), d))
			j := &batch.Job{ObjectMeta: meta.ObjectMeta{Name: "a", Namespace: "team", UID: "a", Annotations: map[string]string{api.GroupNameKey: "team.q"}},
				Spec: batch.JobSpec{Template: d.Spec.Template, Parallelism: ptr.To[int32](1)}}
			require.NoError(t, c.Create(t.Context(), j))
			syncQuotaFixture(t, g, c, j)
			next := j.DeepCopy()
			next.Spec.Parallelism = ptr.To[int32](3)
			require.False(t, groupRequest(t, m, "Job", next, j).Allowed)
			next.Spec.Parallelism = ptr.To[int32](2)
			require.True(t, groupRequest(t, m, "Job", next, j).Allowed)
			syncQuotaFixture(t, g, c)
			require.NotEmpty(t, g.Annotations["w7panel.com/template-reservations"], "the old template has not yet changed parallelism")
			require.NoError(t, c.Update(t.Context(), next))
			syncQuotaFixture(t, g, c, next)
			require.Empty(t, g.Annotations["w7panel.com/template-reservations"])
			require.Zero(t, g.Status.Scheduling.Resources.Remaining.Cpu().Sign())
		})
	}
}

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

func TestDaemonSetAdmissionAndRollout(t *testing.T) {
	g, d, c, m := newQuotaDeployment(t)
	ds := &apps.DaemonSet{ObjectMeta: meta.ObjectMeta{Name: "agent", Namespace: "team", UID: "ds", Annotations: map[string]string{api.GroupNameKey: g.GroupName()}}}
	ds.Spec.Template = *d.Spec.Template.DeepCopy()
	ds.Spec.UpdateStrategy.RollingUpdate = &apps.RollingUpdateDaemonSet{MaxSurge: ptr.To(intstr.FromInt32(2)), MaxUnavailable: ptr.To(intstr.FromInt32(0))}
	ds.Spec.Template.Spec.NodeSelector = map[string]string{"pool": "app"}
	ds.Spec.Template.Spec.Affinity = &v1.Affinity{PodAntiAffinity: &v1.PodAntiAffinity{}}
	require.True(t, groupRequest(t, m, "DaemonSet", ds, nil).Allowed)
	require.True(t, appgroup.DaemonWaiting(ds))
	require.True(t, groupRequest(t, m, "DaemonSet", ds, nil).Allowed)
	require.EqualValues(t, 0, ds.Spec.UpdateStrategy.RollingUpdate.MaxSurge.IntVal)
	require.EqualValues(t, 1, ds.Spec.UpdateStrategy.RollingUpdate.MaxUnavailable.IntVal)
	require.NoError(t, c.Create(t.Context(), ds))
	node := &v1.Node{ObjectMeta: meta.ObjectMeta{Name: "a", Labels: map[string]string{"pool": "app"}}, Status: v1.NodeStatus{Conditions: []v1.NodeCondition{{Type: v1.NodeReady, Status: v1.ConditionTrue}}}}
	require.NoError(t, c.Create(t.Context(), node))
	waiting := ds.DeepCopy()
	withoutSnapshot := waiting.DeepCopy()
	delete(withoutSnapshot.Annotations, appgroup.DaemonAdmissionKey)
	require.False(t, groupRequest(t, m, "DaemonSet", withoutSnapshot, waiting).Allowed)
	next := waiting.DeepCopy()
	next.Spec.Template.Spec.Affinity.NodeAffinity = nil
	delete(next.Annotations, appgroup.DaemonAdmissionKey)
	require.False(t, groupRequest(t, m, "DaemonSet", next, waiting).Allowed)
	syncQuotaFixture(t, g, c, ds)
	require.Equal(t, []string{"a"}, schedulingItem(g, "DaemonSet", ds.Name, ds.UID).AdmittedNodes)
	require.Equal(t, map[string]string{"pool": "app"}, ds.Spec.Template.Spec.NodeSelector)
	base, _, err := appgroup.DaemonPlacement(ds)
	require.NoError(t, err)
	require.Equal(t, &v1.Affinity{PodAntiAffinity: &v1.PodAntiAffinity{}}, base.Spec.Affinity)
	require.True(t, groupRequest(t, m, "DaemonSet", ds, waiting).Allowed)
	next = ds.DeepCopy()
	next.Spec.Template.Spec.Containers[0].Resources.Limits["cpu"] = resource.MustParse("2")
	require.False(t, groupRequest(t, m, "DaemonSet", next, ds).Allowed)
	require.Empty(t, g.Annotations["w7panel.com/template-reservations"])
	require.EqualValues(t, 1000, g.Status.Scheduling.Resources.Allocated.Cpu().MilliValue())
	pod := &v1.Pod{ObjectMeta: *ds.Spec.Template.ObjectMeta.DeepCopy(), Spec: *ds.Spec.Template.Spec.DeepCopy()}
	pod.Name, pod.Namespace, pod.Spec.NodeName = "agent-a", "team", "a"
	pod.OwnerReferences = []meta.OwnerReference{{Kind: "DaemonSet", Name: ds.Name, UID: ds.UID, Controller: ptr.To(true)}}
	require.True(t, groupRequest(t, m, "Pod", pod, nil).Allowed)
	missing := pod.DeepCopy()
	missing.Spec.Containers[0].Resources.Limits = nil
	require.False(t, groupRequest(t, m, "Pod", missing, nil).Allowed)
	ds.Annotations[addon.ResumeAnnotation] = "saved"
	require.NoError(t, c.Update(t.Context(), ds))
	require.False(t, groupRequest(t, m, "Pod", pod, nil).Allowed)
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
	require.EqualValues(t, 500, g.Status.Scheduling.Resources.Allocated.Cpu().MilliValue())
	require.Zero(t, g.Status.Scheduling.Resources.Remaining.Cpu().Sign())
	p := &v1.Pod{ObjectMeta: ds.Spec.Template.ObjectMeta, Spec: ds.Spec.Template.Spec}
	p.Name, p.Namespace, p.Spec.NodeName = "outside", "team", "b"
	p.OwnerReferences = []meta.OwnerReference{{Kind: "DaemonSet", Name: ds.Name, UID: ds.UID, Controller: ptr.To(true)}}
	resp := groupRequest(t, m, "Pod", p, nil)
	require.False(t, resp.Allowed)
	p.Spec.NodeName = "a"
	require.True(t, groupRequest(t, m, "Pod", p, nil).Allowed)
	require.Equal(t, g.GroupName(), p.Annotations[api.GroupNameKey])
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

func TestResizeUsesDeclarationsOnly(t *testing.T) {
	for _, name := range []string{"missing", "high"} {
		t.Run(name, func(t *testing.T) {
			g, d, c, m := newQuotaDeployment(t)
			g.Status.Scheduling.Resources = &api.ResourceUsage{
				Allocated: v1.ResourceList{"cpu": resource.MustParse("500m")},
				Remaining: v1.ResourceList{"cpu": resource.MustParse("0")},
			}
			if name == "high" {
				g.Status.Scheduling.Resources.Used = v1.ResourceList{"cpu": resource.MustParse("2")}
			}
			pod := deploymentChild(t, c, d)
			pod.Status.Phase = v1.PodRunning
			require.NoError(t, c.Create(t.Context(), pod))
			g.Status.Scheduling.Items = append(g.Status.Scheduling.Items, api.AppGroupItem{Kind: "Pod", Name: pod.Name, Phase: "Associated"})
			require.NoError(t, c.Update(t.Context(), g))
			for _, tc := range []struct {
				cpu     string
				allowed bool
			}{{"250m", true}, {"1001m", false}, {"1", true}} {
				next := d.DeepCopy()
				next.Spec.Template.Spec.Containers[0].Resources.Limits["cpu"] = resource.MustParse(tc.cpu)
				resp := groupRequest(t, m, "Deployment", next, d)
				require.Equal(t, tc.allowed, resp.Allowed, tc.cpu)
			}
		})
	}
}

func TestTwoDiskChanges(t *testing.T) {
	for _, tc := range []struct {
		name           string
		shared, resync bool
	}{
		{"different-lag", false, false}, {"different-synced", false, true}, {"same-lag", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const disk = appgroup.ResourceRootfsDiskSize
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
			require.GreaterOrEqual(t, r.Remaining.Name(appgroup.ResourceRootfsDiskSize, resource.BinarySI).Sign(), 0)
			want := "6Gi"
			if tc.shared {
				want = "4Gi"
			}
			require.Zero(t, r.Allocated.Name(appgroup.ResourceRootfsDiskSize, resource.BinarySI).Cmp(resource.MustParse(want)))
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
	d.Annotations = map[string]string{api.GroupNameKey: "team.q"}
	next.Annotations = d.Annotations
	require.False(t, groupRequest(t, m, "Deployment", next, d).Allowed)
}

func TestCronJobChildrenDuringGroupDeletion(t *testing.T) {
	g, d, c, m := newQuotaDeployment(t)
	cron := &batch.CronJob{ObjectMeta: meta.ObjectMeta{Name: "cron", Namespace: "team", UID: "cron", Annotations: map[string]string{"meta.helm.sh/release-name": "q"}}}
	cron.Spec.JobTemplate.Annotations = map[string]string{api.GroupNameKey: g.GroupName()}
	require.NoError(t, c.Create(t.Context(), cron))
	g.Finalizers = []string{api.Finalizer}
	require.NoError(t, c.Update(t.Context(), g))
	require.NoError(t, c.Delete(t.Context(), g))

	for _, tc := range []struct {
		name        string
		annotations map[string]string
		allowed     bool
	}{
		{"explicit", cron.Spec.JobTemplate.Annotations, false},
		{"automatic", cron.Annotations, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			job := &batch.Job{ObjectMeta: meta.ObjectMeta{
				Name: tc.name, Namespace: "team", UID: types.UID(tc.name), Annotations: tc.annotations,
				OwnerReferences: []meta.OwnerReference{{Kind: "CronJob", Name: cron.Name, UID: cron.UID, Controller: ptr.To(true)}},
			}, Spec: batch.JobSpec{Template: *d.Spec.Template.DeepCopy(), Suspend: ptr.To(true)}}
			resumed := job.DeepCopy()
			resumed.Spec.Suspend = ptr.To(false)
			require.Equal(t, tc.allowed, groupRequest(t, m, "Job", resumed, job).Allowed)

			// 即使 Pod 模板有组名，也只看直接属主 Job 的归属。
			require.NoError(t, c.Create(t.Context(), resumed))
			pod := &v1.Pod{ObjectMeta: *resumed.Spec.Template.ObjectMeta.DeepCopy(), Spec: resumed.Spec.Template.Spec}
			pod.OwnerReferences = []meta.OwnerReference{{Kind: "Job", Name: resumed.Name, UID: resumed.UID, Controller: ptr.To(true)}}
			require.Equal(t, tc.allowed, groupRequest(t, m, "Pod", pod, nil).Allowed)
		})
	}
}

func TestRootCACheckedBeforePodSubmission(t *testing.T) {
	_, d, c, m := newQuotaDeployment(t)
	cert := d.DeepCopy()
	cert.Spec.Template.Annotations[rootCAInjectionAnnotation] = "true"
	cert.Spec.Template.Annotations[rootCABundleImageAnnotation] = "example.invalid/bundle"
	resp := groupRequest(t, m, "Deployment", cert, d)
	require.False(t, resp.Allowed)
	require.Contains(t, resp.Result.Message, "Pod 级")
	p := deploymentChild(t, c, d)
	p.Annotations = cert.Spec.Template.Annotations
	require.False(t, groupRequest(t, m, "Pod", p, nil).Allowed)
	cert.Spec.Template.Spec.Resources = &v1.ResourceRequirements{Limits: v1.ResourceList{"cpu": resource.MustParse("500m")}}
	require.True(t, groupRequest(t, m, "Deployment", cert, d).Allowed)
	p.Spec = *cert.Spec.Template.Spec.DeepCopy()
	require.True(t, groupRequest(t, m, "Pod", p, nil).Allowed)
	require.Equal(t, rootCABundleInitContainerName, p.Spec.InitContainers[0].Name)
}

// 调度状态已写入、Workload 和 DaemonSet 还未同步时，编辑不能提前创建 Pod。
func TestDaemonAdmissionWaitsForSchedulerPatch(t *testing.T) {
	g, d, c, m := newQuotaDeployment(t)
	ds := &apps.DaemonSet{ObjectMeta: meta.ObjectMeta{Name: "agent", Namespace: "team", UID: "ds", Annotations: map[string]string{api.GroupNameKey: g.GroupName()}}}
	ds.Spec.Template = *d.Spec.Template.DeepCopy()
	ds.Spec.Template.Spec.NodeSelector = map[string]string{"pool": "worker"}
	ds.Spec.Template.Spec.Affinity = &v1.Affinity{NodeAffinity: &v1.NodeAffinity{
		RequiredDuringSchedulingIgnoredDuringExecution: &v1.NodeSelector{NodeSelectorTerms: []v1.NodeSelectorTerm{
			{MatchExpressions: []v1.NodeSelectorRequirement{{Key: "region", Operator: v1.NodeSelectorOpIn, Values: []string{"east"}}}},
		}},
	}}
	g.Status.Scheduling.Items = append(g.Status.Scheduling.Items, api.AppGroupItem{
		Kind: "DaemonSet", Name: ds.Name, UID: string(ds.UID), DesiredReplicas: 1, AdmittedReplicas: 1, AdmittedNodes: []string{"new"},
	})
	require.NoError(t, c.Update(t.Context(), g))
	original := ds.DeepCopy()
	require.True(t, groupRequest(t, m, "DaemonSet", ds, nil).Allowed)
	waiting := map[string]string{"pool": "worker"}
	require.True(t, appgroup.DaemonWaiting(ds))
	require.Equal(t, waiting, ds.Spec.Template.Spec.NodeSelector)

	edit := original.DeepCopy()
	edit.Spec.Template.Spec.Containers[0].Image = "demo:next"
	require.True(t, groupRequest(t, m, "DaemonSet", edit, ds).Allowed)
	require.Equal(t, waiting, edit.Spec.Template.Spec.NodeSelector)
	require.True(t, appgroup.DaemonWaiting(edit))

	// 全量编辑遗漏快照但带着等待条件时，仍应保留原始亲和性。
	full := ds.DeepCopy()
	delete(full.Annotations, appgroup.DaemonAdmissionKey)
	full.Spec.Template.Spec.Containers[0].Image = "demo:next"
	require.True(t, groupRequest(t, m, "DaemonSet", full, ds).Allowed)
	require.True(t, appgroup.DaemonWaiting(full))
	base, _, err := appgroup.DaemonPlacement(full)
	require.NoError(t, err)
	require.Equal(t, original.Spec.Template.Spec.Affinity, base.Spec.Affinity)

	// 排队期间主动替换必需条件后，按用户的新条件选点。
	changed := ds.DeepCopy()
	changed.Spec.Template.Spec.Affinity = original.Spec.Template.Spec.Affinity.DeepCopy()
	changed.Spec.Template.Spec.Affinity.NodeAffinity.RequiredDuringSchedulingIgnoredDuringExecution.NodeSelectorTerms[0].MatchExpressions[0].Values[0] = "west"
	wanted := changed.Spec.Template.Spec.Affinity.DeepCopy()
	require.True(t, groupRequest(t, m, "DaemonSet", changed, ds).Allowed)
	require.True(t, appgroup.DaemonWaiting(changed))
	base, _, err = appgroup.DaemonPlacement(changed)
	require.NoError(t, err)
	require.Equal(t, wanted, base.Spec.Affinity)

	paused := original.DeepCopy()
	paused.Annotations[addon.ResumeAnnotation] = "saved"
	resumed := original.DeepCopy()
	require.True(t, groupRequest(t, m, "DaemonSet", resumed, paused).Allowed)
	require.Equal(t, waiting, resumed.Spec.Template.Spec.NodeSelector)
	require.True(t, appgroup.DaemonWaiting(resumed))

	release := edit.DeepCopy()
	require.NoError(t, appgroup.SetDaemonAdmission(release, []string{"new"}))
	r := groupRequest(t, m, "DaemonSet", release, edit)
	require.True(t, r.Allowed)
	require.Empty(t, r.Patches)
	require.Equal(t, map[string]string{"pool": "worker"}, release.Spec.Template.Spec.NodeSelector)
	// 节点名单有新决定但还未写回时，普通升级保持已经生效的节点。
	running := original.DeepCopy()
	require.NoError(t, appgroup.SetDaemonAdmission(running, []string{"old"}))
	next := original.DeepCopy()
	next.Spec.Template.Spec.Containers[0].Image = "demo:next"
	require.True(t, groupRequest(t, m, "DaemonSet", next, running).Allowed)
	_, active, err := appgroup.DaemonPlacement(next)
	require.NoError(t, err)
	require.Equal(t, []string{"old"}, active)
	require.False(t, appgroup.DaemonWaiting(next))
}
