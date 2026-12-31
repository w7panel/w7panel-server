package appgroup

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/w7panel/w7panel/common/service/k8s/metrics/collector"
	api "github.com/w7panel/w7panel/k8s/pkg/apis/appgroup/v1alpha1"
	v1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/apimachinery/pkg/types"
	coreclient "k8s.io/client-go/kubernetes/typed/core/v1"
	"k8s.io/client-go/rest"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

func summaryPod(name, node string) *v1.Pod {
	return &v1.Pod{ObjectMeta: quotaObjectMeta(name), Spec: v1.PodSpec{NodeName: node},
		Status: v1.PodStatus{Phase: v1.PodRunning}}
}

func attachClaim(pod *v1.Pod, volume, claim string) {
	pod.Spec.Volumes = append(pod.Spec.Volumes, v1.Volume{
		Name: volume, VolumeSource: v1.VolumeSource{PersistentVolumeClaim: &v1.PersistentVolumeClaimVolumeSource{ClaimName: claim}},
	})
}

func newTestUsageReader(client rest.Interface, scope string) *UsageReader {
	return &UsageReader{SummaryReader: collector.NewSummaryReader(client, scope, "panel", nil)}
}

func mockSummary(t *testing.T, handler http.HandlerFunc) *UsageReader {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	kube, err := coreclient.NewForConfig(&rest.Config{Host: server.URL, QPS: -1})
	require.NoError(t, err)
	return newTestUsageReader(kube.RESTClient(), t.Name()+server.URL)
}

func TestReadUsageSummary(t *testing.T) {
	a, b, c := summaryPod("a", "n1"), summaryPod("b", "n1"), summaryPod("c", "n2")
	other := summaryPod("other", "n3")
	other.Annotations[api.GroupNameKey] = "team.other"
	attachClaim(other, "site", "shared")
	attachClaim(a, "system", "shared")
	attachClaim(a, "data", "data-only")
	a.Annotations[rootfsLayerAnnotation] = `[{"name":"ubuntu","volumeName":"system","persistentSpecialMounts":true},{"name":"tool","volumeName":"system"}]`
	a.Spec.Containers = []v1.Container{{Name: "ubuntu", VolumeMounts: []v1.VolumeMount{{Name: "system", MountPath: "/www", SubPath: "www/demo/wwwroot"}}}}
	attachClaim(c, "site", "shared")
	attachClaim(c, "second", "dedicated")
	c.Annotations[rootfsLayerAnnotation] = `[{"volumeName":"site"},{"volumeName":"second"}]`
	group, reader, _ := quotaFixture(t, "cpu", "1", a, b, c, other)
	before := group.ResourceVersion
	var calls, step atomic.Int32
	summary := mockSummary(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		i := step.Load()
		pod := func(name, volumes string) string {
			return fmt.Sprintf(`{"podRef":{"namespace":"team","name":%q,"uid":%q},
				"cpu":{"usageNanoCores":125000000},"memory":{"workingSetBytes":33554432,"usageBytes":999999999},
				"containers":[{"cpu":{"usageNanoCores":1000000000}}],"ephemeral-storage":{"usedBytes":999999999},
				"network":{"time":"2026-12-29T00:00:%02dZ","rxBytes":%d,"txBytes":%d},
				"volume":%s}`, name, name, i*10, i*1250000, i*625000, volumes)
		}
		switch r.URL.Path {
		case "/api/v1/nodes/n1/proxy/stats/summary":
			fmt.Fprintf(w, `{"pods":[%s,%s]}`, pod("a", `[
				{"name":"system","pvcRef":{"namespace":"team","name":"shared"},"time":"2026-12-29T00:00:01Z","usedBytes":8388608},
				{"name":"data","pvcRef":{"namespace":"team","name":"data-only"},"usedBytes":999999999}]`), pod("b", "[]"))
		case "/api/v1/nodes/n2/proxy/stats/summary":
			fmt.Fprintf(w, `{"pods":[%s]}`, pod("c", `[
				{"name":"site","pvcRef":{"namespace":"team","name":"shared"},"time":"2026-12-29T00:00:05Z","usedBytes":4194304},
				{"name":"second","pvcRef":{"namespace":"team","name":"dedicated"},"usedBytes":2097152}]`))
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
		}
	})
	query := func() v1.ResourceList {
		t.Helper()
		values, err := ReadUsage(t.Context(), reader, "team", group.Name, func(context.Context, string) (map[string]v1.ResourceList, error) {
			t.Fatal("完整的节点统计不应请求 Metrics Server")
			return nil, nil
		}, summary)
		require.NoError(t, err)
		require.EqualValues(t, 375, values.Cpu().MilliValue())
		require.EqualValues(t, 96<<20, values.Memory().Value())
		require.NotContains(t, values, v1.ResourceEphemeralStorage)
		disk := values[ResourceRootfsDiskSize]
		require.Equal(t, "6Mi", disk.String(), "同卷用较新的 4Mi，加独立卷 2Mi，不计数据卷")
		return values
	}
	require.Len(t, query(), 3, "第一次就能读取系统盘")
	require.EqualValues(t, 2, calls.Load())
	step.Store(1)
	values := query()
	require.EqualValues(t, 4, calls.Load())
	down, up := values["ingress-bandwidth"], values["egress-bandwidth"]
	require.Equal(t, "3M", down.String())
	require.Equal(t, "1500k", up.String())
	a.Spec.HostNetwork = true
	require.NoError(t, reader.Update(t.Context(), a))
	require.Len(t, query(), 3, "主机网络不影响 CPU、内存和系统盘")
	require.NoError(t, reader.Get(t.Context(), client.ObjectKeyFromObject(group), group))
	require.Equal(t, before, group.ResourceVersion)
	require.Nil(t, group.Status.Scheduling)
}

