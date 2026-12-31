package appgroup

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/w7panel/w7panel/common/service/k8s/metrics/collector"
	api "github.com/w7panel/w7panel/k8s/pkg/apis/appgroup/v1alpha1"
	v1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/cache"
	coreclient "k8s.io/client-go/kubernetes/typed/core/v1"
	"k8s.io/client-go/rest"
	clocktesting "k8s.io/utils/clock/testing"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

func TestReadUsageBandwidth(t *testing.T) {
	pod := func(name, node string) *v1.Pod {
		return &v1.Pod{ObjectMeta: quotaObjectMeta(name), Spec: v1.PodSpec{NodeName: node},
			Status: v1.PodStatus{Phase: v1.PodRunning}}
	}
	a, b, c := pod("a", "n1"), pod("b", "n1"), pod("c", "n2")
	other, done, pending := pod("other", "n3"), pod("done", "n3"), pod("pending", "n3")
	other.Annotations[api.GroupNameKey] = "team.other"
	done.Status.Phase, pending.Status.Phase = v1.PodSucceeded, v1.PodPending
	group, reader, _ := quotaFixture(t, "cpu", "1", a, b, c, other, done, pending)
	before := group.ResourceVersion
	metrics := func(context.Context, string) (map[string]v1.ResourceList, error) {
		values := v1.ResourceList{"cpu": resource.MustParse("10m"), "memory": resource.MustParse("32Mi")}
		return map[string]v1.ResourceList{"a": values, "b": values, "c": values}, nil
	}

	var step, calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Method != http.MethodGet || r.Header.Get("Authorization") != "Bearer test-user" {
			t.Errorf("unexpected node request %s", r.Method)
		}
		i := step.Load()
		sample := func(name, uid string, seconds, rx, tx int32) string {
			return fmt.Sprintf(`{"podRef":{"namespace":"team","name":%q,"uid":%q},
				"network":{"time":"2026-12-28T00:00:%02dZ","name":"eth0","rxBytes":%d,"txBytes":%d,
				"interfaces":[{"name":"eth0","rxBytes":%d,"txBytes":%d}]}}`, name, uid, seconds*i, i*rx, i*tx, i*rx, i*tx)
		}
		switch r.URL.Path {
		case "/api/v1/nodes/n1/proxy/stats/summary":
			fmt.Fprintf(w, `{"pods":[%s,%s,%s]}`, sample("a", "a", 10, 1250000, 0), sample("b", "b", 10, 0, 625000), sample("a", "old", 10, 9000000, 9000000))
		case "/api/v1/nodes/n2/proxy/stats/summary":
			switch i {
			case 2:
				http.Error(w, "denied", http.StatusForbidden)
			case 3:
				fmt.Fprint(w, `{"pods":[]}`)
			case 4:
				fmt.Fprint(w, `invalid`)
			default:
				fmt.Fprintf(w, `{"pods":[%s]}`, sample("c", "c", 5, 312500, 1250000))
			}
		case "/api/v1/nodes/n2/proxy/metrics/cadvisor":
			if i != 4 {
				t.Errorf("只有 Summary 解码失败时应查询兜底指标，当前步骤 %d", i)
			}
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
		default:
			t.Errorf("unexpected node %s", r.URL.Path)
		}
	}))
	defer server.Close()
	kube, err := coreclient.NewForConfig(&rest.Config{Host: server.URL, BearerToken: "test-user", QPS: -1})
	require.NoError(t, err)
	query := func(scope string) v1.ResourceList {
		t.Helper()
		read := newTestUsageReader(kube.RESTClient(), server.URL+scope)
		values, err := ReadUsage(t.Context(), reader, "team", group.Name, metrics, read)
		require.NoError(t, err)
		require.EqualValues(t, 30, values.Cpu().MilliValue())
		require.EqualValues(t, 96<<20, values.Memory().Value())
		return values
	}
	require.Len(t, query("user1"), 2)
	step.Store(1)
	rates := query("user1")
	require.EqualValues(t, 4, calls.Load())
	down, up := rates["ingress-bandwidth"], rates["egress-bandwidth"]
	require.Equal(t, "1500k", down.String())
	require.Equal(t, "2500k", up.String())
	require.Equal(t, rates, query("user1"), "重复的时间戳不能使带宽变为零")
	require.Len(t, query("user2"), 2, "凭据之间不共享基线")
	for i := int32(2); i <= 4; i++ {
		step.Store(i)
		require.Len(t, query("user1"), 2, "节点无权限、缺样本或解码失败时不能返回部分带宽")
	}
	a.Spec.HostNetwork = true
	require.NoError(t, reader.Update(t.Context(), a))
	count := calls.Load()
	require.Len(t, query("user1"), 2)
	require.Equal(t, count+2, calls.Load(), "主机网络只影响带宽，其他指标仍查询节点")
	require.NoError(t, reader.Get(t.Context(), client.ObjectKeyFromObject(group), group))
	require.Equal(t, before, group.ResourceVersion)
	require.Nil(t, group.Status.Scheduling)
}

