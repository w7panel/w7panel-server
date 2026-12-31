package appgroup

import (
	_ "embed"
	"path"
	"sync"

	"github.com/w7panel/w7panel/common/service/k8s/metrics/collector"
	"golang.org/x/sync/singleflight"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/util/cache"
	"k8s.io/apimachinery/pkg/util/validation"
)

var (
	localScans    singleflight.Group
	scanningNodes sync.Map
	localSamples  = cache.NewLRUExpireCache(1024)
)

// CSI 和 NFS 使用实际运行 Pod 的 kubelet 挂载，避免访问存储驱动的内部数据目录。
func systemVolumeRoot(pod *corev1.Pod, pv *corev1.PersistentVolume) string {
	if pv.Spec.CSI == nil && pv.Spec.NFS == nil {
		return collector.LocalDir(pv, pod.Spec.NodeName)
	}
	if len(validation.IsDNS1123Label(string(pod.UID))) != 0 || len(validation.IsDNS1123Subdomain(pv.Name)) != 0 {
		return ""
	}
	base := path.Join("/proc/1/root/var/lib/kubelet/pods", string(pod.UID), "volumes")
	if pv.Spec.CSI != nil {
		return path.Join(base, "kubernetes.io~csi", pv.Name, "mount")
	}
	return path.Join(base, "kubernetes.io~nfs", pv.Name)
}

//go:embed system_disk.pl
var systemDiskScript string
