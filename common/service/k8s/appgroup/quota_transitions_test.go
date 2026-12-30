package appgroup

import (
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	addon "github.com/w7panel/w7panel/k8s/pkg/apis/addon/v1alpha1"
	api "github.com/w7panel/w7panel/k8s/pkg/apis/appgroup/v1alpha1"
	apps "k8s.io/api/apps/v1"
	batch "k8s.io/api/batch/v1"
	v1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/event"
)

func quotaFixture(t *testing.T, dimension v1.ResourceName, limit string, resources ...client.Object) (*api.AppGroup, client.Client, func()) {
	s := runtime.NewScheme()
	require.NoError(t, clientgoscheme.AddToScheme(s))
	require.NoError(t, api.AddToScheme(s))
	g := (&api.AppGroup{ObjectMeta: meta.ObjectMeta{Name: "q", Namespace: "team", UID: "g"}, Spec: api.AppGroupSpec{Scheduling: &api.SchedulingSpec{ResourceLimits: api.ResourceLimits{CoveredResources: []v1.ResourceName{dimension}, Resources: v1.ResourceList{dimension: resource.MustParse(limit)}}}}}).ClusterCopy()
	c := fake.NewClientBuilder().WithScheme(s).WithObjects(g).WithObjects(resources...).Build()
	r := &Reconciler{Client: c}
	return g, c, func() {
		for range 7 {
			_, err := r.Reconcile(t.Context(), ctrl.Request{NamespacedName: client.ObjectKeyFromObject(g)})
			require.NoError(t, err)
		}
		for _, o := range append(resources, g) {
			require.NoError(t, c.Get(t.Context(), client.ObjectKeyFromObject(o), o))
		}
	}
}

func quotaObjectMeta(name string) meta.ObjectMeta {
	return meta.ObjectMeta{Name: name, Namespace: "team", UID: types.UID(name), Annotations: map[string]string{api.GroupNameKey: "team.q"}}
}

func quotaDeployment(name string, n int32) *apps.Deployment {
	d := &apps.Deployment{ObjectMeta: quotaObjectMeta(name), Spec: apps.DeploymentSpec{Replicas: ptr.To(n)}}
	d.Spec.Template.Annotations = map[string]string{api.GroupNameKey: "team.q"}
	d.Spec.Template.Spec.Containers = []v1.Container{{Name: "main", Image: "demo", Resources: v1.ResourceRequirements{Limits: v1.ResourceList{v1.ResourceCPU: resource.MustParse("500m")}}}}
	return d
}

func setSystemDisk(d *apps.Deployment, size string) {
	d.Spec.Template.Annotations[rootfsSizeAnnotation] = size
}

func TestAppGroupPartialAdmissionAndTemplateChange(t *testing.T) {
	d := quotaDeployment("web", 0)
	d.Annotations[desiredReplicasAnnotation] = "3"
	d.Spec.Template.Annotations["kubernetes.io/ingress-bandwidth"] = "4M"
	d.Spec.Template.Annotations["kubernetes.io/egress-bandwidth"] = "1M"
	d.Spec.Template.Annotations[rootfsVolumeAnnotation] = "shared"
	setSystemDisk(d, "2Gi")
	d.Spec.Template.Spec.InitContainers = []v1.Container{{Name: "init", Resources: v1.ResourceRequirements{
		Limits: v1.ResourceList{v1.ResourceCPU: resource.MustParse("100m")},
	}}}
	svc := &v1.Service{ObjectMeta: quotaObjectMeta("frontend")}
	g, c, run := quotaFixture(t, "ingress-bandwidth", "10M", d, svc)
	run()
	require.Len(t, g.Status.Scheduling.Items, 2)
	item := g.Status.Scheduling.Items[0]
	require.Equal(t, "Deployment", item.Kind)
	require.Equal(t, "web", item.Name)
	require.Equal(t, string(d.UID), item.UID)
	require.EqualValues(t, 2, item.AdmittedReplicas)
	require.EqualValues(t, 2, *d.Spec.Replicas)
	require.True(t, g.Status.Scheduling.Resources.Allocated["egress-bandwidth"].Equal(resource.MustParse("2M")))
	require.Equal(t, "Queued", g.Status.Scheduling.Items[0].Phase)
	require.EqualValues(t, 3, g.Status.Scheduling.Items[0].DesiredReplicas)
	require.Equal(t, "Associated", g.Status.Scheduling.Items[1].Phase)
	usage := g.Status.Scheduling.Resources
	require.EqualValues(t, 1200, usage.Allocated.Cpu().MilliValue())
	require.True(t, usage.Allocated[ResourceRootfsDiskSize].Equal(resource.MustParse("2Gi")))
	require.True(t, usage.Remaining["ingress-bandwidth"].Equal(resource.MustParse("2M")))
	require.True(t, usage.Pending["ingress-bandwidth"].Equal(resource.MustParse("4M")))
	require.NotContains(t, usage.Pending, ResourceRootfsDiskSize)

	// 只更新注解，新画像应在同一轮准入计算中生效。
	d.Spec.Template.Annotations["kubernetes.io/ingress-bandwidth"] = "3M"
	setSystemDisk(d, "4Gi")
	require.NoError(t, c.Update(t.Context(), d))
	run()
	require.EqualValues(t, 3, *d.Spec.Replicas)
	require.EqualValues(t, 3, g.Status.Scheduling.Items[0].AdmittedReplicas)
	require.True(t, g.Status.Scheduling.Resources.Allocated[ResourceRootfsDiskSize].Equal(resource.MustParse("4Gi")))
	require.True(t, g.Status.Scheduling.Resources.Remaining["ingress-bandwidth"].Equal(resource.MustParse("1M")))
	require.Empty(t, g.Status.Scheduling.Resources.Pending)
	// 纯模板变更不影响用量时，不应写入组或复制模板内容。
	before := g.ResourceVersion
	d.Spec.Template.Annotations[rootfsVolumeAnnotation] = "replacement"
	d.Spec.Template.Spec.Containers[0].Image = "demo:next"
	require.NoError(t, c.Update(t.Context(), d))
	run()
	require.Equal(t, before, g.ResourceVersion)
	d.Annotations[desiredReplicasAnnotation] = "1"
	require.NoError(t, c.Update(t.Context(), d))
	run()
	require.EqualValues(t, 1, g.Status.Scheduling.Items[0].AdmittedReplicas)
	require.True(t, g.Status.Scheduling.Resources.Remaining["ingress-bandwidth"].Equal(resource.MustParse("7M")))
	require.EqualValues(t, 500, d.Spec.Template.Spec.Containers[0].Resources.Limits.Cpu().MilliValue())
	require.Nil(t, d.Spec.Template.Spec.Resources)
}

