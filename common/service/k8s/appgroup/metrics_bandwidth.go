package appgroup

import (
	"encoding/json"
	"math"
	"time"

	"github.com/prometheus/common/model"
	"golang.org/x/sync/singleflight"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"
)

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
