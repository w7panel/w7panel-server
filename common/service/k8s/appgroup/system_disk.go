package appgroup

import (
	"encoding/json"
	"math"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/apimachinery/pkg/types"
)

const rootfsLayerAnnotation = "sysbox/rootfs-rw-layer"

type pvcRef struct {
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
}

type volumeStats struct {
	Name      string    `json:"name"`
	PVCRef    *pvcRef   `json:"pvcRef"`
	Time      time.Time `json:"time"`
	UsedBytes *uint64   `json:"usedBytes"`
}

// Sysbox 系统层可以不在容器的 volumeMounts 中，直接按注解查 Pod 声明的卷。
func systemClaims(pod *corev1.Pod, raw string) (map[string]pvcRef, bool) {
	var layers []struct {
		VolumeName string `json:"volumeName"`
	}
	if err := json.Unmarshal([]byte(raw), &layers); err != nil || layers == nil {
		return nil, false
	}
	volumes := map[string]string{}
	for _, volume := range pod.Spec.Volumes {
		if claim := volume.PersistentVolumeClaim; claim != nil {
			volumes[volume.Name] = claim.ClaimName
		}
	}
	claims := make(map[string]pvcRef, len(layers))
	for _, layer := range layers {
		name := volumes[layer.VolumeName]
		if name == "" {
			return nil, false
		}
		claims[layer.VolumeName] = pvcRef{Namespace: pod.Namespace, Name: name}
	}
	return claims, true
}

// Sysbox 的 path 可以是 PVC 子目录，但 Kubelet 只报告整卷统计。
// 按空间和 PVC 去重，同卷多个副本优先取最新值。缺少任一系统卷时不返回部分总量。
func systemDiskUsage(pods []*corev1.Pod, stats map[types.UID]*podStats) (resource.Quantity, bool) {
	claims := map[pvcRef]volumeStats{}
	for _, pod := range pods {
		raw, ok := pod.Annotations[rootfsLayerAnnotation]
		if !ok {
			continue
		}
		volumes, ok := systemClaims(pod, raw)
		if !ok {
			return resource.Quantity{}, false
		}
		for _, claim := range volumes {
			if _, exists := claims[claim]; !exists {
				claims[claim] = volumeStats{}
			}
		}
		sample := stats[pod.UID]
		if sample == nil {
			continue
		}
		for _, v := range sample.Volumes {
			claim, ok := volumes[v.Name]
			if !ok || v.UsedBytes == nil || (v.PVCRef != nil && *v.PVCRef != claim) {
				continue
			}
			best := claims[claim]
			if best.UsedBytes == nil || v.Time.After(best.Time) || (v.Time.Equal(best.Time) && *v.UsedBytes > *best.UsedBytes) {
				claims[claim] = v
			}
		}
	}
	var total uint64
	for _, v := range claims {
		if v.UsedBytes == nil || *v.UsedBytes > math.MaxInt64-total {
			return resource.Quantity{}, false
		}
		total += *v.UsedBytes
	}
	return *resource.NewQuantity(int64(total), resource.BinarySI), len(claims) > 0
}
