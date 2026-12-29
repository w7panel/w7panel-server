package appgroup

import (
	"context"
	"encoding/json"
	"math"
	"time"

	"golang.org/x/sync/singleflight"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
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
	client         rest.Interface
	scope          string
	agentNamespace string
	execAgent      agentExec
	queryBandwidth func(context.Context, string) ([]byte, error)
}

func NewSummaryReader(client rest.Interface, scope string) *SummaryReader {
	return &SummaryReader{client: client, scope: scope}
}

// Summary 仍负责 CPU、内存和卷。并行查询带宽，避免指标服务超时累加到节点查询上。
func (s *SummaryReader) read(ctx context.Context, pods []*corev1.Pod) (map[types.UID]*podStats, map[string]bool, corev1.ResourceList) {
	byNode := map[string][]podRef{}
	var nodes []string
	canMeasureNetwork := true
	for _, pod := range pods {
		node := pod.Spec.NodeName
		if node == "" || pod.UID == "" {
			canMeasureNetwork = false
			continue
		}
		if pod.Spec.HostNetwork {
			canMeasureNetwork = false
		}
		if byNode[node] == nil {
			nodes = append(nodes, node)
		}
		byNode[node] = append(byNode[node], podRef{pod.Namespace, pod.Name, pod.UID})
	}

	query, cancel := context.WithTimeout(ctx, summaryTimeout)
	var pending chan map[types.UID]networkRate
	if canMeasureNetwork && s.queryBandwidth != nil {
		pending = make(chan map[types.UID]networkRate, 1)
		go func() { pending <- s.metricsBandwidth(query, pods) }()
	}
	samples := make([]map[podRef]*podStats, len(nodes))
	failed := make([]bool, len(nodes))
	allowed := make([]bool, len(nodes))
	workqueue.ParallelizeUntil(query, 6, len(nodes), func(i int) {
		var err error
		samples[i], err = s.nodeSummary(query, nodes[i])
		// 成功但样本缺失、无权限和限流时不额外拉取 cAdvisor。
		failed[i] = err != nil
		allowed[i] = !apierrors.IsForbidden(err) && !apierrors.IsUnauthorized(err) && !apierrors.IsTooManyRequests(err)
	})
	var rates map[types.UID]networkRate
	if pending != nil {
		// 即使 Summary 用尽预算，也要保留已经成功返回的带宽。
		rates = <-pending
	}
	cancel()
	volumeNodes := make(map[string]bool, len(nodes))
	var retry []int
	for i, need := range failed {
		volumeNodes[nodes[i]] = allowed[i]
		if need && allowed[i] && canMeasureNetwork {
			for _, ref := range byNode[nodes[i]] {
				if _, ok := rates[ref.UID]; !ok {
					retry = append(retry, i)
					break
				}
			}
		}
	}
	if len(retry) > 0 && ctx.Err() == nil {
		fetch, stop := context.WithTimeout(ctx, cadvisorTimeout)
		workqueue.ParallelizeUntil(fetch, 3, len(retry), func(j int) {
			i := retry[j]
			samples[i] = s.nodeNetworkFallback(fetch, nodes[i])
		})
		stop()
	}
	selected := make(map[types.UID]*podStats, len(pods))
	for i, node := range nodes {
		for _, ref := range byNode[node] {
			selected[ref.UID] = samples[i][ref]
		}
	}
	return selected, volumeNodes, bandwidthUsage(s.scope, pods, selected, rates)
}

// 同一凭据和节点只合并进行中的请求。节点不可读时由调用方按需回退到 PodMetrics。
func (s *SummaryReader) nodeSummary(ctx context.Context, node string) (map[podRef]*podStats, error) {
	result := summaryRequests.DoChan(s.scope+"/"+node, func() (any, error) {
		fetch, cancel := context.WithTimeout(context.WithoutCancel(ctx), summaryTimeout)
		defer cancel()
		data, err := s.client.Get().Resource("nodes").Name(node).SubResource("proxy", "stats", "summary").MaxRetries(0).DoRaw(fetch)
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
		return nil, ctx.Err()
	case r := <-result:
		if r.Err != nil {
			return nil, r.Err
		}
		return r.Val.(map[podRef]*podStats), nil
	}
}