func TestSchedulingRebuildsUsageFromControllers(t *testing.T) {
	d := quotaDeployment("web", 1)
	d.Annotations[desiredReplicasAnnotation] = "2"
	g, c, run := quotaFixture(t, "cpu", "750m", d)
	check := func() {
		t.Helper()
		run()
		require.Len(t, g.Status.Scheduling.Items, 1)
		item := g.Status.Scheduling.Items[0]
		require.Equal(t, string(d.UID), item.UID)
		require.EqualValues(t, 1, item.AdmittedReplicas)
		require.EqualValues(t, 1, *d.Spec.Replicas)
		require.EqualValues(t, 500, g.Status.Scheduling.Resources.Allocated.Cpu().MilliValue())
		require.EqualValues(t, 250, g.Status.Scheduling.Resources.Remaining.Cpu().MilliValue())
		require.EqualValues(t, 500, g.Status.Scheduling.Resources.Pending.Cpu().MilliValue())
	}
	check()
	g.Status.Scheduling.Resources.Allocated["cpu"] = resource.MustParse("1m")
	g.Status.Scheduling.Items[0].AdmittedReplicas = 3
	g.Status.Scheduling.Items = append(g.Status.Scheduling.Items, api.AppGroupItem{Kind: "Job", Name: "gone", UID: "gone", AdmittedReplicas: 1})
	require.NoError(t, c.Update(t.Context(), g))
	check()
	// 同名重建后按新控制器的目标重新计算，不继承旧的排队请求。
	require.NoError(t, c.Delete(t.Context(), d))
	*d = *quotaDeployment("web", 1)
	d.UID = "replacement"
	require.NoError(t, c.Create(t.Context(), d))
	run()
	require.Equal(t, "replacement", g.Status.Scheduling.Items[0].UID)
	require.EqualValues(t, 1, g.Status.Scheduling.Items[0].DesiredReplicas)
	require.Empty(t, g.Status.Scheduling.Resources.Pending)
}

func TestQueueSwitchPreservesQuotaAndWaitingJobs(t *testing.T) {
	d := quotaDeployment("web", 1)
	waiting := &batch.Job{ObjectMeta: quotaObjectMeta("waiting"), Spec: batch.JobSpec{Template: d.Spec.Template, Suspend: ptr.To(true)}}
	waiting.Annotations[desiredSuspendAnnotation] = "false"
	paused := waiting.DeepCopy()
	paused.Name, paused.UID = "paused", "paused"
	paused.Annotations[desiredSuspendAnnotation] = "true"
	g, store, run := quotaFixture(t, pods, "1", d, waiting, paused)
	run()
	g.Spec.Scheduling.QueueingStrategy = "Disabled"
	require.NoError(t, store.Update(t.Context(), g))
	run()
	require.True(t, *waiting.Spec.Suspend)
	require.True(t, *paused.Spec.Suspend)
	require.Zero(t, g.Status.Scheduling.Resources.Remaining.Pods().Value())
	require.EqualValues(t, 1, g.Status.Scheduling.Resources.Pending.Pods().Value())
	require.EqualValues(t, 1, g.Status.Scheduling.Resources.Allocated.Pods().Value())
	require.Equal(t, "Deployment", g.Status.Scheduling.Items[0].Kind)
	require.EqualValues(t, 1, g.Status.Scheduling.Items[0].AdmittedReplicas)
	g.Spec.Scheduling.ResourceLimits.Resources[pods] = resource.MustParse("2")
	require.NoError(t, store.Update(t.Context(), g))
	run()
	require.False(t, *waiting.Spec.Suspend)
	require.True(t, *paused.Spec.Suspend)
	require.EqualValues(t, 2, g.Status.Scheduling.Resources.Allocated.Pods().Value())
	g.Spec.Scheduling.ResourceLimits.CoveredResources = nil
	require.NoError(t, store.Update(t.Context(), g))
	run()
	require.Empty(t, g.Status.Scheduling.Resources.Remaining)
	require.True(t, *paused.Spec.Suspend)
}