func TestReadUsageSummaryFallback(t *testing.T) {
	a, b, c := summaryPod("a", "n1"), summaryPod("b", "n1"), summaryPod("c", "n1")
	attachClaim(a, "system", "claim")
	a.Annotations[rootfsLayerAnnotation] = `[{"volumeName":"system"}]`
	group, reader, _ := quotaFixture(t, "cpu", "1", a, b, c)
	var denied atomic.Bool
	summary := mockSummary(t, func(w http.ResponseWriter, r *http.Request) {
		if denied.Load() {
			http.Error(w, "denied", http.StatusForbidden)
			return
		}
		fmt.Fprint(w, `{"pods":[
			{"podRef":{"namespace":"team","name":"a","uid":"a"},"cpu":{"usageNanoCores":0},
			 "volume":[{"name":"system","pvcRef":{"namespace":"team","name":"claim"},"usedBytes":0}]},
			{"podRef":{"namespace":"team","name":"b","uid":"b"},"memory":{"workingSetBytes":0}},
			{"podRef":{"namespace":"team","name":"c","uid":"old"},"cpu":{"usageNanoCores":999999999}},
			{"podRef":{"namespace":"other","name":"c","uid":"c"},"memory":{"workingSetBytes":999999999}}
		]}`)
	})
	calls := 0
	fallback := func(_ context.Context, namespace string) (map[string]v1.ResourceList, error) {
		calls++
		require.Equal(t, "team", namespace)
		values := v1.ResourceList{"cpu": resource.MustParse("50m"), "memory": resource.MustParse("1Mi")}
		return map[string]v1.ResourceList{"a": values, "b": values, "c": values}, nil
	}
	values, err := ReadUsage(t.Context(), reader, "team", group.Name, fallback, summary)
	require.NoError(t, err)
	require.Equal(t, 1, calls)
	require.EqualValues(t, 100, values.Cpu().MilliValue())
	require.EqualValues(t, 2<<20, values.Memory().Value())
	require.Contains(t, values, ResourceRootfsDiskSize)
	disk := values[ResourceRootfsDiskSize]
	require.True(t, disk.IsZero())
	denied.Store(true)
	values, err = ReadUsage(t.Context(), reader, "team", group.Name, fallback, summary)
	require.NoError(t, err)
	require.Equal(t, 2, calls)
	require.Len(t, values, 2)
	require.EqualValues(t, 150, values.Cpu().MilliValue())
	require.EqualValues(t, 3<<20, values.Memory().Value())
}

func TestReadUsageSummaryPending(t *testing.T) {
	pod := summaryPod("waiting", "n1")
	pod.Status.Phase = v1.PodPending
	group, reader, _ := quotaFixture(t, "cpu", "1", pod)
	summary := mockSummary(t, func(http.ResponseWriter, *http.Request) { t.Error("不应请求节点") })
	values, err := ReadUsage(t.Context(), reader, "team", group.Name, func(context.Context, string) (map[string]v1.ResourceList, error) {
		t.Fatal("不应请求 Metrics Server")
		return nil, nil
	}, summary)
	require.NoError(t, err)
	require.Empty(t, values)
}

