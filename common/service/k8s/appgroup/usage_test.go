package appgroup

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	api "github.com/w7panel/w7panel/k8s/pkg/apis/appgroup/v1alpha1"
	apps "k8s.io/api/apps/v1"
	v1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	metrics "k8s.io/metrics/pkg/apis/metrics/v1beta1"
	metricsfake "k8s.io/metrics/pkg/client/clientset/versioned/fake"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func TestReadUsageWithoutWrites(t *testing.T) {
	pod := &v1.Pod{ObjectMeta: quotaObjectMeta("worker"), Status: v1.PodStatus{Phase: v1.PodRunning}}
	foreign, done := pod.DeepCopy(), pod.DeepCopy()
	foreign.Name, foreign.UID, foreign.Annotations[api.GroupNameKey] = "foreign", "f", "team.other"
	done.Name, done.UID, done.Status.Phase = "done", "d", v1.PodSucceeded
	group, c, _ := quotaFixture(t, "cpu", "1", pod, foreign, done)
	var calls int
	read := func(ctx context.Context, ns string) (map[string]v1.ResourceList, error) {
		calls++
		require.Equal(t, "team", ns)
		values := v1.ResourceList{"cpu": resource.MustParse("120m"), "memory": resource.MustParse("32Mi")}
		return map[string]v1.ResourceList{"worker": values, "foreign": values, "done": values}, nil
	}
	_, err := ReadUsage(t.Context(), c, "other", group.Name, read, nil)
	require.True(t, apierrors.IsNotFound(err))
	require.Zero(t, calls)
	before := group.ResourceVersion
	values, err := ReadUsage(t.Context(), c, "team", group.Name, read, nil)
	require.NoError(t, err)
	require.EqualValues(t, 120, values.Cpu().MilliValue())
	require.EqualValues(t, 32<<20, values.Memory().Value())
	_, err = ReadUsage(t.Context(), c, "team", group.Name, func(context.Context, string) (map[string]v1.ResourceList, error) { return nil, nil }, nil)
	require.Error(t, err)
	require.NoError(t, c.Get(t.Context(), client.ObjectKeyFromObject(group), group))
	require.Equal(t, before, group.ResourceVersion)
	require.Nil(t, group.Status.Scheduling)
}

func TestPodMetricsRefreshWithoutCache(t *testing.T) {
	m := &metrics.PodMetrics{ObjectMeta: meta.ObjectMeta{Name: "a", Namespace: "team"}, Containers: []metrics.ContainerMetrics{
		{Name: "one", Usage: v1.ResourceList{"cpu": resource.MustParse("10m")}},
		{Name: "two", Usage: v1.ResourceList{"cpu": resource.MustParse("20m")}},
	}}
	fake := metricsfake.NewSimpleClientset()
	pods := metrics.SchemeGroupVersion.WithResource("pods")
	require.NoError(t, fake.Tracker().Create(pods, m, "team"))
	read := NewPodUsageReader(fake, "user")
	values, err := read(t.Context(), "team")
	require.NoError(t, err)
	first := values["a"]
	require.EqualValues(t, 30, first.Cpu().MilliValue())

	m.Containers[0].Usage["cpu"] = resource.MustParse("50m")
	require.NoError(t, fake.Tracker().Update(pods, m, "team"))
	values, err = read(t.Context(), "team")
	require.NoError(t, err)
	second := values["a"]
	require.EqualValues(t, 70, second.Cpu().MilliValue())
	require.Len(t, fake.Actions(), 2)
}