func TestImmediateJobReservation(t *testing.T) {
	g, store, run := quotaFixture(t, pods, "1")
	g.Spec.Scheduling.QueueingStrategy = "Disabled"
	require.NoError(t, store.Update(t.Context(), g))
	run()
	snapshot := g.LogicalCopy()
	a, b := &batch.Job{ObjectMeta: quotaObjectMeta("a")}, &batch.Job{ObjectMeta: quotaObjectMeta("b")}
	require.NoError(t, ReserveJob(t.Context(), store, store, snapshot, a, 0, true))
	require.NoError(t, ReserveJob(t.Context(), store, store, snapshot, b, 0, false))
	require.True(t, apierrors.IsConflict(ReserveJob(t.Context(), store, store, snapshot, a, 0, false)))
	run()
	require.ErrorContains(t, ReserveJob(t.Context(), store, store, g.LogicalCopy(), a, 0, false), "pods 配额不足")
}

func TestDiskHandover(t *testing.T) {
	a, b, c := quotaDeployment("a", 1), quotaDeployment("b", 1), quotaDeployment("c", 0)
	setSystemDisk(a, "3Gi")
	setSystemDisk(b, "3Gi")
	setSystemDisk(c, "2Gi")
	a.Annotations[desiredReplicasAnnotation] = "0"
	c.Annotations[desiredReplicasAnnotation] = "1"
	p := &v1.Pod{ObjectMeta: quotaObjectMeta("a-old"), Status: v1.PodStatus{Phase: v1.PodRunning}}
	p.Annotations[rootfsSizeAnnotation] = "3Gi"
	rs := &apps.ReplicaSet{ObjectMeta: quotaObjectMeta("rs")}
	rs.OwnerReferences = []meta.OwnerReference{{Kind: "Deployment", Name: a.Name, UID: a.UID, Controller: ptr.To(true)}}
	p.OwnerReferences = []meta.OwnerReference{{Kind: "ReplicaSet", Name: rs.Name, UID: rs.UID, Controller: ptr.To(true)}}
	g, store, run := quotaFixture(t, ResourceRootfsDiskSize, "6Gi", a, b, c, p, rs)
	run()
	r := g.Status.Scheduling.Resources
	require.Zero(t, *c.Spec.Replicas)
	require.Zero(t, r.Allocated.Name(ResourceRootfsDiskSize, resource.BinarySI).Cmp(resource.MustParse("6Gi")))
	require.Zero(t, r.Pending.Name(ResourceRootfsDiskSize, resource.BinarySI).Cmp(resource.MustParse("2Gi")))
	p.Status.Phase = v1.PodSucceeded
	require.NoError(t, store.Status().Update(t.Context(), p))
	run()
	require.EqualValues(t, 1, *c.Spec.Replicas)
}

func cleanupStandalone(t *testing.T, c client.Client, g *api.AppGroup) {
	t.Helper()
	require.NoError(t, c.Delete(t.Context(), g))
	var err error
	for range 4 {
		require.NoError(t, c.Get(t.Context(), client.ObjectKeyFromObject(g), g))
		err = cleanupGroupResources(t.Context(), c, g.LogicalCopy())
		if err == nil {
			break
		}
	}
	require.NoError(t, err)
}

func TestCancelledTargetSurvivesCleanupRetry(t *testing.T) {
	for _, target := range []string{"0", "1"} {
		t.Run(target, func(t *testing.T) {
			d := quotaDeployment("web", 1)
			d.Annotations = map[string]string{"meta.helm.sh/release-name": "q", desiredReplicasAnnotation: "3"}
			g, c, run := quotaFixture(t, v1.ResourceCPU, "500m", d)
			run()
			require.EqualValues(t, 3, g.Status.Scheduling.Items[0].DesiredReplicas)
			d.Annotations[desiredReplicasAnnotation] = target
			require.NoError(t, c.Update(t.Context(), d))
			cleanupStandalone(t, c, g)
			require.NoError(t, cleanupGroupResources(t.Context(), c, g.LogicalCopy()))
			require.NoError(t, c.Get(t.Context(), client.ObjectKeyFromObject(d), d))
			require.Equal(t, target, strconv.Itoa(int(*d.Spec.Replicas)))
			require.NotContains(t, d.Annotations, desiredReplicasAnnotation)
		})
	}
}

func TestReleaseRetainedTargets(t *testing.T) {
	d := quotaDeployment("web", 0)
	d.Annotations = map[string]string{"meta.helm.sh/release-name": "q", desiredReplicasAnnotation: "1"}
	j := &batch.Job{ObjectMeta: quotaObjectMeta("work"), Spec: batch.JobSpec{Suspend: ptr.To(true), Template: *d.Spec.Template.DeepCopy()}}
	j.Annotations = map[string]string{"meta.helm.sh/release-name": "q", desiredSuspendAnnotation: "false"}
	paused := j.DeepCopy()
	paused.Name, paused.UID = "paused", "paused"
	paused.Annotations[desiredSuspendAnnotation] = "true"
	g, c, run := quotaFixture(t, v1.ResourceCPU, "250m", d, j, paused)
	run()
	require.Zero(t, *d.Spec.Replicas)
	require.True(t, *j.Spec.Suspend)
	cleanupStandalone(t, c, g)
	for _, o := range []client.Object{d, j, paused} {
		require.NoError(t, c.Get(t.Context(), client.ObjectKeyFromObject(o), o))
	}
	require.EqualValues(t, 1, *d.Spec.Replicas)
	require.False(t, *j.Spec.Suspend)
	require.True(t, *paused.Spec.Suspend)
}

