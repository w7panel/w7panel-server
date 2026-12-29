package appgroup

import (
	"encoding/json"
	"io/fs"
	"math"
	"path"
	"sort"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/apimachinery/pkg/types"
)

const rootfsLayerAnnotation = "sysbox/rootfs-rw-layer"

const longhornActualSize corev1.ResourceName = "longhorn-actual-size"

type diskSample struct {
	key   corev1.ResourceName
	bytes uint64
}

type missingVolume func(pvcRef, *corev1.Pod, []string) diskSample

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

type systemVolume struct {
	pod    *corev1.Pod
	paths  map[string]bool
	sample volumeStats
}

// 同卷合并相同目录，父目录已经包含的子目录也只统计一次。
func (v *systemVolume) directories() []string {
	var dirs []string
outer:
	for dir := range v.paths {
		for parent := path.Dir(dir); parent != "."; parent = path.Dir(parent) {
			if v.paths[parent] {
				continue outer
			}
		}
		dirs = append(dirs, dir)
	}
	sort.Strings(dirs)
	return dirs
}

func validSystemPath(dir string) bool {
	return dir != "." && strings.TrimSpace(dir) != "" && len(dir) < 4096 && fs.ValidPath(dir) &&
		!strings.ContainsAny(dir, "\\\x00\r\n\t")
}

// Sysbox 系统层可以不在业务容器的 volumeMounts 中，按注解定位 Pod 声明的 PVC。
// 仅旧注解未提供 path 时允许用整卷读数。显式空值、非法路径都不能退回整卷。
func systemClaims(pod *corev1.Pod, raw string, stats *podStats, claims map[pvcRef]*systemVolume) bool {
	var layers []struct {
		VolumeName string          `json:"volumeName"`
		Path       json.RawMessage `json:"path"`
	}
	if json.Unmarshal([]byte(raw), &layers) != nil || layers == nil {
		return false
	}
	volumes := map[string]string{}
	for _, volume := range pod.Spec.Volumes {
		if claim := volume.PersistentVolumeClaim; claim != nil {
			volumes[volume.Name] = claim.ClaimName
		}
	}
	for _, layer := range layers {
		ref := pvcRef{Namespace: pod.Namespace, Name: volumes[layer.VolumeName]}
		if ref.Name == "" {
			return false
		}
		volume := claims[ref]
		if volume == nil {
			volume = &systemVolume{pod: pod, paths: map[string]bool{}}
			claims[ref] = volume
		}
		if layer.Path != nil {
			var dir string
			if json.Unmarshal(layer.Path, &dir) != nil || !validSystemPath(dir) {
				return false
			}
			// 优先选择声明目录的副本，稳定 CSI 挂载路径和缓存键。
			if len(volume.paths) == 0 || pod.UID < volume.pod.UID {
				volume.pod = pod
			}
			volume.paths[dir] = true
			continue
		}
		if stats == nil {
			continue
		}
		for _, v := range stats.Volumes {
			if v.Name != layer.VolumeName || v.UsedBytes == nil || (v.PVCRef != nil && *v.PVCRef != ref) {
				continue
			}
			best := volume.sample
			if best.UsedBytes == nil || v.Time.After(best.Time) || (v.Time.Equal(best.Time) && *v.UsedBytes > *best.UsedBytes) {
				volume.sample = v
			}
		}
	}
	return true
}

func systemDiskUsage(pods []*corev1.Pod, stats map[types.UID]*podStats, fallback missingVolume) corev1.ResourceList {
	claims := map[pvcRef]*systemVolume{}
	for _, pod := range pods {
		if raw, ok := pod.Annotations[rootfsLayerAnnotation]; ok && !systemClaims(pod, raw, stats[pod.UID], claims) {
			return nil
		}
	}
	var total uint64
	var key corev1.ResourceName
	complete := len(claims) > 0
	for claim, v := range claims {
		var sample diskSample
		if len(v.paths) == 0 && v.sample.UsedBytes != nil {
			sample = diskSample{corev1.ResourceEphemeralStorage, *v.sample.UsedBytes}
		} else if fallback != nil {
			sample = fallback(claim, v.pod, v.directories())
		}
		// 继续尝试其他缺测卷，让慢目录有机会建立缓存。不能混加文件系统和存储层读数。
		if sample.key == "" || (key != "" && sample.key != key) || sample.bytes > math.MaxInt64-total {
			complete = false
			continue
		}
		key = sample.key
		total += sample.bytes
	}
	if !complete {
		return nil
	}
	return corev1.ResourceList{key: *resource.NewQuantity(int64(total), resource.BinarySI)}
}