func TestBandwidthSampleRate(t *testing.T) {
	key := t.Name()
	t.Cleanup(func() { networkSamples.Remove(key) })
	sample := func(seconds int64, rx, tx uint64) collector.NetworkStats {
		return collector.NetworkStats{Time: time.Unix(seconds, 0), Name: "eth0", Rx: ptr.To(rx), Tx: ptr.To(tx)}
	}
	check := func(current collector.NetworkStats, valid bool, down, up float64) {
		t.Helper()
		rx, tx, ok := sampleRate(key, current)
		require.Equal(t, valid, ok)
		require.Equal(t, down, rx)
		require.Equal(t, up, tx)
	}
	check(sample(1, 1000, 2000), false, 0, 0)
	check(sample(1, 1000, 2000), false, 0, 0)
	check(sample(3, 1000, 2000), true, 0, 0)
	check(sample(3, 1500, 2000), false, 0, 0)
	check(sample(2, 5000, 6000), false, 0, 0)
	check(sample(7, 1100, 2250), true, 200, 500)
	check(sample(9, 0, 2270), false, 0, 0)
	check(sample(10, 20, 2300), true, 160, 240)
	check(sample(31, 50, 2400), false, 0, 0)
	check(sample(51, 100, 2500), true, 20, 40)
	missing := sample(53, 100, 2500)
	missing.Tx = nil
	check(missing, false, 0, 0)
	check(sample(55, 110, 2575), true, 20, 150)
	changed := sample(57, 200, 2600)
	changed.Name = "eth1"
	check(changed, false, 0, 0)
	// 同 UID 且计数已超过重启前的值，也不能跨新的网络生命周期计算。
	restarted := sample(64, 500, 3600)
	restarted.Name = "eth1"
	restarted.StartTime = time.Unix(62, 0)
	check(restarted, false, 0, 0)
	next := sample(74, 600, 4100)
	next.Name, next.StartTime = restarted.Name, restarted.StartTime
	check(next, true, 80, 400)
}

const secondNetworkUID = "01234567-89ab-cdef-0123-456789abcdee"

func vmSeries(pod *v1.Pod, metric string, end, gap int64, value string) string {
	id := "/kubepods.slice/kubepods-besteffort-pod" + strings.ReplaceAll(string(pod.UID), "-", "_") + ".slice/cri-containerd-sandbox.scope"
	return fmt.Sprintf(`{"metric":{"__name__":%q,"pod":%q,"namespace":"team","node":%q,"interface":"eth0","id":%q,"job":"default/w7panel-metrics-node-cadvisor"},"values":[[%d.123,"0"],[%d.123,"5"],[%d.123,%q]]}`,
		metric, pod.Name, pod.Spec.NodeName, id, end-gap-1, end-gap, end, value)
}

func vmResult(rows ...string) []byte {
	return []byte(`{"status":"success","data":{"resultType":"matrix","result":[` + strings.Join(rows, ",") + `]}}`)
}