func TestHelmGeneratedJobCleanup(t *testing.T) {
	cron := &batch.CronJob{ObjectMeta: quotaObjectMeta("cron")}
	cron.Annotations = map[string]string{"meta.helm.sh/release-name": "q"}
	cron.Spec.JobTemplate.Annotations = map[string]string{api.GroupNameKey: "team.q"}
	cron.Spec.JobTemplate.Spec.Template.Spec.RestartPolicy = "Never"
	j := &batch.Job{ObjectMeta: quotaObjectMeta("nightly"), Spec: cron.Spec.JobTemplate.Spec}
	j.Annotations = cron.Spec.JobTemplate.Annotations
	j.OwnerReferences = []meta.OwnerReference{{Kind: "CronJob", Name: cron.Name, UID: cron.UID, Controller: ptr.To(true)}}
	j.Spec.Suspend = ptr.To(false)
	// 同一个 Helm CronJob 的子任务按自身归属清理，父任务和模板匹配也不能豁免显式绑定。
	automatic := j.DeepCopy()
	automatic.Name, automatic.UID = "automatic", "automatic"
	automatic.Annotations = map[string]string{"meta.helm.sh/release-name": "q", "meta.helm.sh/release-namespace": "team"}
	automatic.Spec.Template.Annotations = map[string]string{api.GroupNameKey: "team.q"}
	g, c, run := quotaFixture(t, "pods", "2", cron, j, automatic)
	run()
	cleanupStandalone(t, c, g)
	require.NoError(t, c.Get(t.Context(), client.ObjectKeyFromObject(cron), cron))
	require.NoError(t, c.Get(t.Context(), client.ObjectKeyFromObject(automatic), automatic))
	require.True(t, apierrors.IsNotFound(c.Get(t.Context(), client.ObjectKeyFromObject(j), j)))
}

func TestExistingHelmBadSize(t *testing.T) {
	d := quotaDeployment("old", 1)
	d.Annotations = map[string]string{"meta.helm.sh/release-name": "q"}
	d.Spec.Template.Annotations = map[string]string{rootfsSizeAnnotation: "bad-size"}
	other := quotaDeployment("waiting", 0)
	other.Annotations[desiredReplicasAnnotation] = "1"
	_, _, run := quotaFixture(t, "pods", "3", d, other)
	run()
	require.EqualValues(t, 1, *other.Spec.Replicas, "invalid untracked disk should not block the pods-only queue")
}

func TestUnobservedTemplateReservation(t *testing.T) {
	d, waiting := quotaDeployment("first", 1), quotaDeployment("waiting", 0)
	waiting.Annotations[desiredReplicasAnnotation] = "1"
	g, c, run := quotaFixture(t, v1.ResourceCPU, "1", d, waiting)
	holds := templateReservations{d.UID: {Target: v1.ResourceList{"cpu": resource.MustParse("1")}, Delta: v1.ResourceList{"cpu": resource.MustParse("500m")}, Expires: time.Now().Add(time.Minute).Unix()}}
	require.NoError(t, holds.write(g))
	require.NoError(t, c.Update(t.Context(), g))
	run()
	require.Zero(t, *waiting.Spec.Replicas)
	change := holds[d.UID]
	change.Expires = time.Now().Add(-time.Second).Unix()
	holds[d.UID] = change
	require.NoError(t, holds.write(g))
	require.NoError(t, c.Update(t.Context(), g))
	run()
	require.EqualValues(t, 1, *waiting.Spec.Replicas)
	require.Empty(t, g.Annotations[templateReservationsKey])
}

func TestPendingSharedVolumeAndNewReplica(t *testing.T) {
	a, b, c := quotaDeployment("a", 1), quotaDeployment("b", 0), quotaDeployment("c", 0)
	setSystemDisk(a, "2Gi")
	setSystemDisk(b, "4Gi")
	setSystemDisk(c, "1Gi")
	a.Spec.Template.Annotations[rootfsVolumeAnnotation] = "data"
	b.Spec.Template.Annotations[rootfsVolumeAnnotation] = "data"
	b.Annotations[desiredReplicasAnnotation] = "1"
	c.Annotations[desiredReplicasAnnotation] = "1"
	g, store, run := quotaFixture(t, ResourceRootfsDiskSize, "4Gi", a, b, c)
	next := a.Spec.Template.DeepCopy()
	next.Annotations[rootfsSizeAnnotation] = "4Gi"
	require.NoError(t, ReserveTemplateChange(t.Context(), store, store, g.LogicalCopy(), a.UID, a.Spec.Template, *next, 1, false))
	// A 的模板尚未写入，B 可复用同卷的预留，C 的独立盘不能使用这笔额度。
	run()
	require.EqualValues(t, 1, *b.Spec.Replicas)
	require.Zero(t, *c.Spec.Replicas)
	require.Zero(t, g.Status.Scheduling.Resources.Remaining.Name(ResourceRootfsDiskSize, resource.BinarySI).Sign())
}