func TestSystemDiskUsage(t *testing.T) {
	a := summaryPod("a", "node")
	attachClaim(a, "system", "claim")
	attachClaim(a, "other", "other")
	a.Annotations[rootfsSizeAnnotation] = "10Gi"
	a.Annotations[rootfsLayerAnnotation] = `[{"volumeName":"system"}]`
	valid := collector.VolumeStats{Name: "system", PVCRef: &collector.PVCRef{Namespace: "team", Name: "claim"}, UsedBytes: ptr.To(uint64(4096))}
	for _, tc := range []struct {
		name   string
		layer  string
		sample collector.VolumeStats
	}{
		{"no annotation", "", valid},
		{"bad JSON", "{", valid},
		{"empty list", "[]", valid},
		{"unresolved volume", `[{"volumeName":"unknown"}]`, valid},
		{"incomplete group", `[{"volumeName":"system"},{"volumeName":"other"}]`, valid},
		{"missing usedBytes", a.Annotations[rootfsLayerAnnotation], collector.VolumeStats{Name: "system", PVCRef: valid.PVCRef}},
		{"wrong name", a.Annotations[rootfsLayerAnnotation], collector.VolumeStats{Name: "other", PVCRef: valid.PVCRef, UsedBytes: valid.UsedBytes}},
		{"wrong claim", a.Annotations[rootfsLayerAnnotation], collector.VolumeStats{Name: "system", PVCRef: &collector.PVCRef{Namespace: "team", Name: "other"}, UsedBytes: valid.UsedBytes}},
		{"wrong namespace", a.Annotations[rootfsLayerAnnotation], collector.VolumeStats{Name: "system", PVCRef: &collector.PVCRef{Namespace: "other", Name: "claim"}, UsedBytes: valid.UsedBytes}},
		{"overflow", a.Annotations[rootfsLayerAnnotation], collector.VolumeStats{Name: "system", PVCRef: valid.PVCRef, UsedBytes: ptr.To(^uint64(0))}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pod := a.DeepCopy()
			if tc.layer == "" {
				delete(pod.Annotations, rootfsLayerAnnotation)
			} else {
				pod.Annotations[rootfsLayerAnnotation] = tc.layer
			}
			values := systemDiskUsage([]*v1.Pod{pod}, map[types.UID]*collector.PodStats{"a": {Volumes: []collector.VolumeStats{tc.sample}}}, nil)
			require.Empty(t, values)
		})
	}
	b := a.DeepCopy()
	b.Name, b.UID = "b", "b"
	values := systemDiskUsage([]*v1.Pod{a, b}, map[types.UID]*collector.PodStats{"a": {Volumes: []collector.VolumeStats{valid}}}, nil)
	q, ok := values[ResourceRootfsDiskSize]
	require.True(t, ok, "同一 PVC 只要一个副本上报即可")
	require.EqualValues(t, 4096, q.Value())

	// Kubelet 的 pvcRef 可选。已核对 Pod UID 和卷名时仍可从 PodSpec 定位声明。
	byName := collector.VolumeStats{Name: "system", UsedBytes: ptr.To(uint64(8192))}
	values = systemDiskUsage([]*v1.Pod{a, b}, map[types.UID]*collector.PodStats{
		"a": {Volumes: []collector.VolumeStats{byName}}, "b": {Volumes: []collector.VolumeStats{valid}},
	}, nil)
	q, ok = values[ResourceRootfsDiskSize]
	require.True(t, ok)
	require.EqualValues(t, 8192, q.Value(), "同卷同时间戳取较大用量")
}

func TestSystemDiskSubdirectories(t *testing.T) {
	a := summaryPod("a", "n1")
	attachClaim(a, "system", "shared")
	attachClaim(a, "alias", "shared")
	a.Annotations[rootfsLayerAnnotation] = `[{"volumeName":"system","path":"root/app/system"},{"volumeName":"alias","path":"root/app/system/cache"}]`
	b := a.DeepCopy()
	b.Name, b.UID = "b", "b"
	b.Annotations[rootfsLayerAnnotation] = `[{"volumeName":"system","path":"root/app/system"},{"volumeName":"alias","path":"root/app/system2"}]`
	legacy := a.DeepCopy()
	legacy.Name, legacy.UID = "legacy", "legacy"
	legacy.Annotations[rootfsLayerAnnotation] = `[{"volumeName":"system"}]`
	stats := map[types.UID]*collector.PodStats{}
	for _, pod := range []*v1.Pod{a, b, legacy} {
		stats[pod.UID] = &collector.PodStats{Volumes: []collector.VolumeStats{{Name: "system", UsedBytes: ptr.To(uint64(53 << 30))}}}
	}
	calls := 0
	read := func(ref collector.PVCRef, pod *v1.Pod, dirs []string) diskSample {
		calls++
		require.Equal(t, collector.PVCRef{Namespace: "team", Name: "shared"}, ref)
		require.Equal(t, a.UID, pod.UID)
		require.Equal(t, []string{"root/app/system", "root/app/system2"}, dirs)
		return diskSample{ResourceRootfsDiskSize, 1024}
	}
	values := systemDiskUsage([]*v1.Pod{legacy, b, a}, stats, read)
	require.EqualValues(t, 1024, values.Name(ResourceRootfsDiskSize, resource.BinarySI).Value())
	require.Equal(t, 1, calls)
	require.Empty(t, systemDiskUsage([]*v1.Pod{a}, stats, nil), "缺少目录统计时不能用整卷读数")
	for _, raw := range []string{`""`, `null`, `false`, `"."`, `".."`, `"/root"`, `"a/../b"`, `"a/./b"`, `"a//b"`, `"a/"`, `"a\\b"`, `"a\u0000b"`, `"a\nb"`} {
		a.Annotations[rootfsLayerAnnotation] = `[{"volumeName":"system","path":` + raw + `}]`
		require.Empty(t, systemDiskUsage([]*v1.Pod{a}, stats, read), raw)
	}
	require.Equal(t, 1, calls)
}
