package appgroup

import (
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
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
	w := &api.Workload{}
	require.NoError(t, store.Get(t.Context(), client.ObjectKeyFromObject(g), w))
	require.Len(t, w.Spec.PodSets, 1)
	require.Equal(t, "Deployment/web", w.Spec.PodSets[0].Name)
	g.Spec.Scheduling.ResourceLimits.Resources[pods] = resource.MustParse("2")
	require.NoError(t, store.Update(t.Context(), g))
	run()
	require.False(t, *waiting.Spec.Suspend)
	require.True(t, *paused.Spec.Suspend)
	require.EqualValues(t, 2, g.Status.Scheduling.Resources.Allocated.Pods().Value())
	g.Spec.Scheduling.ResourceLimits.CoveredResources = nil
	require.NoError(t, store.Update(t.Context(), g))
	run()
	require.True(t, apierrors.IsNotFound(store.Get(t.Context(), client.ObjectKeyFromObject(g), w)))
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
	g, store, run := quotaFixture(t, v1.ResourceEphemeralStorage, "6Gi", a, b, c, p, rs)
	run()
	r := g.Status.Scheduling.Resources
	require.Zero(t, *c.Spec.Replicas)
	require.Zero(t, r.Allocated.StorageEphemeral().Cmp(resource.MustParse("6Gi")))
	require.Zero(t, r.Pending.StorageEphemeral().Cmp(resource.MustParse("2Gi")))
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
	stale := j.DeepCopy()
	stale.Name, stale.UID = "old", "old"
	stale.OwnerReferences[0].UID = "previous"
	g, c, run := quotaFixture(t, "pods", "2", cron, j, stale)
	run()
	cleanupStandalone(t, c, g)
	require.NoError(t, c.Get(t.Context(), client.ObjectKeyFromObject(cron), cron))
	err := c.Get(t.Context(), client.ObjectKeyFromObject(j), j)
	require.NoError(t, err)
	require.True(t, apierrors.IsNotFound(c.Get(t.Context(), client.ObjectKeyFromObject(stale), stale)))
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
	g, store, run := quotaFixture(t, v1.ResourceEphemeralStorage, "4Gi", a, b, c)
	next := a.Spec.Template.DeepCopy()
	next.Annotations[rootfsSizeAnnotation] = "4Gi"
	require.NoError(t, ReserveTemplateChange(t.Context(), store, store, g.LogicalCopy(), a.UID, a.Spec.Template, *next, 1, false))
	// A 的模板尚未写入，B 可复用同卷的预留，C 的独立盘不能使用这笔额度。
	run()
	require.EqualValues(t, 1, *b.Spec.Replicas)
	require.Zero(t, *c.Spec.Replicas)
	require.Zero(t, g.Status.Scheduling.Resources.Remaining.StorageEphemeral().Sign())
}

func TestInvalidCoveredDiskBlocksNewGrantsButNotScaleDown(t *testing.T) {
	d, waiting := quotaDeployment("invalid", 2), quotaDeployment("waiting", 0)
	setSystemDisk(d, "bad-size")
	d.Annotations[desiredReplicasAnnotation] = "1"
	waiting.Annotations[desiredReplicasAnnotation] = "1"
	setSystemDisk(waiting, "1Gi")
	g, c, run := quotaFixture(t, v1.ResourceEphemeralStorage, "3Gi", d, waiting)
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