func TestInvalidCoveredDiskBlocksNewGrantsButNotScaleDown(t *testing.T) {
	d, waiting := quotaDeployment("invalid", 2), quotaDeployment("waiting", 0)
	setSystemDisk(d, "bad-size")
	d.Annotations[desiredReplicasAnnotation] = "1"
	waiting.Annotations[desiredReplicasAnnotation] = "1"
	setSystemDisk(waiting, "1Gi")
	g, c, run := quotaFixture(t, ResourceRootfsDiskSize, "3Gi", d, waiting)
	run()
	require.EqualValues(t, 1, *d.Spec.Replicas)
	require.Zero(t, *waiting.Spec.Replicas)
	require.Equal(t, "InvalidResources", g.Status.Scheduling.Phase)
	require.Equal(t, "bad-size", d.Spec.Template.Annotations[rootfsSizeAnnotation])
	setSystemDisk(d, "1Gi")
	require.NoError(t, c.Update(t.Context(), d))
	run()
	require.EqualValues(t, 1, *waiting.Spec.Replicas)
}

func TestTemplateReservationDryRunAndConflict(t *testing.T) {
	a, b := quotaDeployment("a", 1), quotaDeployment("b", 1)
	g, c, run := quotaFixture(t, v1.ResourceCPU, "1500m", a, b)
	run()
	snapshot := g.LogicalCopy()
	reserve := func(d *apps.Deployment, dry bool) error {
		next := d.Spec.Template.DeepCopy()
		next.Spec.Containers[0].Resources.Limits["cpu"] = resource.MustParse("1")
		return ReserveTemplateChange(t.Context(), c, c, snapshot, d.UID, d.Spec.Template, *next, 1, dry)
	}
	require.NoError(t, reserve(a, true))
	require.NoError(t, c.Get(t.Context(), client.ObjectKeyFromObject(g), g))
	require.Empty(t, g.Annotations[templateReservationsKey])
	require.NoError(t, reserve(a, false))
	// 两个不同对象都读取了相同的组版本，第二个对象不能覆盖第一笔预留。
	require.True(t, apierrors.IsConflict(reserve(b, false)))
	require.NoError(t, c.Get(t.Context(), client.ObjectKeyFromObject(g), g))
	holds, err := readReservations(g)
	require.NoError(t, err)
	require.Len(t, holds, 1)
	require.Contains(t, holds, a.UID)
}

func TestDaemonWaitingForFirstSlot(t *testing.T) {
	for _, action := range []string{"increase", "disable", "delete"} {
		t.Run(action, func(t *testing.T) {
			ds := &apps.DaemonSet{ObjectMeta: quotaObjectMeta("agent")}
			ds.Annotations = map[string]string{"meta.helm.sh/release-name": "q"}
			ds.Spec.Template = quotaDeployment("agent", 1).Spec.Template
			ds.Spec.Template.Spec.NodeSelector = map[string]string{"pool": "worker"}
			require.NoError(t, SetDaemonAdmission(ds, nil))
			node := &v1.Node{ObjectMeta: meta.ObjectMeta{Name: "a", Labels: map[string]string{"pool": "worker"}},
				Status: v1.NodeStatus{Conditions: []v1.NodeCondition{{Type: v1.NodeReady, Status: v1.ConditionTrue}}}}
			g, c, run := quotaFixture(t, "cpu", "250m", ds, node)
			run()
			require.True(t, DaemonWaiting(ds))
			item := g.Status.Scheduling.Items[0]
			require.Equal(t, "Queued", item.Phase)
			require.EqualValues(t, 1, item.DesiredReplicas)
			require.Empty(t, item.AdmittedNodes)
			require.EqualValues(t, 500, g.Status.Scheduling.Resources.Pending.Cpu().MilliValue())
			switch action {
			case "increase":
				g.Spec.Scheduling.ResourceLimits.Resources["cpu"] = resource.MustParse("500m")
				require.NoError(t, c.Update(t.Context(), g))
				run()
				require.Equal(t, []string{"a"}, g.Status.Scheduling.Items[0].AdmittedNodes)
				base, _, err := DaemonPlacement(ds)
				require.NoError(t, err)
				require.Nil(t, base.Spec.Affinity)
				require.NotContains(t, base.Annotations, DaemonAdmissionKey)
				require.EqualValues(t, 500, g.Status.Scheduling.Resources.Allocated.Cpu().MilliValue())
			case "disable":
				g.Spec.Scheduling = nil
				require.NoError(t, c.Update(t.Context(), g))
				run()
			case "delete":
				cleanupStandalone(t, c, g)
				require.NoError(t, c.Get(t.Context(), client.ObjectKeyFromObject(ds), ds))
			}
			require.False(t, DaemonWaiting(ds))
			if action != "increase" {
				require.Nil(t, ds.Spec.Template.Spec.Affinity)
				require.NotContains(t, ds.Annotations, DaemonAdmissionKey)
			}
			require.Equal(t, map[string]string{"pool": "worker"}, ds.Spec.Template.Spec.NodeSelector)
		})
	}
}

