package appgroup

import (
	"context"
	"fmt"
	"math"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/client-go/util/workqueue"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// PVCUsage 仅返回集群汇总值。部分采集时单独给出已测小计，不能用它计算全局使用率。
type PVCUsage struct {
	Total           *int64 `json:"total"`
	Usage           *int64 `json:"usage"`
	MeasuredUsage   *int64 `json:"measuredUsage,omitempty"`
	ClaimCount      int    `json:"claimCount"`
	MeasuredCount   int    `json:"measuredCount"`
	EstimatedUsage  *int64 `json:"estimatedUsage,omitempty"`
	EstimatedCount  int    `json:"estimatedCount,omitempty"`
	CoveredCapacity *int64 `json:"coveredCapacity,omitempty"`
	Refreshing      bool   `json:"refreshing,omitempty"`
}

type pvcSamples map[pvcRef]volumeStats

// 共享卷跨 Pod、节点只取最新的一条读数，时间相同时取较大值。
func (m pvcSamples) record(ref pvcRef, sample volumeStats) {
	if sample.UsedBytes == nil || *sample.UsedBytes > math.MaxInt64 {
		return
	}
	old := m[ref]
	if old.UsedBytes == nil || sample.Time.After(old.Time) ||
		(sample.Time.Equal(old.Time) && *sample.UsedBytes > *old.UsedBytes) {
		m[ref] = sample
	}
}

func (s *SummaryReader) nodePVCStats(ctx context.Context, node string) (pvcSamples, bool) {
	pods, err := s.nodeSummary(ctx, node)
	if apierrors.IsForbidden(err) || apierrors.IsUnauthorized(err) || apierrors.IsTooManyRequests(err) {
		return nil, false
	}
	values := pvcSamples{}
	if err != nil {
		for ref, n := range s.volumeMetrics(ctx, node) {
			values.record(ref, volumeStats{UsedBytes: &n})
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

func (s *SummaryReader) clusterPVCStats(ctx context.Context, reader client.Reader) (pvcSamples, map[string]bool) {
	query, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	values, allowed := pvcSamples{}, map[string]bool{}
	var nodes corev1.NodeList
	if err := reader.List(query, &nodes); err != nil {
		return values, allowed
	}
	samples, ok := make([]pvcSamples, len(nodes.Items)), make([]bool, len(nodes.Items))
	workqueue.ParallelizeUntil(query, 6, len(nodes.Items), func(i int) {
		samples[i], ok[i] = s.nodePVCStats(query, nodes.Items[i].Name)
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

type pvcClaims map[pvcRef]*corev1.PersistentVolumeClaim

func listPVCClaims(ctx context.Context, reader client.Reader) (pvcClaims, error) {
	claims := pvcClaims{}
	var next client.Continue
	for {
		var page corev1.PersistentVolumeClaimList
		if err := reader.List(ctx, &page, client.Limit(500), next); err != nil {
			return nil, err
		}
		for i := range page.Items {
			claim := &page.Items[i]
			if claim.Status.Phase == corev1.ClaimBound && claim.DeletionTimestamp == nil {
				claims[pvcRef{claim.Namespace, claim.Name}] = claim
			}
		}
		if page.Continue == "" {
			break
		}
		next = client.Continue(page.Continue)
	}

	return claims, nil
}

func (claims pvcClaims) capacity() PVCUsage {
	var total int64
	result := PVCUsage{ClaimCount: len(claims), Total: &total}
	for _, claim := range claims {
		q := claim.Status.Capacity.Storage()
		if q.Sign() <= 0 || q.CmpInt64(math.MaxInt64-total) > 0 {
			result.Total = nil
			break
		}
		total += q.Value()
	}
	return result
}

func (s *SummaryReader) collectPVCUsage(ctx context.Context, reader client.Reader, claims pvcClaims, progress func(PVCUsage)) (PVCUsage, error) {
	if len(claims) == 0 {
		return claims.summarize(nil)
	}

	samples, allowed := s.clusterPVCStats(ctx, reader)
	missing := pvcClaims{}
	values := make(map[pvcRef]diskSample, len(claims))
	for ref, claim := range claims {
		sample := samples[ref]
		if sample.UsedBytes == nil || (!sample.Time.IsZero() && sample.Time.Before(claim.CreationTimestamp.Time)) {
			if claim.Spec.VolumeName != "" && claim.UID != "" {
				missing[ref] = claim
			}
			continue
		}
		values[ref] = diskSample{ResourceRootfsDiskSize, *sample.UsedBytes}
	}
	// 节点并行扫描时串行合并各批次，发布的快照不与下一批共享可写数据。
	var mu sync.Mutex
	var last time.Time
	add := func(batch map[pvcRef]diskSample) {
		mu.Lock()
		defer mu.Unlock()
		for ref, sample := range batch {
			values[ref] = sample
		}
		if progress != nil && len(values) > 0 && time.Since(last) >= time.Second {
			if disk, err := claims.summarize(values); err == nil {
				progress(disk)
				last = time.Now()
			}
		}
	}
	add(nil)
	s.missingPVCStats(ctx, reader, missing, allowed, add)
	return claims.summarize(values)
}

func (claims pvcClaims) summarize(values map[pvcRef]diskSample) (PVCUsage, error) {
	result := claims.capacity()
	var used, estimated, covered int64
	for ref, sample := range values {
		if sample.bytes > uint64(math.MaxInt64-used-estimated) {
			return PVCUsage{}, fmt.Errorf("PVC 用量合计超出范围")
		}
		if result.Total != nil {
			covered += claims[ref].Status.Capacity.Storage().Value()
		}
		if sample.key == longhornActualSize {
			result.EstimatedCount++
			estimated += int64(sample.bytes)
		} else {
			result.MeasuredCount++
			used += int64(sample.bytes)
		}
	}
	if result.MeasuredCount == result.ClaimCount {
		result.Usage = &used
	} else if result.MeasuredCount != 0 {
		result.MeasuredUsage = &used
	}
	if result.EstimatedCount != 0 {
		result.EstimatedUsage = &estimated
	}
	if covered > 0 && len(values) < len(claims) {
		result.CoveredCapacity = &covered
	}
	return result, nil
}
