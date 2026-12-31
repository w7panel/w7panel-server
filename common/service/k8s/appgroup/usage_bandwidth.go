package appgroup

import (
	"encoding/json"
	"io"
	"math"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/prometheus/common/model"
	"github.com/w7panel/w7panel/common/service/k8s/metrics/collector"
	"golang.org/x/sync/singleflight"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/cache"
)

// 允许一次轮询未取得新样本，超过两个轮询周期则重新建立基线。
const sampleLifetime = 20 * time.Second

var (
	sampleMu sync.Mutex
	// 仅保留选中 Pod 的原始计数器，按凭据、节点及 Pod UID 隔离。
	networkSamples = cache.NewLRUExpireCache(20000)
)

func sameSource(s, other collector.NetworkStats) bool {
	return s.StartTime.Equal(other.StartTime) && s.Name == other.Name && s.SandboxID == other.SandboxID
}

type samplePair struct {
	previous, latest collector.NetworkStats
}

type networkRate struct {
	down, up float64
}

func bandwidthUsage(scope string, pods []*corev1.Pod, stats map[types.UID]*collector.PodStats, rates map[types.UID]networkRate) corev1.ResourceList {
	var down, up float64
	complete := len(pods) > 0
	for _, pod := range pods {
		if pod.Spec.HostNetwork {
			return nil
		}
		rate, ok := rates[pod.UID]
		if sample := stats[pod.UID]; sample != nil {
			// 只用本地计数维护回退基线，避免监控服务短暂缺测时重新等待一轮。
			rx, tx, valid := sampleRate(scope+"/"+pod.Spec.NodeName+"/"+string(pod.UID), sample.Network)
			if !ok {
				rate, ok = networkRate{rx, tx}, valid
			}
		}
		complete = complete && ok
		down += rate.down
		up += rate.up
	}
	if !complete || down >= math.MaxInt64 || up >= math.MaxInt64 {
		return nil
	}
	return corev1.ResourceList{
		"ingress-bandwidth": *resource.NewQuantity(int64(math.Round(down)), resource.DecimalSI),
		"egress-bandwidth":  *resource.NewQuantity(int64(math.Round(up)), resource.DecimalSI),
	}
}

func sampleRate(key string, current collector.NetworkStats) (down, up float64, ok bool) {
	if current.Time.IsZero() || current.Rx == nil || current.Tx == nil {
		return 0, 0, false
	}
	sampleMu.Lock()
	defer sampleMu.Unlock()
	value, _ := networkSamples.Get(key)
	pair, _ := value.(samplePair)
	if current.Time.Before(pair.latest.Time) {
		return 0, 0, false
	}
	// 多个视图可能读到同一时间戳，不能用重复样本覆盖上一个有效采样点。
	if current.Time.Equal(pair.latest.Time) {
		if !sameSource(current, pair.latest) ||
			*current.Rx != *pair.latest.Rx || *current.Tx != *pair.latest.Tx {
			return 0, 0, false
		}
	} else {
		pair = samplePair{previous: pair.latest, latest: current}
		networkSamples.Add(key, pair, sampleLifetime)
	}
	prev := pair.previous
	elapsed := current.Time.Sub(prev.Time)
	if prev.Time.IsZero() || elapsed > sampleLifetime || !sameSource(current, prev) ||
		*current.Rx < *prev.Rx || *current.Tx < *prev.Tx {
		return 0, 0, false
	}
	scale := 8 / elapsed.Seconds()
	return float64(*current.Rx-*prev.Rx) * scale, float64(*current.Tx-*prev.Tx) * scale, true
}

const (
	// 兼容 60 秒抓取周期和短暂抖动。两个点都必须来自同一条原始序列。
	maxMetricsInterval  = 75 * time.Second
	maxPodSelectorBytes = 3000
)

var bandwidthRequests singleflight.Group