func TestComputeQuotaRechecksRequestsOnly(t *testing.T) {
	d := quotaDeployment("web", 0)
	d.Annotations[desiredReplicasAnnotation] = "1"
	d.Spec.Template.Spec.Containers[0].Resources = v1.ResourceRequirements{Requests: v1.ResourceList{"cpu": resource.MustParse("50m")}}
	j := &batch.Job{ObjectMeta: quotaObjectMeta("job"), Spec: batch.JobSpec{Suspend: ptr.To(true), Template: *d.Spec.Template.DeepCopy()}}
	j.Annotations[desiredSuspendAnnotation] = "false"
	g, c, run := quotaFixture(t, "cpu", "2", d, j)
	run()
	require.Zero(t, *d.Spec.Replicas)
	require.True(t, *j.Spec.Suspend)
	require.Zero(t, g.Status.Scheduling.Resources.Allocated.Cpu().Sign())
	d.Spec.Template.Spec.Resources = &v1.ResourceRequirements{Limits: v1.ResourceList{"cpu": resource.MustParse("1")}}
	require.NoError(t, c.Update(t.Context(), d))
	run()
	require.EqualValues(t, 1, *d.Spec.Replicas)
	require.True(t, *j.Spec.Suspend)
	g.Spec.Scheduling = nil
	require.NoError(t, c.Update(t.Context(), g))
	run()
	require.False(t, *j.Spec.Suspend)
}

func TestDaemonPartialAdmissionConverges(t *testing.T) {
	node := func(name, zone string) *v1.Node {
		return &v1.Node{ObjectMeta: meta.ObjectMeta{Name: name, Labels: map[string]string{"zone": zone}},
			Status: v1.NodeStatus{Conditions: []v1.NodeCondition{{Type: v1.NodeReady, Status: v1.ConditionTrue}}}}
	}
	a, b, d := node("a", "east"), node("b", "west"), node("d", "unused")
	ds := &apps.DaemonSet{ObjectMeta: quotaObjectMeta("agent")}
	ds.Spec.Template = quotaDeployment("agent", 1).Spec.Template
	ds.Spec.UpdateStrategy.Type = apps.RollingUpdateDaemonSetStrategyType
	zone := func(value string) v1.NodeSelectorTerm {
		return v1.NodeSelectorTerm{MatchExpressions: []v1.NodeSelectorRequirement{{Key: "zone", Operator: v1.NodeSelectorOpIn, Values: []string{value}}}}
	}
	ds.Spec.Template.Spec.Affinity = &v1.Affinity{NodeAffinity: &v1.NodeAffinity{
		RequiredDuringSchedulingIgnoredDuringExecution: &v1.NodeSelector{NodeSelectorTerms: []v1.NodeSelectorTerm{zone("west"), zone("east")}},
	}, PodAntiAffinity: &v1.PodAntiAffinity{}}
	original := *ds.Spec.Template.DeepCopy()
	require.NoError(t, SetDaemonAdmission(ds, nil))
	g, c, run := quotaFixture(t, "cpu", "250m", ds, a, b, d)
	nodes := []v1.Node{*a, *b, *d}
	checkStable := func(want ...string) {
		t.Helper()
		run()
		require.ElementsMatch(t, want, eligibleNodes(nodes, ds.Spec.Template.Spec))
		base, _, err := DaemonPlacement(ds)
		require.NoError(t, err)
		require.Equal(t, []string{"a", "b"}, eligibleNodes(nodes, base.Spec))
		groupVersion, daemonVersion := g.ResourceVersion, ds.ResourceVersion
		run()
		require.Equal(t, groupVersion, g.ResourceVersion)
		require.Equal(t, daemonVersion, ds.ResourceVersion)
	}
	checkStable()
	limit := func(value string) {
		g.Spec.Scheduling.ResourceLimits.Resources["cpu"] = resource.MustParse(value)
		require.NoError(t, c.Update(t.Context(), g))
	}
	limit("500m")
	checkStable("a")
	require.Equal(t, "Queued", g.Status.Scheduling.Items[0].Phase)
	require.EqualValues(t, 2, g.Status.Scheduling.Items[0].DesiredReplicas)
	p := &v1.Pod{ObjectMeta: quotaObjectMeta("agent-a"), Spec: *ds.Spec.Template.Spec.DeepCopy()}
	p.Spec.NodeName = "a"
	p.OwnerReferences = []meta.OwnerReference{{Kind: "DaemonSet", UID: ds.UID, Name: ds.Name, Controller: ptr.To(true)}}
	require.NoError(t, c.Create(t.Context(), p))
	ds.Status.CurrentNumberScheduled, ds.Status.UpdatedNumberScheduled = 1, 1
	require.NoError(t, c.Status().Update(t.Context(), ds))
	limit("1")
	checkStable("a", "b")
	require.Equal(t, apps.OnDeleteDaemonSetStrategyType, ds.Spec.UpdateStrategy.Type)
	require.NotEmpty(t, ds.Annotations[daemonRolloutKey])
	limit("250m")
	checkStable("a")
	require.False(t, DaemonWaiting(ds))
	g.Spec.Scheduling = nil
	require.NoError(t, c.Update(t.Context(), g))
	run()
	require.Equal(t, apps.RollingUpdateDaemonSetStrategyType, ds.Spec.UpdateStrategy.Type)
	require.Empty(t, ds.Annotations[daemonRolloutKey])
	require.Equal(t, original, ds.Spec.Template)
}

