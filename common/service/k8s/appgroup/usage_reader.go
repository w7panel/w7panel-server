package appgroup

import (
	"context"
	"crypto/sha256"
	"fmt"
	"math"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/w7panel/w7panel/common/service/k8s/metrics/collector"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/util/workqueue"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const summaryTimeout = collector.SummaryTimeout

// UsageReader 负责应用组所选 Pod 的资源统计和带宽回退。
type UsageReader struct {
	collector.SummaryReader
	queryBandwidth func(context.Context, string) ([]byte, error)
}

// WithBandwidthQuery 注入调用者有权访问的 VictoriaMetrics 即时查询。
func (s *UsageReader) WithBandwidthQuery(query func(context.Context, string) ([]byte, error)) *UsageReader {
	s.queryBandwidth = query
	return s
}

// Summary 仍负责 CPU、内存和卷。并行查询带宽，避免指标服务超时累加到节点查询上。
func (s *UsageReader) read(ctx context.Context, pods []*corev1.Pod) (map[types.UID]*collector.PodStats, map[string]bool, corev1.ResourceList) {
	byNode := map[string][]collector.PodRef{}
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
		byNode[node] = append(byNode[node], collector.PodRef{Namespace: pod.Namespace, Name: pod.Name, UID: pod.UID})
	}

	query, cancel := context.WithTimeout(ctx, summaryTimeout)
	var pending chan map[types.UID]networkRate
	if canMeasureNetwork && s.queryBandwidth != nil {
		pending = make(chan map[types.UID]networkRate, 1)
		go func() { pending <- s.metricsBandwidth(query, pods) }()
	}
	samples := make([]collector.Summary, len(nodes))
	failed := make([]bool, len(nodes))
	allowed := make([]bool, len(nodes))
	workqueue.ParallelizeUntil(query, 6, len(nodes), func(i int) {
		var err error
		samples[i], err = s.ReadSummary(query, nodes[i])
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
	selected := make(map[types.UID]*collector.PodStats, len(pods))
	for i, node := range nodes {
		for _, ref := range byNode[node] {
			selected[ref.UID] = samples[i][ref]
		}
	}
	return selected, volumeNodes, bandwidthUsage(s.Scope, pods, selected, rates)
}

// 即时查询范围向量会返回原始时间戳。query_range 的步长可能把同一个点重复多次。
func (s *UsageReader) metricsBandwidth(ctx context.Context, pods []*corev1.Pod) map[types.UID]networkRate {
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
		result := bandwidthRequests.DoChan(s.Scope+"/"+expr, func() (any, error) {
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

// 仅在 Summary 失败时调用。每个会话和节点合并并发采集，失败也冷却一个轮询周期。
// 仅暂存解析出的网络计数，调用方仍按本次有权读取的 Pod 名和 UID 筛选。
func (s *UsageReader) nodeNetworkFallback(ctx context.Context, node string) collector.Summary {
	key := s.Scope + "/" + node
	result := cadvisorRequests.DoChan(key, func() (any, error) {
		if sample, ok := cadvisorSamples.Get(key); ok {
			return sample, nil
		}
		fetch, cancel := context.WithTimeout(context.WithoutCancel(ctx), cadvisorTimeout)
		defer cancel()
		var samples collector.Summary
		body, err := s.Client.Get().Resource("nodes").Name(node).SubResource("proxy", "metrics", "cadvisor").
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
		return r.Val.(collector.Summary)
	}
}

// 子目录必须核对卷绑定，即使 Summary 中有整卷读数。拒绝访问或限流时不继续采集该节点。
func (s *UsageReader) volumeFallback(diskCtx context.Context, reader client.Reader, allowed map[string]bool) missingVolume {
	metrics := make(map[string]map[collector.PVCRef]uint64)
	// PVC、PV 和 CSI 查询合计最多 2 秒，只有已校验的卷目录可以额外等待 Agent。
	lookupDeadline := time.Now().Add(2 * time.Second)
	return func(ref collector.PVCRef, pod *corev1.Pod, dirs []string) diskSample {
		node := pod.Spec.NodeName
		ctx, cancel := context.WithDeadline(diskCtx, lookupDeadline)
		defer cancel()
		if !allowed[node] || ctx.Err() != nil {
			return diskSample{}
		}
		claim := &corev1.PersistentVolumeClaim{}
		if err := reader.Get(ctx, client.ObjectKey{Namespace: ref.Namespace, Name: ref.Name}, claim); err != nil {
			return diskSample{}
		}
		pv := boundFilesystemVolume(ctx, reader, claim)
		if pv == nil {
			return diskSample{}
		}
		if len(dirs) != 0 || pv.Spec.CSI == nil {
			cancel()
			start := time.Now()
			sample := s.agentVolumeUsage(diskCtx, reader, pod, pv, dirs)
			lookupDeadline = lookupDeadline.Add(time.Since(start))
			return sample
		}
		// CSI 卷可以独立上报文件系统统计。同一次查询每节点只读一次 /metrics。
		if _, seen := metrics[node]; !seen {
			metrics[node] = s.VolumeMetrics(ctx, node)
		}
		if n, ok := metrics[node][ref]; ok {
			return diskSample{ResourceRootfsDiskSize, n}
		}
		if pv.Spec.CSI.Driver == "driver.longhorn.io" {
			return longhornVolumeUsage(ctx, reader, pv)
		}
		return diskSample{}
	}
}

func (s *UsageReader) agentVolumeUsage(ctx context.Context, reader client.Reader, pod *corev1.Pod, pv *corev1.PersistentVolume, dirs []string) diskSample {
	if len(dirs) == 0 && (pv.Spec.CSI != nil || pv.Spec.NFS != nil) {
		return diskSample{}
	}
	node := pod.Spec.NodeName
	dir := systemVolumeRoot(pod, pv)
	if dir == "" || s.ExecAgent == nil || s.AgentNamespace == "" || ctx.Err() != nil {
		return diskSample{}
	}
	key := s.Scope + "/" + node + "/" + string(pv.UID) + "/" + string(pv.Spec.ClaimRef.UID)
	if len(dirs) > 0 {
		// 排序、去重后的目录集合参与并发合并与缓存隔离，不能命中同一 PVC 的整卷或其他应用。
		key += fmt.Sprintf("/%x", sha256.Sum256([]byte(dir+"\x00"+strings.Join(dirs, "\x00"))))
	}
	result := localScans.DoChan(key, func() (any, error) {
		if sample, ok := localSamples.Get(key); ok {
			return sample, nil
		}
		// 不同应用、会话也不能同时扫描同一节点。忙时等下一轮轮询。
		if _, busy := scanningNodes.LoadOrStore(node, true); busy {
			return diskSample{}, nil
		}
		defer scanningNodes.Delete(node)
		// 容许慢扫描在本次响应后完成，严格限制远端命令和本地等待时间。
		scan, cancel := context.WithTimeout(context.WithoutCancel(ctx), 9*time.Second)
		defer cancel()
		sample := s.scanVolume(scan, reader, node, dir, dirs)
		ttl := time.Minute
		if sample.key == "" {
			ttl = 10 * time.Second
		}
		localSamples.Add(key, sample, ttl)
		return sample, nil
	})
	select {
	case <-ctx.Done():
		return diskSample{}
	case r := <-result:
		return r.Val.(diskSample)
	}
}

func (s *UsageReader) scanVolume(ctx context.Context, reader client.Reader, node, dir string, dirs []string) diskSample {
	pod, container := s.FindVolumeAgent(ctx, reader, node, strings.HasPrefix(dir, "/proc/1/root/"))
	if pod == nil {
		return diskSample{}
	}
	return s.measureVolume(ctx, pod, container, dir, dirs)
}

func (s *UsageReader) measureVolume(ctx context.Context, pod *corev1.Pod, container, dir string, dirs []string) diskSample {
	// 路径仅作为独立参数传入，固定脚本禁止跟随符号链接，在已打开的目录上执行 du。
	cmd := []string{"timeout", "-k", "1", "7", "du", "-sx", "-B1", "--", dir}
	expected := dir
	if len(dirs) != 0 {
		cmd = append([]string{"timeout", "-k", "1", "7", "/usr/bin/perl", "-e", systemDiskScript, "--", dir}, dirs...)
		expected = "total"
	}
	out, _, err := s.ExecAgent(ctx, pod.Namespace, pod.Name, container, cmd)
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	if err != nil || len(lines) != len(dirs)+1 {
		return diskSample{}
	}
	value, reported, ok := strings.Cut(lines[len(lines)-1], "\t")
	n, parseErr := strconv.ParseUint(value, 10, 64)
	if ok && reported == expected && parseErr == nil && n <= math.MaxInt64 {
		return diskSample{ResourceRootfsDiskSize, n}
	}
	return diskSample{}
}