func TestReadUsageMetricsBandwidth(t *testing.T) {
	a, b := summaryPod("a.web", "n1"), summaryPod("b", "n2")
	a.UID, b.UID = testNetworkUID, secondNetworkUID
	attachClaim(b, "system", "shared")
	b.Annotations[rootfsLayerAnnotation] = `[{"volumeName":"system"}]`
	other := summaryPod("stopped", "n3")
	other.Status.Phase = v1.PodSucceeded
	group, reader, _ := quotaFixture(t, "cpu", "1", a, b, other)
	var step, queries, cadvisor atomic.Int32
	s := mockSummary(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/nodes/n1/proxy/stats/summary":
			http.Error(w, "failed to list pod stats", 500)
		case "/api/v1/nodes/n2/proxy/stats/summary":
			i := step.Load()
			fmt.Fprintf(w, `{"pods":[{"podRef":{"namespace":"team","name":"b","uid":%q},"volume":[{"name":"system","usedBytes":1024}],"cpu":{"usageNanoCores":10000000},"memory":{"workingSetBytes":1048576},"network":{"name":"eth0","time":"2026-12-29T10:00:%02dZ","rxBytes":%d,"txBytes":%d}}]}`, secondNetworkUID, i*10, i*1250000, i*625000)
		case "/api/v1/nodes/n1/proxy/metrics/cadvisor":
			cadvisor.Add(1)
			http.Error(w, "unavailable", 500)
		default:
			t.Errorf("unexpected %s", r.URL.Path)
		}
	})
	s.WithBandwidthQuery(func(ctx context.Context, expr string) ([]byte, error) {
		queries.Add(1)
		if _, ok := ctx.Deadline(); !ok || !strings.Contains(expr, `namespace="team",pod=~"a\\.web|b",interface="eth0"`) ||
			!strings.Contains(expr, receiveMetric+"|"+transmitMetric) || !strings.HasSuffix(expr, "[150s]") {
			t.Errorf("unexpected query %q", expr)
		}
		now := time.Now().Unix() - 30
		rows := []string{vmSeries(a, receiveMetric, now, 60, "7500005"), vmSeries(a, transmitMetric, now, 60, "5")}
		switch step.Load() {
		case 0:
			rows = append(rows, vmSeries(b, receiveMetric, now, 60, "5"), vmSeries(b, transmitMetric, now, 60, "5"))
		case 1:
			rows = append(rows, vmSeries(b, receiveMetric, now, 60, "120000005"))
		default:
			return nil, errors.New("no monitoring service")
		}
		return vmResult(rows...), nil
	})
	fallback := func(context.Context, string) (map[string]v1.ResourceList, error) {
		return map[string]v1.ResourceList{a.Name: {"cpu": resource.MustParse("20m"), "memory": resource.MustParse("1Mi")}}, nil
	}
	read := func() v1.ResourceList {
		t.Helper()
		values, err := ReadUsage(t.Context(), reader, "team", group.Name, fallback, s)
		require.NoError(t, err)
		require.EqualValues(t, 30, values.Cpu().MilliValue())
		require.EqualValues(t, 2<<20, values.Memory().Value())
		require.EqualValues(t, 1024, values.Name(ResourceRootfsDiskSize, resource.BinarySI).Value())
		return values
	}
	values := read()
	down, up := values["ingress-bandwidth"], values["egress-bandwidth"]
	require.Equal(t, "1M", down.String())
	require.Contains(t, values, v1.ResourceName("egress-bandwidth"))
	require.True(t, up.IsZero())
	require.EqualValues(t, 1, queries.Load(), "首次查询即有速率，两个 Pod 共用一次查询")
	step.Store(1)
	values = read()
	down, up = values["ingress-bandwidth"], values["egress-bandwidth"]
	require.Equal(t, "2M", down.String(), "只回退缺失的 Pod，两个方向来自同一来源")
	require.Equal(t, "500k", up.String())
	require.Zero(t, cadvisor.Load(), "指标服务覆盖了 Summary 故障节点")
	step.Store(2)
	require.Len(t, read(), 3, "不能返回部分副本的速率")
	require.EqualValues(t, 1, cadvisor.Load())
	a.Spec.HostNetwork = true
	require.NoError(t, reader.Update(t.Context(), a))
	require.Len(t, read(), 3)
	require.EqualValues(t, 3, queries.Load(), "主机网络跳过指标查询")
}

