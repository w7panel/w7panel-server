package appgroup

import (
	"context"

	"github.com/w7panel/w7panel/common/service/k8s/metrics/collector"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/util/validation"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// 在读取挂载点或查询存储驱动之前核对双向绑定，避免同名 PVC 重建后访问旧卷。
func boundFilesystemVolume(ctx context.Context, reader client.Reader, claim *corev1.PersistentVolumeClaim) *corev1.PersistentVolume {
	if claim.UID == "" || claim.DeletionTimestamp != nil || claim.Status.Phase != corev1.ClaimBound || claim.Spec.VolumeName == "" {
		return nil
	}
	pv := &corev1.PersistentVolume{}
	if err := reader.Get(ctx, client.ObjectKey{Name: claim.Spec.VolumeName}, pv); err != nil || !collector.MatchesClaim(pv, claim) {
		return nil
	}
	return pv
}

// 应用系统盘的配额进度只接受实测值，actualSize 单独返回给调用方。
func longhornVolumeUsage(ctx context.Context, reader client.Reader, pv *corev1.PersistentVolume) diskSample {
	handle := pv.Spec.CSI.VolumeHandle
	if len(validation.IsDNS1123Subdomain(handle)) != 0 {
		return diskSample{}
	}
	vol := &unstructured.Unstructured{}
	vol.SetAPIVersion("longhorn.io/v1beta2")
	vol.SetKind("Volume")
	if err := reader.Get(ctx, client.ObjectKey{Namespace: "longhorn-system", Name: handle}, vol); err != nil {
		return diskSample{}
	}
	n, ok := collector.LonghornSize(pv, vol)
	if !ok {
		return diskSample{}
	}
	return diskSample{longhornActualSize, n}
}
