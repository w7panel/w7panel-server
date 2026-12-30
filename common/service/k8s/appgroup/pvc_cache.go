package appgroup

import (
	"context"
	"crypto/sha256"
	"fmt"
	"slices"
	"time"

	"golang.org/x/sync/singleflight"
	"k8s.io/apimachinery/pkg/util/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

type pvcSnapshot struct {
	disk  PVCUsage
	until time.Time
}

var (
	pvcSnapshots = cache.NewLRUExpireCache(128)
	pvcRefresh   singleflight.Group
)

// 每次请求都用当前凭据列出 PVC。缓存只保存汇总结果，按会话、权限和卷集合隔离。
func (claims pvcClaims) cacheKey(scope string) string {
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

// ReadPVCUsage 由概览定时触发。冷启动短暂等待，慢扫描转入后台；过期时先返回上次结果。
func (s *SummaryReader) ReadPVCUsage(ctx context.Context, reader client.Reader) (PVCUsage, error) {
	claims, err := listPVCClaims(ctx, reader)
	if err != nil {
		return PVCUsage{}, err
	}
	if len(claims) == 0 || s.scope == "" {
		return s.collectPVCUsage(ctx, reader, claims, nil)
	}
	key := claims.cacheKey(s.scope)
	cached, found := pvcSnapshots.Get(key)
	if found && time.Now().Before(cached.(pvcSnapshot).until) {
		return cached.(pvcSnapshot).disk, nil
	}
	pending := pvcRefresh.DoChan(key, func() (any, error) {
		if latest, ok := pvcSnapshots.Get(key); ok && time.Now().Before(latest.(pvcSnapshot).until) {
			return latest.(pvcSnapshot).disk, nil
		}
		query, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
		defer cancel()
		start := time.Now()
		disk, err := s.collectPVCUsage(query, reader, claims, func(part PVCUsage) {
			if !found {
				part.Refreshing = true
				pvcSnapshots.Add(key, pvcSnapshot{part, start.Add(3 * time.Minute)}, 3*time.Minute)
			}
		})
		if err != nil {
			pvcSnapshots.Remove(key)
		} else {
			// 大目录冷扫描成本较高，避免概览长期开启时持续占用磁盘。
			ttl := time.Minute
			if time.Since(start) > 10*time.Second {
				ttl = 5 * time.Minute
			}
			pvcSnapshots.Add(key, pvcSnapshot{disk, time.Now().Add(ttl)}, ttl+3*time.Minute)
		}
		return disk, err
	})
	if found {
		disk := cached.(pvcSnapshot).disk
		disk.Refreshing = true
		return disk, nil
	}
	select {
	case r := <-pending:
		if r.Err != nil {
			return PVCUsage{}, r.Err
		}
		return r.Val.(PVCUsage), nil
	case <-ctx.Done():
		return PVCUsage{}, ctx.Err()
	case <-time.After(500 * time.Millisecond):
		if latest, ok := pvcSnapshots.Get(key); ok {
			return latest.(pvcSnapshot).disk, nil
		}
		disk := claims.capacity()
		disk.Refreshing = true
		return disk, nil
	}
}