func TestMetricsBandwidthValidation(t *testing.T) {
	pod := summaryPod("web", "n1")
	pod.UID = testNetworkUID
	targets := map[types.UID]*v1.Pod{pod.UID: pod}
	end := int64(1798522986)
	rx := vmSeries(pod, receiveMetric, end, 60, "7.500005e+06")
	tx := vmSeries(pod, transmitMetric, end, 60, "3750005")
	parse := func(data []byte, age int64) map[types.UID]networkRate {
		values := map[types.UID]networkRate{}
		parseMetricsBandwidth(data, targets, time.Unix(end+age, 123000000), values)
		return values
	}
	require.Equal(t, networkRate{1000000, 500000}, parse(vmResult(rx, tx), 60)[pod.UID])
	require.Empty(t, parse(vmResult(rx, tx), 76))
	require.Empty(t, parse(vmResult(rx, tx), -8))
	for name, data := range map[string][]byte{
		"partial response":  []byte(strings.Replace(string(vmResult(rx, tx)), `"status":`, `"isPartial":true,"status":`, 1)),
		"missing direction": vmResult(rx),
		"wrong node":        vmResult(strings.Replace(rx, "n1", "other", 1), tx),
		"wrong namespace":   vmResult(strings.Replace(rx, "team", "other", 1), tx),
		"wrong pod":         vmResult(strings.Replace(rx, "web", "other", 1), tx),
		"old uid":           vmResult(strings.Replace(rx, "89ab", "89ac", 1), tx),
		"different sandbox": vmResult(strings.Replace(rx, "sandbox", "sandbox2", 1), tx),
		"other interface":   vmResult(strings.Replace(rx, "eth0", "tunl0", 1), tx),
		"duplicate":         vmResult(rx, rx, tx),
		"timestamps differ": vmResult(rx, vmSeries(pod, transmitMetric, end-1, 60, "10")),
		"counter reset":     vmResult(rx, vmSeries(pod, transmitMetric, end, 60, "1")),
		"nan":               vmResult(rx, vmSeries(pod, transmitMetric, end, 60, "NaN")),
		"long gap":          vmResult(vmSeries(pod, receiveMetric, end, 80, "6"), vmSeries(pod, transmitMetric, end, 80, "7")),
		"duplicate time":    vmResult(vmSeries(pod, receiveMetric, end, 0, "6"), vmSeries(pod, transmitMetric, end, 0, "7")),
		"error":             []byte(strings.Replace(string(vmResult(rx, tx)), "success", "error", 1)),
		"malformed":         []byte("{"),
	} {
		t.Run(name, func(t *testing.T) { require.Empty(t, parse(data, 5)) })
	}
}

func TestMetricsBandwidthConcurrentCancellation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		pod := summaryPod("web", "n1")
		pod.UID = testNetworkUID
		pods := []*v1.Pod{pod}
		var calls atomic.Int32
		started, release := make(chan struct{}), make(chan struct{})
		s := newTestUsageReader(nil, t.Name()).WithBandwidthQuery(func(ctx context.Context, expr string) ([]byte, error) {
			if calls.Add(1) == 1 {
				close(started)
			}
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-release:
				now := time.Now().Unix()
				return vmResult(vmSeries(pod, receiveMetric, now, 60, "7500005"), vmSeries(pod, transmitMetric, now, 60, "5")), nil
			}
		})
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		first := make(chan map[types.UID]networkRate, 1)
		go func() { first <- s.metricsBandwidth(ctx, pods) }()
		<-started
		cancel()
		require.Empty(t, <-first)
		// 第二个调用者应复用第一个页面启动的查询，且取消第一个页面对它没有影响。
		second := make(chan map[types.UID]networkRate, 1)
		go func() { second <- s.metricsBandwidth(t.Context(), pods) }()
		synctest.Wait()
		require.EqualValues(t, 1, calls.Load())
		other := *s
		other.Scope += "-other"
		third := make(chan map[types.UID]networkRate, 1)
		go func() { third <- other.metricsBandwidth(t.Context(), pods) }()
		synctest.Wait()
		require.EqualValues(t, 2, calls.Load())
		close(release)
		require.Equal(t, networkRate{down: 1000000}, (<-second)[pod.UID])
		require.NotEmpty(t, <-third)
	})
}

func TestMetricsBandwidthTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		stopped := make(chan struct{})
		s := newTestUsageReader(nil, t.Name()).WithBandwidthQuery(func(ctx context.Context, expr string) ([]byte, error) {
			defer close(stopped)
			<-ctx.Done()
			return nil, ctx.Err()
		})
		ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
		defer cancel()
		start := time.Now()
		require.Empty(t, s.metricsBandwidth(ctx, []*v1.Pod{summaryPod("web", "n1")}))
		require.Equal(t, 100*time.Millisecond, time.Since(start))
		<-stopped
		require.Equal(t, summaryTimeout, time.Since(start), "共享查询也必须在采集预算内停止")
	})
}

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
