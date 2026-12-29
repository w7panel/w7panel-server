package appgroup

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"math"
	"regexp"
	"strings"
	"time"

	dto "github.com/prometheus/client_model/go"
	"github.com/prometheus/common/expfmt"
	"github.com/prometheus/common/model"
	"golang.org/x/sync/singleflight"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/cache"
)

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

// 仅在 Summary 失败时调用。每个会话和节点合并并发采集，失败也冷却一个轮询周期。
// 仅暂存解析出的网络计数，调用方仍按本次有权读取的 Pod 名和 UID 筛选。
func (s *SummaryReader) nodeNetworkFallback(ctx context.Context, node string) map[podRef]*podStats {
	key := s.scope + "/" + node
	result := cadvisorRequests.DoChan(key, func() (any, error) {
		if sample, ok := cadvisorSamples.Get(key); ok {
			return sample, nil
		}
		fetch, cancel := context.WithTimeout(context.WithoutCancel(ctx), cadvisorTimeout)
		defer cancel()
		var samples map[podRef]*podStats
		body, err := s.client.Get().Resource("nodes").Name(node).SubResource("proxy", "metrics", "cadvisor").
			SetHeader("Accept", "text/plain; version=0.0.4").MaxRetries(0).Stream(fetch)
		if err == nil {
			defer body.Close()
			samples, err = parseCadvisorNetwork(body)
		}
		cadvisorSamples.Add(key, samples, cadvisorInterval)
		return samples, err
	})
	select {
	case <-ctx.Done():
		return nil
	case r := <-result:
		if r.Err != nil {
			return nil
		}
		return r.Val.(map[podRef]*podStats)
	}
}

// Kubelet 指标响应可能有数十 MiB。只将目标序列交给 Prometheus 解析器，超限或中途断开就丢弃。
func parseNodeMetrics(body io.Reader, kind string, names ...string) (map[string]*dto.MetricFamily, error) {
	stream := &io.LimitedReader{R: body, N: (50 << 20) + 1}
	scanner := bufio.NewScanner(stream)
	scanner.Buffer(make([]byte, 64<<10), 1<<20)
	var filtered bytes.Buffer
	for _, name := range names {
		filtered.WriteString("# TYPE " + name + " " + kind + "\n")
	}
	for scanner.Scan() {
		line := scanner.Bytes()
		for _, name := range names {
			if !bytes.HasPrefix(line, []byte(name+"{")) {
				continue
			}
			if filtered.Len()+len(line) > 4<<20 {
				return nil, errors.New("节点指标超过大小限制")
			}
			filtered.Write(line)
			filtered.WriteByte('\n')
			break
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	if stream.N == 0 {
		return nil, errors.New("节点指标响应超过大小限制")
	}
	parser := expfmt.NewTextParser(model.LegacyValidation)
	return parser.TextToMetricFamilies(&filtered)
}

func networkPodUID(id string) types.UID {
	match := podCgroup.FindStringSubmatch(id)
	if match == nil {
		return ""
	}
	return types.UID(strings.ReplaceAll(match[1], "_", "-"))
}

func parseCadvisorNetwork(body io.Reader) (map[podRef]*podStats, error) {
	families, err := parseNodeMetrics(body, "counter", receiveMetric, transmitMetric)
	if err != nil {
		return nil, err
	}
	samples := map[podRef]*podStats{}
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
			ref := podRef{labels["namespace"], labels["pod"], uid}
			at := time.UnixMilli(point.GetTimestampMs())
			latest := samples[ref]
			if latest == nil || latest.Network.Time.Before(at) {
				latest = &podStats{Ref: ref, Network: networkSample{Time: at, Name: labels["interface"], sandboxID: labels["id"]}}
				samples[ref] = latest
			}
			if !latest.Network.Time.Equal(at) || latest.Network.sandboxID != labels["id"] {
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
