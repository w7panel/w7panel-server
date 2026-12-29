package appgroup

import (
	"math"
	"sync"
	"time"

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

// Kubelet 的 network 已包含默认网卡计数，不能再累加 interfaces。
type networkSample struct {
	startTime time.Time
	Time      time.Time `json:"time"`
	Name      string    `json:"name"`
	Rx        *uint64   `json:"rxBytes"`
	Tx        *uint64   `json:"txBytes"`
}

type samplePair struct {
	previous, latest networkSample
}

func bandwidthUsage(scope string, pods []*corev1.Pod, stats map[types.UID]*podStats) corev1.ResourceList {
	var down, up float64
	complete := len(pods) > 0
	for _, pod := range pods {
		sample := stats[pod.UID]
		if pod.Spec.HostNetwork || sample == nil {
			complete = false
			continue
		}
		// 即使本次不能汇总，也为其余 Pod 建立下一次计算的基线。
		rx, tx, ok := sampleRate(scope+"/"+pod.Spec.NodeName+"/"+string(pod.UID), sample.Network)
		complete = complete && ok
		down += rx
		up += tx
	}
	if !complete || down >= math.MaxInt64 || up >= math.MaxInt64 {
		return nil
	}
	return corev1.ResourceList{
		"ingress-bandwidth": *resource.NewQuantity(int64(math.Round(down)), resource.DecimalSI),
		"egress-bandwidth":  *resource.NewQuantity(int64(math.Round(up)), resource.DecimalSI),
	}
}

func sampleRate(key string, current networkSample) (down, up float64, ok bool) {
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
		if !current.startTime.Equal(pair.latest.startTime) || current.Name != pair.latest.Name ||
			*current.Rx != *pair.latest.Rx || *current.Tx != *pair.latest.Tx {
			return 0, 0, false
		}
	} else {
		pair = samplePair{previous: pair.latest, latest: current}
		networkSamples.Add(key, pair, sampleLifetime)
	}
	prev := pair.previous
	elapsed := current.Time.Sub(prev.Time)
	if prev.Time.IsZero() || elapsed > sampleLifetime || !current.startTime.Equal(prev.startTime) || current.Name != prev.Name ||
		*current.Rx < *prev.Rx || *current.Tx < *prev.Tx {
		return 0, 0, false
	}
	scale := 8 / elapsed.Seconds()
	return float64(*current.Rx-*prev.Rx) * scale, float64(*current.Tx-*prev.Tx) * scale, true
}
