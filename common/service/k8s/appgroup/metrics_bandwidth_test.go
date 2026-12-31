package appgroup

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
	v1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/apimachinery/pkg/types"
)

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