func TestDaemonNodeUpdateFilter(t *testing.T) {
	node := &v1.Node{Status: v1.NodeStatus{Conditions: []v1.NodeCondition{{Type: v1.NodeReady, Status: v1.ConditionTrue}}}}
	check := func(want bool, change func(*v1.Node)) {
		updated := node.DeepCopy()
		change(updated)
		require.Equal(t, want, daemonNodeChanged(event.UpdateEvent{ObjectOld: node, ObjectNew: updated}))
	}
	check(false, func(n *v1.Node) { n.Status.Conditions[0].LastHeartbeatTime = meta.Now() })
	check(false, func(n *v1.Node) { n.ResourceVersion = "2"; n.Annotations = map[string]string{"stamp": "2"} })
	check(true, func(n *v1.Node) { n.Status.Conditions[0].Status = v1.ConditionUnknown })
	check(true, func(n *v1.Node) { n.Labels = map[string]string{"pool": "new"} })
	check(true, func(n *v1.Node) { n.Spec.Unschedulable = true })
	check(true, func(n *v1.Node) { n.Spec.Taints = []v1.Taint{{Key: "control", Effect: v1.TaintEffectNoSchedule}} })
}

func TestDaemonLivePodPreventsStaleGate(t *testing.T) {
	ds := &apps.DaemonSet{ObjectMeta: quotaObjectMeta("agent")}
	ds.Spec.Template = quotaDeployment("agent", 1).Spec.Template
	p := &v1.Pod{ObjectMeta: quotaObjectMeta("agent-a"), Spec: v1.PodSpec{NodeName: "a"}}
	p.OwnerReferences = []meta.OwnerReference{{Kind: "DaemonSet", Name: ds.Name, UID: ds.UID, Controller: ptr.To(true)}}
	_, c, _ := quotaFixture(t, "cpu", "500m", ds, p)
	key := client.ObjectKeyFromObject(ds)
	require.NoError(t, c.Get(t.Context(), key, ds))
	for _, nodes := range [][]string{nil, {"b"}} {
		before := ds.ResourceVersion
		require.NoError(t, syncDaemon(t.Context(), c, c, ds, true, nodes))
		require.NoError(t, c.Get(t.Context(), key, ds))
		require.Equal(t, before, ds.ResourceVersion)
	}
}

func TestDaemonAdmissionSelectorTransitions(t *testing.T) {
	ds := &apps.DaemonSet{ObjectMeta: quotaObjectMeta("agent")}
	ds.Spec.Template = quotaDeployment("agent", 1).Spec.Template
	ds.Spec.Template.Spec.NodeSelector = map[string]string{"pool": "worker"}
	original := ds.Spec.Template.DeepCopy()
	for _, nodes := range [][]string{nil, nil, {"a"}, {"a"}, {"a", "b"}, nil, {"b"}} {
		require.NoError(t, SetDaemonAdmission(ds, nodes))
		require.Equal(t, len(nodes) == 0, DaemonWaiting(ds))
		require.Equal(t, original.Spec.NodeSelector, ds.Spec.Template.Spec.NodeSelector)
		base, active, err := DaemonPlacement(ds)
		require.NoError(t, err)
		require.Equal(t, nodes, active)
		require.Equal(t, *original, base)
		terms := daemonRequired(&ds.Spec.Template.Spec).NodeSelectorTerms
		if len(nodes) == 0 {
			require.Equal(t, []v1.NodeSelectorTerm{{}}, terms)
		} else {
			require.Len(t, terms, len(nodes))
			for _, term := range terms {
				require.Empty(t, term.MatchExpressions)
				require.Len(t, term.MatchFields, 1)
			}
		}
	}
}

func TestDaemonWaitingIsNotStopped(t *testing.T) {
	ds := &apps.DaemonSet{ObjectMeta: quotaObjectMeta("agent")}
	workload := NewWorkloadWrapper(ds)
	require.True(t, workload.IsZeroReplicas())
	require.NoError(t, SetDaemonAdmission(ds, nil))
	item := workload.ToItemStatus()
	require.False(t, item.IsZeroReplicas)
	require.False(t, item.Ready)
	g := &api.AppGroup{}
	g.Status.Runtime.Items = []api.AppGroupItemStatus{item}
	g.ComputeStatus()
	require.False(t, g.Status.Runtime.Ready)
	ds.Annotations[addon.ResumeAnnotation] = "saved"
	require.True(t, workload.IsZeroReplicas())
	delete(ds.Annotations, addon.ResumeAnnotation)
	ds.Status.NumberReady, ds.Status.NumberAvailable = 1, 1
	require.False(t, workload.Ready(), "old status cannot override a pending selector")
	require.NoError(t, SetDaemonAdmission(ds, []string{"a"}))
	ds.Status.DesiredNumberScheduled = 1
	require.True(t, workload.Ready())
	require.False(t, workload.IsZeroReplicas())
}

