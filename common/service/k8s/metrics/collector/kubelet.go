// Package collector 为应用组和集群概览提供节点指标、卷绑定校验和 Agent 定位。
package collector

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"time"

	dto "github.com/prometheus/client_model/go"
	"github.com/prometheus/common/expfmt"
	"github.com/prometheus/common/model"
	"golang.org/x/sync/singleflight"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/rest"
)

const SummaryTimeout = 2 * time.Second

var summaryRequests singleflight.Group

// SummaryReader 使用调用者的凭据访问节点。Scope 按会话和生效权限隔离在途请求。
type SummaryReader struct {
	Client         rest.Interface
	Scope          string
	AgentNamespace string
	ExecAgent      ExecFunc
}

func NewSummaryReader(client rest.Interface, scope, agentNamespace string, exec ExecFunc) SummaryReader {
	return SummaryReader{Client: client, Scope: scope, AgentNamespace: agentNamespace, ExecAgent: exec}
}

type PodRef struct {
	Namespace string    `json:"namespace"`
	Name      string    `json:"name"`
	UID       types.UID `json:"uid"`
}

type Summary map[PodRef]*PodStats

// 只解码汇总用到的 Pod 级字段。指针区分未上报和实测为零。
type PodStats struct {
	Ref       PodRef        `json:"podRef"`
	StartTime time.Time     `json:"startTime"`
	Network   NetworkStats  `json:"network"`
	Volumes   []VolumeStats `json:"volume"`
	CPU       struct {
		UsageNanoCores *uint64 `json:"usageNanoCores"`
	} `json:"cpu"`
	Memory struct {
		WorkingSetBytes *uint64 `json:"workingSetBytes"`
	} `json:"memory"`
}

func (p *PodStats) Compute(name corev1.ResourceName) (resource.Quantity, bool) {
	if p == nil {
		return resource.Quantity{}, false
	}
	switch name {
	case corev1.ResourceCPU:
		if n := p.CPU.UsageNanoCores; n != nil && *n <= math.MaxInt64 {
			return *resource.NewScaledQuantity(int64(*n), resource.Nano), true
		}
	case corev1.ResourceMemory:
		if n := p.Memory.WorkingSetBytes; n != nil && *n <= math.MaxInt64 {
			return *resource.NewQuantity(int64(*n), resource.BinarySI), true
		}
	}
	return resource.Quantity{}, false
}

// Kubelet 的 network 已包含默认网卡计数，不能再累加 interfaces。
type NetworkStats struct {
	StartTime time.Time `json:"-"`
	SandboxID string    `json:"-"` // cAdvisor 的网络沙箱 cgroup，Summary 样本为空。
	Time      time.Time `json:"time"`
	Name      string    `json:"name"`
	Rx        *uint64   `json:"rxBytes"`
	Tx        *uint64   `json:"txBytes"`
}

type PVCRef struct {
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
}

type VolumeStats struct {
	Name      string    `json:"name"`
	PVCRef    *PVCRef   `json:"pvcRef"`
	Time      time.Time `json:"time"`
	UsedBytes *uint64   `json:"usedBytes"`
}

// ReadSummary 仅合并同一会话、权限和节点的在途请求。调用方只读共享样本。
func (s SummaryReader) ReadSummary(ctx context.Context, node string) (Summary, error) {
	result := summaryRequests.DoChan(s.Scope+"/"+node, func() (any, error) {
		fetch, cancel := context.WithTimeout(context.WithoutCancel(ctx), SummaryTimeout)
		defer cancel()
		data, err := s.Client.Get().Resource("nodes").Name(node).SubResource("proxy", "stats", "summary").MaxRetries(0).DoRaw(fetch)
		if err != nil {
			return nil, err
		}
		var summary struct {
			Pods []PodStats `json:"pods"`
		}
		if err := json.Unmarshal(data, &summary); err != nil {
			return nil, err
		}
		values := make(Summary, len(summary.Pods))
		for i := range summary.Pods {
			pod := &summary.Pods[i]
			pod.Network.StartTime = pod.StartTime
			values[pod.Ref] = pod
		}
		return values, nil
	})
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case r := <-result:
		if r.Err != nil {
			return nil, r.Err
		}
		return r.Val.(Summary), nil
	}
}

const volumeUsedMetric = "kubelet_volume_stats_used_bytes"

// ParseMetrics 只将目标序列交给 Prometheus 解析器，超限或中途断开就丢弃。
func ParseMetrics(body io.Reader, kind string, names ...string) (map[string]*dto.MetricFamily, error) {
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

// VolumeMetrics 按空间和 PVC 名读取节点上报的文件系统用量。
func (s SummaryReader) VolumeMetrics(ctx context.Context, node string) map[PVCRef]uint64 {
	query, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	body, err := s.Client.Get().Resource("nodes").Name(node).SubResource("proxy", "metrics").
		SetHeader("Accept", "text/plain; version=0.0.4").MaxRetries(0).Stream(query)
	if err != nil {
		return nil
	}
	defer body.Close()
	families, err := ParseMetrics(body, "gauge", volumeUsedMetric)
	if err != nil {
		return nil
	}
	values := map[PVCRef]uint64{}
	for _, point := range families[volumeUsedMetric].GetMetric() {
		var ref PVCRef
		for _, pair := range point.Label {
			switch pair.GetName() {
			case "namespace":
				ref.Namespace = pair.GetValue()
			case "persistentvolumeclaim":
				ref.Name = pair.GetValue()
			}
		}
		n := point.Gauge.GetValue()
		if point.Gauge != nil && n >= 0 && n < math.MaxInt64 && math.Trunc(n) == n {
			values[ref] = uint64(n)
		}
	}
	return values
}
