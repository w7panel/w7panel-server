// Package pvc 统计集群所有空间已绑定卷的容量和用量。
package pvc

import (
	"context"
	"crypto/sha256"
	"fmt"
	"math"
	"slices"
	"time"

	"github.com/w7panel/w7panel/common/service/k8s/metrics/collector"
	"golang.org/x/sync/singleflight"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/util/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// Reader 将节点指标和补采结果按集群 PVC 去重汇总。
type Reader struct {
	collector.SummaryReader
}

// Usage 仅返回集群汇总值。部分采集时单独给出已测小计，不能用它计算全局使用率。
type Usage struct {
	Total           *int64 `json:"total"`
	Usage           *int64 `json:"usage"`
	MeasuredUsage   *int64 `json:"measuredUsage,omitempty"`
	ClaimCount      int    `json:"claimCount"`
	MeasuredCount   int    `json:"measuredCount"`
	EstimatedUsage  *int64 `json:"estimatedUsage,omitempty"`
	EstimatedCount  int    `json:"estimatedCount,omitempty"`
	CoveredCapacity *int64 `json:"coveredCapacity,omitempty"`
	Refreshing      bool   `json:"refreshing,omitempty"`
	Stale           bool   `json:"stale,omitempty"`
}

type snapshot struct {
	disk  Usage
	until time.Time
}

var (
	snapshots = cache.NewLRUExpireCache(128)
	scans     singleflight.Group
)

// ReadUsage 只缓存整轮采集结束后的结果。慢扫描在请求结束后继续，供下次手动查询复用。
func (s *Reader) ReadUsage(ctx context.Context, reader client.Reader) (Usage, error) {
	claims, err := listClaims(ctx, reader)
	if err != nil {
		return Usage{}, err
	}
	if len(claims) == 0 || s.Scope == "" {
		return s.collect(ctx, reader, claims)
	}
	key := claims.cacheKey(s.Scope)
	cached, found := snapshots.Get(key)
	if found && time.Now().Before(cached.(snapshot).until) {
		return cached.(snapshot).disk, nil
	}
	pending := scans.DoChan(key, func() (any, error) {
		if latest, ok := snapshots.Get(key); ok && time.Now().Before(latest.(snapshot).until) {
			return latest.(snapshot).disk, nil
		}
		query, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
		defer cancel()
		start := time.Now()
		disk, err := s.collect(query, reader, claims)
		if err != nil {
			snapshots.Remove(key)
		} else {
			// 大目录冷扫描成本较高，避免概览长期开启时持续占用磁盘。
			ttl := time.Minute
			if time.Since(start) > 10*time.Second {
				ttl = 5 * time.Minute
			}
			snapshots.Add(key, snapshot{disk, time.Now().Add(ttl)}, ttl+3*time.Minute)
		}
		return disk, err
	})
	// 在接口预算内尽量等到本轮结果，给响应序列化和传输留出时间。
	wait := 8 * time.Second
	if deadline, ok := ctx.Deadline(); ok {
		wait = min(wait, time.Until(deadline)-250*time.Millisecond)
	}
	select {
	case r := <-pending:
		if r.Err != nil {
			return Usage{}, r.Err
		}
		return r.Val.(Usage), nil
	case <-ctx.Done():
		return Usage{}, ctx.Err()
	case <-time.After(wait):
		var disk Usage
		if found {
			disk = cached.(snapshot).disk
			disk.Stale = true
		} else {
			disk = claims.capacity()
		}
		disk.Refreshing = true
		return disk, nil
	}
}

type claimSet map[collector.PVCRef]*corev1.PersistentVolumeClaim

func listClaims(ctx context.Context, reader client.Reader) (claimSet, error) {
	claims := claimSet{}
	var next client.Continue
	for {
		var page corev1.PersistentVolumeClaimList
		if err := reader.List(ctx, &page, client.Limit(500), next); err != nil {
			return nil, err
		}
		for i := range page.Items {
			claim := &page.Items[i]
			if claim.Status.Phase == corev1.ClaimBound && claim.DeletionTimestamp == nil {
				claims[collector.PVCRef{Namespace: claim.Namespace, Name: claim.Name}] = claim
			}
		}
		if page.Continue == "" {
			break
		}
		next = client.Continue(page.Continue)
	}

	return claims, nil
}

func (claims claimSet) capacity() Usage {
	var total int64
	result := Usage{ClaimCount: len(claims), Total: &total}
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

// 每次请求都用当前凭据列出 PVC。缓存只保存汇总结果，按会话、权限和卷集合隔离。
func (claims claimSet) cacheKey(scope string) string {
	items := make([]string, 0, len(claims))
	for ref, claim := range claims {
		items = append(items, fmt.Sprintf("%s/%s/%s/%s/%s", ref.Namespace, ref.Name, claim.UID, claim.Spec.VolumeName, claim.Status.Capacity.Storage().String()))
	}
	slices.Sort(items)
	h := sha256.New()
	for _, item := range items {
		fmt.Fprintln(h, item)
	}
	return fmt.Sprintf("%s/%x", scope, h.Sum(nil))
}

func (claims claimSet) summarize(values map[collector.PVCRef]reading) (Usage, error) {
	result := claims.capacity()
	var used, estimated, covered int64
	for ref, sample := range values {
		if sample.bytes > uint64(math.MaxInt64-used-estimated) {
			return Usage{}, fmt.Errorf("PVC 用量合计超出范围")
		}
		if result.Total != nil {
			covered += claims[ref].Status.Capacity.Storage().Value()
		}
		if sample.estimated {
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
