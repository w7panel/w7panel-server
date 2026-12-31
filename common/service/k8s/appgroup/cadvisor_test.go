package appgroup

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/w7panel/w7panel/common/service/k8s/metrics/collector"
	v1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/apimachinery/pkg/util/cache"
	clocktesting "k8s.io/utils/clock/testing"
)

const testNetworkUID = "01234567-89ab-cdef-0123-456789abcdef"

func testNetworkSeries(id, iface, rx, tx string, at int64) string {
	labels := fmt.Sprintf(`{container="",id=%q,image="pause:3.10",interface=%q,name="sandbox",namespace="team",pod="web"}`, id, iface)
	return fmt.Sprintf("%s%s %s %d\n%s%s %s %d\n", receiveMetric, labels, rx, at, transmitMetric, labels, tx, at)
}

func TestReadUsageCadvisorFallback(t *testing.T) {
	clock := clocktesting.NewFakeClock(time.Now())
	previous := cadvisorSamples
	cadvisorSamples = cache.NewLRUExpireCacheWithClock(128, clock)
	t.Cleanup(func() { cadvisorSamples = previous })

	pod := summaryPod("web", "n1")
	pod.UID = testNetworkUID
	group, reader, _ := quotaFixture(t, "cpu", "1", pod)
	var calls, code atomic.Int32
	code.Store(500)
	summary := mockSummary(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/nodes/n1/proxy/stats/summary":
			if status := int(code.Load()); status != 200 {
				http.Error(w, "failed to list pod stats: get filesystem info", status)
				return
			}
			fmt.Fprintf(w, `{"pods":[{"podRef":{"namespace":"team","name":"web","uid":%q},"network":{"name":"eth0","time":"2026-12-29T10:00:00Z","rxBytes":9900000,"txBytes":9900000}}]}`, testNetworkUID)
		case "/api/v1/nodes/n1/proxy/metrics/cadvisor":
			i := calls.Add(1)
			id := "/kubepods.slice/kubepods-besteffort-pod" + strings.ReplaceAll(testNetworkUID, "-", "_") + ".slice/cri-containerd-abcdef.scope"
			at := int64(1700000000000) + int64(i)*10000
			fmt.Fprint(w, "# HELP unrelated example\nunrelated{foo=\"bar\"} 1\n")
			fmt.Fprint(w, testNetworkSeries(id, "eth0", fmt.Sprint(1250000*i), fmt.Sprintf("%e", float64(i)*625000), at))
			fmt.Fprint(w, testNetworkSeries(id, "tunl0", "99999999", "99999999", at))
		default:
			t.Errorf("unexpected request %s", r.URL.Path)
		}
	})
	fallback := func(context.Context, string) (map[string]v1.ResourceList, error) {
		return map[string]v1.ResourceList{"web": {"cpu": resource.MustParse("25m"), "memory": resource.MustParse("512Mi")}}, nil
	}
	query := func() v1.ResourceList {
		t.Helper()
		values, err := ReadUsage(t.Context(), reader, "team", group.Name, fallback, summary)
		require.NoError(t, err)
		require.EqualValues(t, 25, values.Cpu().MilliValue())
		require.EqualValues(t, 512<<20, values.Memory().Value())
		require.NotContains(t, values, ResourceRootfsDiskSize)
		return values
	}
	require.Len(t, query(), 2)
	clock.Step(9 * time.Second)
	require.Len(t, query(), 2)
	require.EqualValues(t, 1, calls.Load())
	clock.Step(2 * time.Second)
	values := query()
	down, up := values["ingress-bandwidth"], values["egress-bandwidth"]
	require.Equal(t, "1M", down.String())
	require.Equal(t, "500k", up.String())
	require.Equal(t, values, query(), "缓存的原始计数不能推进基线")
	require.EqualValues(t, 2, calls.Load())

	for _, status := range []int32{200, 403, 401, 429} {
		code.Store(status)
		clock.Step(11 * time.Second)
		require.Len(t, query(), 2, "恢复 Summary 时不能与 cAdvisor 跨来源计算")
	}
	require.EqualValues(t, 2, calls.Load(), "成功、拒绝或限流时不应查询 cAdvisor")
}

func TestCadvisorConcurrentAndFailureCooldown(t *testing.T) {
	var calls atomic.Int32
	reader := mockSummary(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		http.Error(w, "failed", http.StatusInternalServerError)
	})
	var wg sync.WaitGroup
	for range 12 {
		wg.Go(func() {
			if stats := reader.nodeNetworkFallback(t.Context(), "n1"); len(stats) != 0 {
				t.Error("failed scrape yielded samples")
			}
		})
	}
	wg.Wait()
	require.Nil(t, reader.nodeNetworkFallback(t.Context(), "n1"))
	require.EqualValues(t, 1, calls.Load())
	require.Nil(t, reader.nodeNetworkFallback(t.Context(), "n2"))
	other := newTestUsageReader(reader.Client, reader.Scope+"-other")
	require.Nil(t, other.nodeNetworkFallback(t.Context(), "n1"))
	require.EqualValues(t, 3, calls.Load(), "不同节点和登录会话须独立请求")
}

func TestCadvisorPodIdentityAndRestart(t *testing.T) {
	id := "/kubepods/burstable/pod" + testNetworkUID + "/sandbox-1"
	ref := collector.PodRef{Namespace: "team", Name: "web", UID: testNetworkUID}
	data := testNetworkSeries(id, "eth0", "205453", "4.424916e+06", 1700000000000)
	read := func(s string) collector.NetworkStats {
		t.Helper()
		stats, err := parseCadvisorNetwork(strings.NewReader(s))
		require.NoError(t, err)
		if stats[ref] == nil {
			return collector.NetworkStats{}
		}
		return stats[ref].Network
	}
	sample := read(data)
	require.EqualValues(t, 205453, *sample.Rx)
	require.EqualValues(t, 4424916, *sample.Tx)
	require.Equal(t, int64(1700000000000), sample.Time.UnixMilli())
	for _, s := range []string{
		strings.ReplaceAll(data, testNetworkUID, "00000000-0000-4000-8000-000000000000"),
		strings.ReplaceAll(data, id, "/missing-uid"),
		strings.ReplaceAll(data, "team", "other"),
		strings.ReplaceAll(data, "eth0", "lo"),
		strings.ReplaceAll(data, `container=""`, `container="web"`),
		strings.ReplaceAll(data, " 1700000000000", ""),
		strings.Replace(data, "205453", "NaN", 1),
		strings.Replace(data, "1700000000000", "1700000000001", 1),
		strings.Split(data, "\n")[0],
	} {
		n := read(s)
		require.True(t, n.Rx == nil || n.Tx == nil, "不能用错误归属、无效或时间不一致的样本")
	}
	key := t.Name()
	t.Cleanup(func() { networkSamples.Remove(key) })
	_, _, ok := sampleRate(key, sample)
	require.False(t, ok)
	next := read(testNetworkSeries(id+"-new", "eth0", "999999", "8888888", 1700000010000))
	_, _, ok = sampleRate(key, next)
	require.False(t, ok, "网络沙箱替换后重建基线")
	last := read(testNetworkSeries(id+"-new", "eth0", "999999", "8888888", 1700000020000))
	down, up, ok := sampleRate(key, last)
	require.True(t, ok)
	require.Zero(t, down)
	require.Zero(t, up)
}
