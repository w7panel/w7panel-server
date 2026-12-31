package appgroup

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/w7panel/w7panel/common/service/k8s/metrics/collector"
	api "github.com/w7panel/w7panel/k8s/pkg/apis/appgroup/v1alpha1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	coreclient "k8s.io/client-go/kubernetes/typed/core/v1"
	"k8s.io/client-go/rest"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

func TestReadUsageBandwidth(t *testing.T) {
	pod := func(name, node string) *corev1.Pod {
		return &corev1.Pod{ObjectMeta: quotaObjectMeta(name), Spec: corev1.PodSpec{NodeName: node},
			Status: corev1.PodStatus{Phase: corev1.PodRunning}}
	}
	a, b, c := pod("a", "n1"), pod("b", "n1"), pod("c", "n2")
	other, done, pending := pod("other", "n3"), pod("done", "n3"), pod("pending", "n3")
	other.Annotations[api.GroupNameKey] = "team.other"
	done.Status.Phase, pending.Status.Phase = corev1.PodSucceeded, corev1.PodPending
	group, reader, _ := quotaFixture(t, "cpu", "1", a, b, c, other, done, pending)
	before := group.ResourceVersion
	metrics := func(context.Context, string) (map[string]corev1.ResourceList, error) {
		values := corev1.ResourceList{"cpu": resource.MustParse("10m"), "memory": resource.MustParse("32Mi")}
		return map[string]corev1.ResourceList{"a": values, "b": values, "c": values}, nil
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
	query := func(scope string) corev1.ResourceList {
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