func TestAdmissionUsesAllocatedAndDoesNotPollOrWriteForMetrics(t *testing.T) {
	pod := &v1.Pod{ObjectMeta: quotaObjectMeta("worker"), Status: v1.PodStatus{Phase: v1.PodRunning}}
	d := quotaDeployment("web", 2)
	group, c, run := quotaFixture(t, "cpu", "2", pod, d)
	key := client.ObjectKeyFromObject(group)
	run()
	r := Reconciler{Client: c}
	stable := func() {
		t.Helper()
		before := group.ResourceVersion
		result, err := r.Reconcile(t.Context(), ctrl.Request{NamespacedName: key})
		require.NoError(t, err)
		require.Zero(t, result.RequeueAfter)
		require.NoError(t, c.Get(t.Context(), key, group))
		require.Equal(t, before, group.ResourceVersion)
	}
	read := func(cpu string) {
		t.Helper()
		_, err := ReadUsage(t.Context(), c, "team", group.Name, func(context.Context, string) (map[string]v1.ResourceList, error) {
			return map[string]v1.ResourceList{pod.Name: {"cpu": resource.MustParse(cpu), "memory": resource.MustParse("16Mi")}}, nil
		}, nil)
		require.NoError(t, err)
	}
	scale := func(n string) {
		t.Helper()
		d.Annotations[desiredReplicasAnnotation] = n
		require.NoError(t, c.Update(t.Context(), d))
		run()
	}
	require.EqualValues(t, 1000, group.Status.Scheduling.Resources.Allocated.Cpu().MilliValue())
	read("1600m")
	stable()
	require.Empty(t, group.Status.Scheduling.Resources.Used)

	// 升级前留下的实耗既不触发清理写入，也不影响本次扩容。
	group.Status.Scheduling.Resources.Used = v1.ResourceList{"cpu": resource.MustParse("1600m")}
	require.NoError(t, c.Update(t.Context(), group))
	stable()
	require.EqualValues(t, 1600, group.Status.Scheduling.Resources.Used.Cpu().MilliValue())
	scale("3")
	require.EqualValues(t, 3, *d.Spec.Replicas)
	require.Equal(t, "Ready", group.Status.Scheduling.Phase)
	require.Empty(t, group.Status.Scheduling.Resources.Used)
	require.EqualValues(t, 1500, group.Status.Scheduling.Resources.Allocated.Cpu().MilliValue())
	require.EqualValues(t, 500, group.Status.Scheduling.Resources.Remaining.Cpu().MilliValue())
	read("2400m")
	stable()
	require.Empty(t, group.Status.Scheduling.Resources.Used)
	scale("4")
	require.EqualValues(t, 4, *d.Spec.Replicas)
	require.Equal(t, "Ready", group.Status.Scheduling.Phase)
	require.Empty(t, group.Status.Scheduling.Resources.Used)
	read("10m")
	scale("5")
	require.EqualValues(t, 4, *d.Spec.Replicas)
	require.Equal(t, "Pending", group.Status.Scheduling.Phase)
	require.Empty(t, group.Status.Scheduling.Resources.Used)
	require.EqualValues(t, 500, group.Status.Scheduling.Resources.Pending.Cpu().MilliValue())
	stable()
}

func TestUsageAndEventsForLegacyPods(t *testing.T) {
	d := quotaDeployment("web", 1)
	d.Spec.Template.Annotations = nil
	rs := &apps.ReplicaSet{ObjectMeta: quotaObjectMeta("rs")}
	rs.OwnerReferences = []meta.OwnerReference{{Kind: "Deployment", Name: d.Name, UID: d.UID, Controller: ptr.To(true)}}
	pod := &v1.Pod{ObjectMeta: quotaObjectMeta("worker"), Status: v1.PodStatus{Phase: v1.PodRunning}}
	pod.Annotations = nil
	pod.OwnerReferences = []meta.OwnerReference{{Kind: "ReplicaSet", Name: rs.Name, UID: rs.UID, Controller: ptr.To(true)}}
	group, c, run := quotaFixture(t, "cpu", "2", pod, d, rs)
	run()
	cache := fake.NewClientBuilder().WithScheme(c.Scheme()).WithObjects(group).WithIndex(&api.AppGroup{}, schedulingPodUIDIndex, schedulingPodUIDs).Build()
	requests := groupsForLegacyPod(t.Context(), cache, pod)
	require.Len(t, requests, 1)
	require.Equal(t, group.Name, requests[0].Name)
	replacement := pod.DeepCopy()
	replacement.UID = "new"
	require.Empty(t, groupsForLegacyPod(t.Context(), cache, replacement))

	// 无配额时调度器不维护 Pod 条目，读取用量仍能通过 ReplicaSet 关联。
	group.Spec.Scheduling = nil
	require.NoError(t, c.Update(t.Context(), group))
	run()
	require.Len(t, group.Status.Scheduling.Items, 1)
	read := func(context.Context, string) (map[string]v1.ResourceList, error) {
		return map[string]v1.ResourceList{pod.Name: {"cpu": resource.MustParse("100m"), "memory": resource.MustParse("8Mi")}}, nil
	}
	values, err := ReadUsage(t.Context(), c, "team", group.Name, read, nil)
	require.NoError(t, err)
	require.EqualValues(t, 100, values.Cpu().MilliValue())
	pod.OwnerReferences[0].UID = "wrong-rs"
	require.NoError(t, c.Update(t.Context(), pod))
	values, err = ReadUsage(t.Context(), c, "team", group.Name, nil, nil)
	require.NoError(t, err)
	require.Empty(t, values)
}

