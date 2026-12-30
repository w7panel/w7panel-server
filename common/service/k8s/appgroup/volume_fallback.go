package appgroup

import (
	"context"
	"math"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/util/validation"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const volumeUsedMetric = "kubelet_volume_stats_used_bytes"

// 在读取挂载点或查询存储驱动之前核对双向绑定，避免同名 PVC 重建后访问旧卷。
func boundFilesystemVolume(ctx context.Context, reader client.Reader, claim *corev1.PersistentVolumeClaim) *corev1.PersistentVolume {
	if claim.UID == "" || claim.DeletionTimestamp != nil || claim.Status.Phase != corev1.ClaimBound || claim.Spec.VolumeName == "" {
		return nil
	}
	pv := &corev1.PersistentVolume{}
	if err := reader.Get(ctx, client.ObjectKey{Name: claim.Spec.VolumeName}, pv); err != nil || !matchesClaim(pv, claim) {
		return nil
	}
	return pv
}

func matchesClaim(pv *corev1.PersistentVolume, claim *corev1.PersistentVolumeClaim) bool {
	if claim.UID == "" || claim.Spec.VolumeName != pv.Name || pv.UID == "" || pv.DeletionTimestamp != nil || pv.Status.Phase != corev1.VolumeBound ||
		(pv.Spec.VolumeMode != nil && *pv.Spec.VolumeMode != corev1.PersistentVolumeFilesystem) {
		return false
	}
	bound := pv.Spec.ClaimRef
	return bound != nil && bound.UID == claim.UID && bound.Name == claim.Name && bound.Namespace == claim.Namespace
}

// 子目录必须核对卷绑定，即使 Summary 中有整卷读数。拒绝访问或限流时不继续采集该节点。
func (s *SummaryReader) volumeFallback(diskCtx context.Context, reader client.Reader, allowed map[string]bool) missingVolume {
	metrics := make(map[string]map[pvcRef]uint64)
	// PVC、PV 和 CSI 查询合计最多 2 秒，只有已校验的卷目录可以额外等待 Agent。
	lookupDeadline := time.Now().Add(2 * time.Second)
	return func(ref pvcRef, pod *corev1.Pod, dirs []string) diskSample {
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
			metrics[node] = s.volumeMetrics(ctx, node)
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

func (s *SummaryReader) volumeMetrics(ctx context.Context, node string) map[pvcRef]uint64 {
	query, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	body, err := s.client.Get().Resource("nodes").Name(node).SubResource("proxy", "metrics").
		SetHeader("Accept", "text/plain; version=0.0.4").MaxRetries(0).Stream(query)
	if err != nil {
		return nil
	}
	defer body.Close()
	families, err := parseNodeMetrics(body, "gauge", volumeUsedMetric)
	if err != nil {
		return nil
	}
	values := map[pvcRef]uint64{}
	for _, point := range families[volumeUsedMetric].GetMetric() {
		var ref pvcRef
		for _, pair := range point.Label {
			switch pair.GetName() {
			case "namespace":
				ref.Namespace = pair.GetValue()
			case "persistentvolumeclaim":
				ref.Name = pair.GetValue()
			}
		}
		n := point.Gauge.GetValue()
		if point.Gauge != nil && n >= 0 && n < math.MaxInt64 && math.Trunc(n) == n {
			values[ref] = uint64(n)
		}
	}
	return values
}

// 应用系统盘的配额进度只接受实测值，actualSize 单独返回给调用方。
func longhornVolumeUsage(ctx context.Context, reader client.Reader, pv *corev1.PersistentVolume) diskSample {
	handle := pv.Spec.CSI.VolumeHandle
	if len(validation.IsDNS1123Subdomain(handle)) != 0 {
		return diskSample{}
	}
	volume := &unstructured.Unstructured{}
	volume.SetAPIVersion("longhorn.io/v1beta2")
	volume.SetKind("Volume")
	if err := reader.Get(ctx, client.ObjectKey{Namespace: "longhorn-system", Name: handle}, volume); err != nil {
		return diskSample{}
	}
	return longhornSize(pv, volume)
}

func longhornSize(pv *corev1.PersistentVolume, volume *unstructured.Unstructured) diskSample {
	if volume.GetDeletionTimestamp() != nil || volume.GetName() != pv.Spec.CSI.VolumeHandle {
		return diskSample{}
	}
	status, _, _ := unstructured.NestedMap(volume.Object, "status", "kubernetesStatus")
	ref := pv.Spec.ClaimRef
	if status["pvName"] != pv.Name || status["pvcName"] != ref.Name || status["namespace"] != ref.Namespace ||
		(status["lastPVCRefAt"] != nil && status["lastPVCRefAt"] != "") {
		return diskSample{}
	}
	n, found, err := unstructured.NestedInt64(volume.Object, "status", "actualSize")
	if err != nil || !found || n < 0 {
		return diskSample{}
	}
	return diskSample{longhornActualSize, uint64(n)}
}
