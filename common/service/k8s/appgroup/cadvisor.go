package appgroup

import (
	"io"
	"math"
	"regexp"
	"strings"
	"time"

	"github.com/w7panel/w7panel/common/service/k8s/metrics/collector"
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