func parseMetricsBandwidth(raw []byte, targets map[types.UID]*corev1.Pod, now time.Time, rates map[types.UID]networkRate) {
	var response struct {
		Status    string
		IsPartial bool
		Data      struct {
			ResultType string
			Result     model.Matrix
		}
	}
	if json.Unmarshal(raw, &response) != nil || response.Status != "success" || response.IsPartial || response.Data.ResultType != "matrix" {
		return
	}
	type counters struct {
		rx, tx    *model.SampleStream
		ambiguous bool
	}
	byPod := make(map[types.UID]*counters)
	for _, series := range response.Data.Result {
		if series == nil {
			continue
		}
		m := series.Metric
		uid := networkPodUID(string(m["id"]))
		pod := targets[uid]
		if pod == nil || string(m["namespace"]) != pod.Namespace || string(m["pod"]) != pod.Name ||
			string(m["node"]) != pod.Spec.NodeName || m["interface"] != "eth0" ||
			(m["container"] != "" && m["container"] != "POD") {
			continue
		}
		pair := byPod[uid]
		if pair == nil {
			pair = &counters{}
			byPod[uid] = pair
		}
		switch m[model.MetricNameLabel] {
		case receiveMetric:
			pair.ambiguous = pair.ambiguous || pair.rx != nil
			pair.rx = series
		case transmitMetric:
			pair.ambiguous = pair.ambiguous || pair.tx != nil
			pair.tx = series
		}
	}
	for uid, pair := range byPod {
		if pair.ambiguous || pair.rx == nil || pair.tx == nil || pair.rx.Metric["id"] != pair.tx.Metric["id"] {
			continue
		}
		rx, tx := pair.rx.Values, pair.tx.Values
		if len(rx) < 2 || len(tx) < 2 {
			continue
		}
		a, b := rx[len(rx)-2], rx[len(rx)-1]
		c, d := tx[len(tx)-2], tx[len(tx)-1]
		elapsed := b.Timestamp.Sub(a.Timestamp)
		age := now.Sub(b.Timestamp.Time())
		if a.Timestamp != c.Timestamp || b.Timestamp != d.Timestamp || elapsed <= 0 || elapsed > maxMetricsInterval ||
			age < -5*time.Second || age > maxMetricsInterval || age > max(sampleLifetime, 2*elapsed) {
			continue
		}
		down, up := float64(b.Value-a.Value), float64(d.Value-c.Value)
		if a.Value < 0 || c.Value < 0 || down < 0 || up < 0 || b.Value >= math.MaxUint64 || d.Value >= math.MaxUint64 ||
			math.Trunc(down) != down || math.Trunc(up) != up {
			continue
		}
		scale := 8 / elapsed.Seconds()
		rates[uid] = networkRate{down * scale, up * scale}
	}
}

const (
	cadvisorTimeout  = 4 * time.Second
	cadvisorInterval = 10 * time.Second
	receiveMetric    = "container_network_receive_bytes_total"
	transmitMetric   = "container_network_transmit_bytes_total"
)

var (
	cadvisorRequests singleflight.Group
	cadvisorSamples  = cache.NewLRUExpireCache(128)
	// cgroupfs 为 /pod<uid>/，systemd 为 ...-pod<uid>.slice/，后者将连字符换成下划线。
	podCgroup = regexp.MustCompile(`(?:/|-)pod([0-9a-fA-F]{8}[-_][0-9a-fA-F]{4}[-_][0-9a-fA-F]{4}[-_][0-9a-fA-F]{4}[-_][0-9a-fA-F]{12})(?:\.slice)?(?:/|$)`)
)

func networkPodUID(id string) types.UID {
	match := podCgroup.FindStringSubmatch(id)
	if match == nil {
		return ""
	}
	return types.UID(strings.ReplaceAll(match[1], "_", "-"))
}

func parseCadvisorNetwork(body io.Reader) (collector.Summary, error) {
	families, err := collector.ParseMetrics(body, "counter", receiveMetric, transmitMetric)
	if err != nil {
		return nil, err
	}
	samples := collector.Summary{}
	for _, metric := range []string{receiveMetric, transmitMetric} {
		for _, point := range families[metric].GetMetric() {
			labels := make(map[string]string, len(point.Label))
			for _, pair := range point.Label {
				labels[pair.GetName()] = pair.GetValue()
			}
			// Kubelet 在 Linux 上的默认网卡为 eth0，不能叠加 tunl0、lo 或业务容器的计数。
			if labels["interface"] != "eth0" || (labels["container"] != "" && labels["container"] != "POD") ||
				labels["namespace"] == "" || labels["pod"] == "" || point.GetTimestampMs() <= 0 || point.Counter == nil {
				continue
			}
			uid := networkPodUID(labels["id"])
			n := point.Counter.GetValue()
			if uid == "" || n < 0 || n >= math.MaxUint64 || math.Trunc(n) != n {
				continue
			}
			ref := collector.PodRef{Namespace: labels["namespace"], Name: labels["pod"], UID: uid}
			at := time.UnixMilli(point.GetTimestampMs())
			latest := samples[ref]
			if latest == nil || latest.Network.Time.Before(at) {
				latest = &collector.PodStats{Ref: ref, Network: collector.NetworkStats{Time: at, Name: labels["interface"], SandboxID: labels["id"]}}
				samples[ref] = latest
			}
			if !latest.Network.Time.Equal(at) || latest.Network.SandboxID != labels["id"] {
				continue
			}
			value := uint64(n)
			if metric == receiveMetric {
				latest.Network.Rx = &value
			} else {
				latest.Network.Tx = &value
			}
		}
	}
	return samples, nil
}
