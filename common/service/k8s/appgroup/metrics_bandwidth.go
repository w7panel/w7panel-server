package appgroup

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/url"
	"regexp"
	"sort"
	"strings"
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

// WithBandwidthQuery 注入调用者有权访问的 VictoriaMetrics 即时查询。
func (s *SummaryReader) WithBandwidthQuery(query func(context.Context, string) ([]byte, error)) *SummaryReader {
	s.queryBandwidth = query
	return s
}

// 即时查询范围向量会返回原始时间戳。query_range 的步长可能把同一个点重复多次。
func (s *SummaryReader) metricsBandwidth(ctx context.Context, pods []*corev1.Pod) map[types.UID]networkRate {
	targets := make(map[types.UID]*corev1.Pod, len(pods))
	names := make([]string, 0, len(pods))
	for _, pod := range pods {
		targets[pod.UID] = pod
		names = append(names, regexp.QuoteMeta(pod.Name))
	}
	sort.Strings(names)
	rates := make(map[types.UID]networkRate, len(pods))
	for len(names) > 0 && ctx.Err() == nil {
		// 控制 Kubernetes Service 代理的 URL 长度，常规应用只需一次查询。
		n, size := 0, 0
		for n < len(names) {
			size += len(url.QueryEscape(names[n])) + 3
			if n > 0 && size > maxPodSelectorBytes {
				break
			}
			n++
		}
		expr := fmt.Sprintf(`{__name__=~"%s|%s",job="default/w7panel-metrics-node-cadvisor",namespace=%q,pod=~%q,interface="eth0",container=~"|POD"}[%ds]`,
			receiveMetric, transmitMetric, pods[0].Namespace, strings.Join(names[:n], "|"), int(2*maxMetricsInterval/time.Second))
		names = names[n:]
		// 只合并同一登录会话、同一组目标的在途查询，每次都按当前 Pod UID 重新筛选。
		result := bandwidthRequests.DoChan(s.scope+"/"+expr, func() (any, error) {
			// 单个页面取消不能中断仍有其他等待者的查询。
			fetch, cancel := context.WithTimeout(context.WithoutCancel(ctx), summaryTimeout)
			defer cancel()
			return s.queryBandwidth(fetch, expr)
		})
		select {
		case <-ctx.Done():
			return rates
		case r := <-result:
			if r.Err != nil {
				return rates
			}
			parseMetricsBandwidth(r.Val.([]byte), targets, time.Now(), rates)
		}
	}
	return rates
}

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
