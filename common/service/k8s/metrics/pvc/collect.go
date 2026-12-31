package pvc

import (
	"context"
	"maps"
	"math"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/w7panel/w7panel/common/service/k8s/metrics/collector"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/util/workqueue"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

type reading struct {
	bytes     uint64
	estimated bool
}

func (s *Reader) collect(ctx context.Context, reader client.Reader, claims claimSet) (Usage, error) {
	if len(claims) == 0 {
		return claims.summarize(nil)
	}

	samples, allowed := s.clusterStats(ctx, reader)
	missing := claimSet{}
	values := make(map[collector.PVCRef]reading, len(claims))
	for ref, claim := range claims {
		stat := samples[ref]
		if stat.UsedBytes == nil || (!stat.Time.IsZero() && stat.Time.Before(claim.CreationTimestamp.Time)) {
			if claim.Spec.VolumeName != "" && claim.UID != "" {
				missing[ref] = claim
			}
			continue
		}
		values[ref] = reading{bytes: *stat.UsedBytes}
	}
	// 只在合并各批次时加锁，所有采集任务结束后统一计算用量和对应容量。
	var mu sync.Mutex
	s.collectMissing(ctx, reader, missing, allowed, func(batch map[collector.PVCRef]reading) {
		mu.Lock()
		defer mu.Unlock()
		maps.Copy(values, batch)
	})
	return claims.summarize(values)
}

type volumeSamples map[collector.PVCRef]collector.VolumeStats

// 共享卷跨 Pod、节点只取最新的一条读数，时间相同时取较大值。
func (m volumeSamples) record(ref collector.PVCRef, sample collector.VolumeStats) {
	if sample.UsedBytes == nil || *sample.UsedBytes > math.MaxInt64 {
		return
	}
	old := m[ref]
	if old.UsedBytes == nil || sample.Time.After(old.Time) ||
		(sample.Time.Equal(old.Time) && *sample.UsedBytes > *old.UsedBytes) {
		m[ref] = sample
	}
}

func (s *Reader) nodeStats(ctx context.Context, node string) (volumeSamples, bool) {
	pods, err := s.ReadSummary(ctx, node)
	if apierrors.IsForbidden(err) || apierrors.IsUnauthorized(err) || apierrors.IsTooManyRequests(err) {
		return nil, false
	}
	values := volumeSamples{}
	if err != nil {
		for ref, n := range s.VolumeMetrics(ctx, node) {
			values.record(ref, collector.VolumeStats{UsedBytes: &n})
		}
		return values, true
	}
	for pod, stats := range pods {
		for _, v := range stats.Volumes {
			if v.PVCRef != nil && v.PVCRef.Namespace == pod.Namespace && v.PVCRef.Name != "" {
				values.record(*v.PVCRef, v)
			}
		}
	}
	return values, true
}

func (s *Reader) clusterStats(ctx context.Context, reader client.Reader) (volumeSamples, map[string]bool) {
	query, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	values, allowed := volumeSamples{}, map[string]bool{}
	var nodes corev1.NodeList
	if err := reader.List(query, &nodes); err != nil {
		return values, allowed
	}
	samples, ok := make([]volumeSamples, len(nodes.Items)), make([]bool, len(nodes.Items))
	workqueue.ParallelizeUntil(query, 6, len(nodes.Items), func(i int) {
		samples[i], ok[i] = s.nodeStats(query, nodes.Items[i].Name)
	})
	for i, node := range nodes.Items {
		if !ok[i] {
			continue
		}
		allowed[node.Name] = true
		for ref, sample := range samples[i] {
			values.record(ref, sample)
		}
	}
	return values, allowed
}

// 仅补齐缺测卷。批量读取绑定信息，不能按存储类名称推断 Longhorn 的卷句柄。
func (s *Reader) collectMissing(ctx context.Context, reader client.Reader, missing claimSet, allowed map[string]bool, add func(map[collector.PVCRef]reading)) {
	if len(missing) == 0 {
		return
	}
	local := map[string]map[string]collector.PVCRef{}
	longhorn := map[string]*corev1.PersistentVolume{}
	var next client.Continue
	for {
		var page corev1.PersistentVolumeList
		if err := reader.List(ctx, &page, client.Limit(500), next); err != nil {
			return
		}
		for i := range page.Items {
			pv := &page.Items[i]
			if pv.Spec.ClaimRef == nil {
				continue
			}
			ref := collector.PVCRef{Namespace: pv.Spec.ClaimRef.Namespace, Name: pv.Spec.ClaimRef.Name}
			claim := missing[ref]
			if claim == nil || !collector.MatchesClaim(pv, claim) {
				continue
			}
			if csi := pv.Spec.CSI; csi != nil {
				if csi.Driver == "driver.longhorn.io" && csi.VolumeHandle != "" {
					longhorn[csi.VolumeHandle] = pv
				}
				continue
			}
			node := collector.LocalNode(pv)
			if !allowed[node] || s.ExecAgent == nil || s.AgentNamespace == "" {
				continue
			}
			if dir := localDirForClaim(pv, claim, node); dir != "" {
				if local[node] == nil {
					local[node] = map[string]collector.PVCRef{}
				}
				local[node][dir] = ref
			}
		}
		if page.Continue == "" {
			break
		}
		next = client.Continue(page.Continue)
	}
	var wg sync.WaitGroup
	if len(longhorn) > 0 {
		wg.Go(func() {
			result := make(map[collector.PVCRef]reading)
			addLonghornSizes(ctx, reader, longhorn, result)
			add(result)
		})
	}

	nodes := make([]string, 0, len(local))
	for node := range local {
		nodes = append(nodes, node)
	}
	workqueue.ParallelizeUntil(ctx, 3, len(nodes), func(i int) {
		s.scanLocal(ctx, reader, nodes[i], local[nodes[i]], add)
	})
	wg.Wait()
}

// actualSize 是卷级存储占用，可能包括快照。不乘副本数，也不把增量 volume-head 当作完整文件系统。
func addLonghornSizes(ctx context.Context, reader client.Reader, volumes map[string]*corev1.PersistentVolume, result map[collector.PVCRef]reading) {
	query, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var next client.Continue
	for {
		page := &unstructured.UnstructuredList{}
		page.SetAPIVersion("longhorn.io/v1beta2")
		page.SetKind("VolumeList")
		if err := reader.List(query, page, client.InNamespace("longhorn-system"), client.Limit(500), next); err != nil {
			return
		}
		for i := range page.Items {
			v := &page.Items[i]
			pv := volumes[v.GetName()]
			if pv == nil {
				continue
			}
			if n, ok := collector.LonghornSize(pv, v); ok {
				result[collector.PVCRef{Namespace: pv.Spec.ClaimRef.Namespace, Name: pv.Spec.ClaimRef.Name}] = reading{bytes: n, estimated: true}
			}
		}
		if page.GetContinue() == "" {
			return
		}
		next = client.Continue(page.GetContinue())
	}
}

func localDirForClaim(pv *corev1.PersistentVolume, claim *corev1.PersistentVolumeClaim, node string) string {
	if dir := collector.LocalDir(pv, node); dir != "" {
		return dir
	}
	// 静态 Local PV 只允许标准存储根下与 PVC 完全同名的一级目录，不放宽 hostPath 规则。
	if pv.Spec.Local == nil || pv.Spec.StorageClassName != "local-path" || claim.Spec.StorageClassName == nil ||
		*claim.Spec.StorageClassName != "local-path" || node == "" || collector.LocalNode(pv) != node ||
		pv.Annotations["pv.kubernetes.io/provisioned-by"] != "" {
		return ""
	}
	dir := pv.Spec.Local.Path
	if path.Clean(dir) == dir && path.Base(dir) == claim.Name &&
		(path.Dir(dir) == "/var/lib/rancher/k3s/storage" || path.Dir(dir) == "/opt/local-path-provisioner") {
		return "/host" + dir
	}
	return ""
}

// 目录通过位置参数传入。进入后核对物理路径，拒绝符号链接；单卷失败不产生零读数。
const batchLocalUsage = `for dir do
  ( [ ! -L "$dir" ] && cd -P "$dir" && [ "$(pwd -P)" = "$dir" ] || exit 0
    row=$(du -sx -B1 -- .) || exit 0
    printf '%s\t%s\n' "${row%%[[:space:]]*}" "$dir" )
done`

// 概览任务按节点互斥，不能长时间占用应用详情短请求使用的扫描锁。
var scanningNodes sync.Map

func (s *Reader) scanLocal(ctx context.Context, reader client.Reader, node string, refs map[string]collector.PVCRef, add func(map[collector.PVCRef]reading)) {
	if _, busy := scanningNodes.LoadOrStore(node, true); busy {
		return
	}
	defer scanningNodes.Delete(node)
	pod, container := s.FindVolumeAgent(ctx, reader, node, false)
	if pod == nil {
		return
	}
	dirs := make([]string, 0, len(refs))
	for dir := range refs {
		dirs = append(dirs, dir)
	}
	slices.Sort(dirs)
	// 同一节点最多并行两批，每批至多 32 个目录，避免大量并发 du 抢占磁盘。
	batchSize := min(32, max(1, (len(dirs)+1)/2))
	batches := slices.Collect(slices.Chunk(dirs, batchSize))
	workqueue.ParallelizeUntil(ctx, 2, len(batches), func(i int) {
		batch := batches[i]
		cmd := []string{"timeout", "-k", "1", "60", "sh", "-c", batchLocalUsage, "pvc-usage"}
		query, cancel := context.WithTimeout(ctx, 62*time.Second)
		out, _, err := s.ExecAgent(query, pod.Namespace, pod.Name, container, append(cmd, batch...))
		cancel()
		if err != nil && len(out) == 0 {
			return
		}
		result := make(map[collector.PVCRef]reading, len(batch))
		for line := range strings.SplitSeq(string(out), "\n") {
			value, dir, ok := strings.Cut(line, "\t")
			if !ok || !slices.Contains(batch, dir) {
				continue
			}
			if n, err := strconv.ParseUint(value, 10, 64); err == nil && n <= math.MaxInt64 {
				result[refs[dir]] = reading{bytes: n}
			}
		}
		add(result)
	})
}