func TestDaemonAdmissionRestoresRequiredAffinity(t *testing.T) {
	ds := &apps.DaemonSet{ObjectMeta: quotaObjectMeta("agent")}
	ds.Spec.Template = quotaDeployment("agent", 1).Spec.Template
	spec := &ds.Spec.Template.Spec
	spec.NodeSelector = map[string]string{"pool": "worker"}
	spec.Affinity = &v1.Affinity{PodAntiAffinity: &v1.PodAntiAffinity{}, NodeAffinity: &v1.NodeAffinity{
		RequiredDuringSchedulingIgnoredDuringExecution: &v1.NodeSelector{NodeSelectorTerms: []v1.NodeSelectorTerm{
			{}, {MatchExpressions: []v1.NodeSelectorRequirement{{Key: "region", Operator: v1.NodeSelectorOpIn, Values: []string{"east"}}}},
		}},
		PreferredDuringSchedulingIgnoredDuringExecution: []v1.PreferredSchedulingTerm{{Weight: 1, Preference: v1.NodeSelectorTerm{MatchExpressions: []v1.NodeSelectorRequirement{{Key: "fast", Operator: v1.NodeSelectorOpExists}}}}},
	}}
	original := ds.Spec.Template.DeepCopy()
	require.NoError(t, SetDaemonAdmission(ds, nil))
	require.Equal(t, []v1.NodeSelectorTerm{{}}, daemonRequired(spec).NodeSelectorTerms)
	require.Equal(t, original.Spec.Affinity.NodeAffinity.PreferredDuringSchedulingIgnoredDuringExecution, spec.Affinity.NodeAffinity.PreferredDuringSchedulingIgnoredDuringExecution)
	require.Equal(t, original.Spec.Affinity.PodAntiAffinity, spec.Affinity.PodAntiAffinity)
	require.NoError(t, SetDaemonAdmission(ds, []string{"a"}))
	terms := daemonRequired(spec).NodeSelectorTerms
	require.Len(t, terms, 1)
	require.Equal(t, "region", terms[0].MatchExpressions[0].Key)
	require.Equal(t, []string{"a"}, terms[0].MatchFields[0].Values)
	require.NoError(t, SetDaemonAdmission(ds, nil))
	_, c, _ := quotaFixture(t, "cpu", "1", ds)
	key := client.ObjectKeyFromObject(ds)
	require.NoError(t, c.Get(t.Context(), key, ds))
	require.NoError(t, syncDaemon(t.Context(), c, c, ds, false, nil))
	require.NoError(t, c.Get(t.Context(), key, ds))
	require.NotContains(t, ds.Annotations, DaemonAdmissionKey)
	require.Equal(t, *original, ds.Spec.Template)
	// 没有内部快照的用户空分支不可作为面板条件清除。
	setDaemonRequired(spec, &v1.NodeSelector{NodeSelectorTerms: []v1.NodeSelectorTerm{{}}})
	require.False(t, DaemonWaiting(ds))
	base, _, err := DaemonPlacement(ds)
	require.NoError(t, err)
	require.Equal(t, ds.Spec.Template, base)
}

func TestApplicationLabelQuotaAndCleanup(t *testing.T) {
	d := quotaDeployment("web", 2)
	d.Labels = map[string]string{api.GroupNameKey: "team.q"}
	d.Annotations = map[string]string{desiredReplicasAnnotation: "3"}
	// 只有顶层标签。已有两个副本超过新配额时，不驱逐，新副本等待。
	d.Spec.Template.Annotations = nil
	g, store, run := quotaFixture(t, v1.ResourceCPU, "500m", d)
	run()
	require.EqualValues(t, 2, *d.Spec.Replicas)
	require.EqualValues(t, 1000, g.Status.Scheduling.Resources.Allocated.Cpu().MilliValue())
	require.EqualValues(t, 500, g.Status.Scheduling.Resources.Pending.Cpu().MilliValue())
	g.Spec.Scheduling.ResourceLimits.Resources[v1.ResourceCPU] = resource.MustParse("1500m")
	require.NoError(t, store.Update(t.Context(), g))
	run()
	require.EqualValues(t, 3, *d.Spec.Replicas)
	// 准入写进模板的注解不能成为级联删除的依据。
	d.Spec.Template.Annotations = map[string]string{api.GroupNameKey: g.Name}
	require.NoError(t, store.Update(t.Context(), d))
	cleanupStandalone(t, store, g)
	require.NoError(t, store.Get(t.Context(), client.ObjectKeyFromObject(d), d))
	require.EqualValues(t, 3, *d.Spec.Replicas)
}

func TestApplicationLabelPrecedence(t *testing.T) {
	d := quotaDeployment("worker", 1)
	d.Labels = map[string]string{api.GroupNameKey: "team.label"}
	d.Spec.Template.Annotations[api.GroupNameKey] = "team.template"
	require.Equal(t, "team.q", SchedulingGroupName("team", d))
	require.Equal(t, []string{"team/team.q"}, resourceGroupKeys(d))
	require.Equal(t, "team.q", (&WorkloadManager{}).GetGroupName(NewWorkloadWrapper(d)))
	d.Annotations = nil
	require.Equal(t, "team.label", SchedulingGroupName("team", d))
	require.Equal(t, "team.label", SchedulingGroupName("team", &apps.DaemonSet{ObjectMeta: d.ObjectMeta}))
	d.Annotations = map[string]string{api.SkipAppGroupScheduling: "true"}
	require.Empty(t, SchedulingGroupName("team", d))
	d.Annotations = map[string]string{"meta.helm.sh/release-name": "release", "meta.helm.sh/release-namespace": "other"}
	require.Empty(t, SchedulingGroupName("team", d))
	d.Annotations["meta.helm.sh/release-namespace"] = "team"
	require.Equal(t, "team.label", SchedulingGroupName("team", d))
	d.Annotations = nil
	require.Empty(t, SchedulingGroupName("team", &v1.Pod{ObjectMeta: d.ObjectMeta}))
	require.Empty(t, schedulingObjectGroup(&v1.Service{ObjectMeta: d.ObjectMeta}))
	d.Labels = nil
	require.Equal(t, "team.template", SchedulingGroupName("team", d))
}
