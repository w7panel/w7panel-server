package appgroup

import (
	"context"
	"math"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/util/workqueue"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// 仅补齐缺测卷。批量读取绑定信息，不能按存储类名称推断 Longhorn 的卷句柄。
func (s *SummaryReader) missingPVCStats(ctx context.Context, reader client.Reader, missing pvcClaims, allowed map[string]bool, add func(map[pvcRef]diskSample)) {
	if len(missing) == 0 {
		return
	}
	local := map[string]map[string]pvcRef{}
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
			ref := pvcRef{pv.Spec.ClaimRef.Namespace, pv.Spec.ClaimRef.Name}
			claim := missing[ref]
			if claim == nil || !matchesClaim(pv, claim) {
				continue
			}
			if csi := pv.Spec.CSI; csi != nil {
				if csi.Driver == "driver.longhorn.io" && csi.VolumeHandle != "" {
					longhorn[csi.VolumeHandle] = pv
				}
				continue
			}
			node := localVolumeNode(pv)
			if !allowed[node] || s.execAgent == nil || s.agentNamespace == "" {
				continue
			}
			if dir := overviewLocalDir(pv, claim, node); dir != "" {
				if local[node] == nil {
					local[node] = map[string]pvcRef{}
				}
				local[node][dir] = ref
			}
		}
		if page.Continue == "" {
			break
		}
		next = client.Continue(page.Continue)
	}
	if len(longhorn) > 0 {
		result := make(map[pvcRef]diskSample)
		addLonghornSizes(ctx, reader, longhorn, result)
		add(result)
	}

	nodes := make([]string, 0, len(local))
	for node := range local {
		nodes = append(nodes, node)
	}
	workqueue.ParallelizeUntil(ctx, 3, len(nodes), func(i int) {
		s.scanLocalPVCs(ctx, reader, nodes[i], local[nodes[i]], add)
	})
}

// actualSize 是卷级存储占用，可能包括快照。不乘副本数，也不把增量 volume-head 当作完整文件系统。
func addLonghornSizes(ctx context.Context, reader client.Reader, volumes map[string]*corev1.PersistentVolume, result map[pvcRef]diskSample) {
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
			if sample := longhornSize(pv, v); sample.key == longhornActualSize {
				result[pvcRef{pv.Spec.ClaimRef.Namespace, pv.Spec.ClaimRef.Name}] = sample
			}
		}
		if page.GetContinue() == "" {
			return
		}
		next = client.Continue(page.GetContinue())
	}
}

func overviewLocalDir(pv *corev1.PersistentVolume, claim *corev1.PersistentVolumeClaim, node string) string {
	if dir := localVolumeDir(pv, node); dir != "" {
		return dir
	}
	// 静态 Local PV 只允许标准存储根下与 PVC 完全同名的一级目录，不放宽 hostPath 规则。
	if pv.Spec.Local == nil || pv.Spec.StorageClassName != "local-path" || claim.Spec.StorageClassName == nil ||
		*claim.Spec.StorageClassName != "local-path" || node == "" || localVolumeNode(pv) != node ||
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
var overviewScanningNodes sync.Map

func (s *SummaryReader) scanLocalPVCs(ctx context.Context, reader client.Reader, node string, refs map[string]pvcRef, add func(map[pvcRef]diskSample)) {
	if _, busy := overviewScanningNodes.LoadOrStore(node, true); busy {
		return
	}
	defer overviewScanningNodes.Delete(node)
	pod, container := s.volumeAgent(ctx, reader, node, false)
	if pod == nil {
		return
	}
	dirs := make([]string, 0, len(refs))
	for dir := range refs {
		dirs = append(dirs, dir)
	}
	slices.Sort(dirs)
	// 限制单次 exec 的参数数量和耗时，同一节点串行。
	for batch := range slices.Chunk(dirs, 32) {
		if ctx.Err() != nil {
			break
		}
		cmd := []string{"timeout", "-k", "1", "60", "sh", "-c", batchLocalUsage, "pvc-usage"}
		query, cancel := context.WithTimeout(ctx, 62*time.Second)
		out, _, err := s.execAgent(query, pod.Namespace, pod.Name, container, append(cmd, batch...))
		cancel()
		if err != nil && len(out) == 0 {
			continue
		}
		result := make(map[pvcRef]diskSample, len(batch))
		for line := range strings.SplitSeq(string(out), "\n") {
			value, dir, ok := strings.Cut(line, "\t")
			if !ok || !slices.Contains(batch, dir) {
				continue
			}
			if n, err := strconv.ParseUint(value, 10, 64); err == nil && n <= math.MaxInt64 {
				result[refs[dir]] = diskSample{ResourceRootfsDiskSize, n}
			}
		}
		add(result)
	}
}