func TestUsageFollowsApplicationControllers(t *testing.T) {
	d := quotaDeployment("web", 2)
	d.Annotations, d.Spec.Template.Annotations = nil, nil
	d.Labels = map[string]string{api.GroupNameKey: "team.q"}
	db := &apps.StatefulSet{ObjectMeta: quotaObjectMeta("db"), Spec: apps.StatefulSetSpec{Template: d.Spec.Template, Replicas: ptr.To[int32](1)}}
	db.Labels, db.Annotations = d.Labels, nil
	controlled := func(name, kind string, parent meta.Object) meta.ObjectMeta {
		m := quotaObjectMeta(name)
		m.Annotations = nil
		m.OwnerReferences = []meta.OwnerReference{*meta.NewControllerRef(parent, apps.SchemeGroupVersion.WithKind(kind))}
		return m
	}
	replica := func(name string) *apps.ReplicaSet {
		return &apps.ReplicaSet{ObjectMeta: controlled(name, "Deployment", d)}
	}
	old, current, replaced := replica("web-old"), replica("web-current"), replica("replaced")
	replaced.OwnerReferences[0].UID = "previous-deployment"
	running := func(name, kind string, parent meta.Object) *v1.Pod {
		return &v1.Pod{ObjectMeta: controlled(name, kind, parent), Status: v1.PodStatus{Phase: v1.PodRunning}}
	}
	a, b := running("web-1", "ReplicaSet", old), running("web-2", "ReplicaSet", current)
	b.Annotations = map[string]string{api.GroupNameKey: "team.old"}
	c := running("db-1", "StatefulSet", db)
	foreign := running("unrelated", "ReplicaSet", replaced)
	foreign.Annotations = d.Labels
	stale := running("stale", "StatefulSet", db)
	stale.OwnerReferences[0].UID = "previous-db"
	stale.Annotations = d.Labels
	g, store, run := quotaFixture(t, v1.ResourceCPU, "2", d, db, old, current, replaced, a, b, c, foreign, stale)
	// 分组刚创建，仅有运行条目。附属资源和其他空间的同名条目不参与。
	g.Status.Runtime.Items = []api.AppGroupItemStatus{
		{Kind: "Deployment", Namespace: "team", Name: d.Name},
		{Kind: "StatefulSet", Name: db.Name},
		{Kind: "Deployment", Namespace: "different", Name: "other"},
		{Kind: "Ingress", Name: "www"},
	}
	require.NoError(t, store.Update(t.Context(), g))
	read := func(context.Context, string) (map[string]v1.ResourceList, error) {
		sample := v1.ResourceList{"cpu": resource.MustParse("100m"), "memory": resource.MustParse("8Mi")}
		return map[string]v1.ResourceList{a.Name: sample, b.Name: sample, c.Name: sample}, nil
	}
	check := func() {
		t.Helper()
		usage, err := ReadUsage(t.Context(), store, "team", g.Name, read, nil)
		require.NoError(t, err)
		require.EqualValues(t, 300, usage.Cpu().MilliValue())
		require.EqualValues(t, 24<<20, usage.Memory().Value())
	}
	check()
	run()
	check()
	require.EqualValues(t, 1500, g.Status.Scheduling.Resources.Allocated.Cpu().MilliValue())
	require.ElementsMatch(t, []string{"web-1", "web-2", "db-1"}, schedulingPodUIDs(g))
	cache := fake.NewClientBuilder().WithScheme(store.Scheme()).WithObjects(g).WithIndex(&api.AppGroup{}, schedulingPodUIDIndex, schedulingPodUIDs).Build()
	requests := groupsForLegacyPod(t.Context(), cache, b)
	require.Len(t, requests, 1)
	require.Equal(t, g.Name, requests[0].Name)
	// 即使调度状态记录过这个 Pod，换了实际控制器后也不再属于本组。
	b.OwnerReferences[0].UID = "different-rs"
	require.NoError(t, store.Update(t.Context(), b))
	usage, err := ReadUsage(t.Context(), store, "team", g.Name, read, nil)
	require.NoError(t, err)
	require.EqualValues(t, 200, usage.Cpu().MilliValue())
}
