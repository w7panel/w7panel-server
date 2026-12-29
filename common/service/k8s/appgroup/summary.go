package appgroup

import (
	"context"
	"encoding/json"
	"math"
	"time"

	"golang.org/x/sync/singleflight"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/util/workqueue"
)

const summaryTimeout = 2 * time.Second

var summaryRequests singleflight.Group

type podRef struct {
	Namespace string    `json:"namespace"`
	Name      string    `json:"name"`
	UID       types.UID `json:"uid"`
}

// 只解码汇总用到的 Pod 级字段。指针区分未上报和实测为零。
type podStats struct {
	Ref       podRef        `json:"podRef"`
	StartTime time.Time     `json:"startTime"`
	Network   networkSample `json:"network"`
	Volumes   []volumeStats `json:"volume"`
	CPU       struct {
		UsageNanoCores *uint64 `json:"usageNanoCores"`
	} `json:"cpu"`
	Memory struct {
		WorkingSetBytes *uint64 `json:"workingSetBytes"`
	} `json:"memory"`
}

func (p *podStats) compute(name corev1.ResourceName) (resource.Quantity, bool) {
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

// SummaryReader 使用调用者的 Kubernetes 凭据读取节点统计，scope 隔离并发请求和带宽样本。
type SummaryReader struct {
	client rest.Interface
	scope  string
}

func NewSummaryReader(client rest.Interface, scope string) *SummaryReader {
	return &SummaryReader{client: client, scope: scope}
}

// 每个节点只读取一次，只保留本次选中的 Pod，不能把同名旧副本的用量计入新副本。
func (s *SummaryReader) read(ctx context.Context, pods []*corev1.Pod) map[types.UID]*podStats {
	byNode := map[string][]podRef{}
	var nodes []string
	for _, pod := range pods {
		node := pod.Spec.NodeName
		if node == "" || pod.UID == "" {
			continue
		}
		if byNode[node] == nil {
			nodes = append(nodes, node)
		}
		byNode[node] = append(byNode[node], podRef{pod.Namespace, pod.Name, pod.UID})
	}

	ctx, cancel := context.WithTimeout(ctx, summaryTimeout)
	defer cancel()
	samples := make([]map[podRef]*podStats, len(nodes))
	workqueue.ParallelizeUntil(ctx, 6, len(nodes), func(i int) {
		samples[i] = s.nodeSummary(ctx, nodes[i])
	})
	selected := make(map[types.UID]*podStats, len(pods))
	for i, node := range nodes {
		for _, ref := range byNode[node] {
			selected[ref.UID] = samples[i][ref]
		}
	}
	return selected
}

// 同一凭据和节点只合并进行中的请求。节点不可读时由调用方按需回退到 PodMetrics。
func (s *SummaryReader) nodeSummary(ctx context.Context, node string) map[podRef]*podStats {
	result := summaryRequests.DoChan(s.scope+"/"+node, func() (any, error) {
		fetch, cancel := context.WithTimeout(context.WithoutCancel(ctx), summaryTimeout)
		defer cancel()
		data, err := s.client.Get().Resource("nodes").Name(node).SubResource("proxy", "stats", "summary").DoRaw(fetch)
		if err != nil {
			return nil, err
		}
		var summary struct {
			Pods []podStats `json:"pods"`
		}
		if err := json.Unmarshal(data, &summary); err != nil {
			return nil, err
		}
		values := make(map[podRef]*podStats, len(summary.Pods))
		for i := range summary.Pods {
			pod := &summary.Pods[i]
			pod.Network.startTime = pod.StartTime
			values[pod.Ref] = pod
		}
		return values, nil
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
