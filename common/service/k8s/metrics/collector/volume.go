package collector

import (
	"context"
	"os"
	"path"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// MatchesClaim 核对文件系统卷的双向绑定，防止同名声明重建后复用旧卷读数。
func MatchesClaim(pv *corev1.PersistentVolume, claim *corev1.PersistentVolumeClaim) bool {
	if claim.UID == "" || claim.DeletionTimestamp != nil || claim.Status.Phase != corev1.ClaimBound ||
		claim.Spec.VolumeName != pv.Name || pv.UID == "" || pv.DeletionTimestamp != nil || pv.Status.Phase != corev1.VolumeBound ||
		(pv.Spec.VolumeMode != nil && *pv.Spec.VolumeMode != corev1.PersistentVolumeFilesystem) {
		return false
	}
	bound := pv.Spec.ClaimRef
	return bound != nil && bound.UID == claim.UID && bound.Name == claim.Name && bound.Namespace == claim.Namespace
}

// LocalNode 只接受唯一确定的节点名。
func LocalNode(pv *corev1.PersistentVolume) string {
	if pv.Spec.NodeAffinity == nil || pv.Spec.NodeAffinity.Required == nil {
		return ""
	}
	terms := pv.Spec.NodeAffinity.Required.NodeSelectorTerms
	if len(terms) != 1 {
		return ""
	}
	for _, expr := range terms[0].MatchExpressions {
		if expr.Key == corev1.LabelHostname && expr.Operator == corev1.NodeSelectorOpIn && len(expr.Values) == 1 {
			return expr.Values[0]
		}
	}
	return ""
}

// LocalDir 只接受 local-path 动态供应的标准卷根目录。
func LocalDir(pv *corev1.PersistentVolume, node string) string {
	if pv.Annotations["pv.kubernetes.io/provisioned-by"] != "rancher.io/local-path" || node == "" || LocalNode(pv) != node {
		return ""
	}
	var dir string
	switch {
	case pv.Spec.Local != nil:
		dir = pv.Spec.Local.Path
	case pv.Spec.HostPath != nil:
		dir = pv.Spec.HostPath.Path
	}
	ref := pv.Spec.ClaimRef
	if ref == nil || !path.IsAbs(dir) || path.Clean(dir) != dir ||
		path.Base(dir) != pv.Name+"_"+ref.Namespace+"_"+ref.Name {
		return ""
	}
	switch path.Dir(dir) {
	case "/var/lib/rancher/k3s/storage", "/opt/local-path-provisioner":
		return "/host" + dir
	}
	return ""
}

// LonghornSize 返回绑定卷的存储占用，可能包含快照。
func LonghornSize(pv *corev1.PersistentVolume, volume *unstructured.Unstructured) (uint64, bool) {
	if pv.Spec.CSI == nil || pv.Spec.CSI.Driver != "driver.longhorn.io" || pv.Spec.CSI.VolumeHandle == "" ||
		pv.Spec.ClaimRef == nil || volume.GetDeletionTimestamp() != nil || volume.GetName() != pv.Spec.CSI.VolumeHandle {
		return 0, false
	}
	status, _, _ := unstructured.NestedMap(volume.Object, "status", "kubernetesStatus")
	ref := pv.Spec.ClaimRef
	if status["pvName"] != pv.Name || status["pvcName"] != ref.Name || status["namespace"] != ref.Namespace ||
		(status["lastPVCRefAt"] != nil && status["lastPVCRefAt"] != "") {
		return 0, false
	}
	n, found, err := unstructured.NestedInt64(volume.Object, "status", "actualSize")
	if err != nil || !found || n < 0 {
		return 0, false
	}
	return uint64(n), true
}

type ExecFunc func(ctx context.Context, namespace, pod, container string, cmd []string) (stdout, stderr []byte, err error)

// FindVolumeAgent 按节点核对 Agent 的控制器、服务账号和宿主机根目录挂载。
func (s SummaryReader) FindVolumeAgent(ctx context.Context, reader client.Reader, node string, hostPID bool) (*corev1.Pod, string) {
	service := os.Getenv("SVC_NAME")
	account := os.Getenv("SERVICE_ACCOUNT_NAME")
	if s.AgentNamespace == "" || node == "" || service == "" || account == "" {
		return nil, ""
	}
	agents := &corev1.PodList{}
	name := service + "-agent"
	if err := reader.List(ctx, agents, client.InNamespace(s.AgentNamespace),
		client.MatchingLabels{"app": name, "w7.cc/daemonset": "w7"}); err != nil {
		return nil, ""
	}
	for i := range agents.Items {
		pod := &agents.Items[i]
		if hostPID && !pod.Spec.HostPID {
			continue
		}
		owner := metav1.GetControllerOfNoCopy(pod)
		if owner == nil || owner.Kind != "DaemonSet" || owner.Name != name || pod.Spec.ServiceAccountName != account ||
			pod.Spec.NodeName != node || pod.DeletionTimestamp != nil || pod.Status.Phase != corev1.PodRunning {
			continue
		}
		hasRoot := false
		for _, volume := range pod.Spec.Volumes {
			if volume.Name == "host-root" && volume.HostPath != nil && volume.HostPath.Path == "/" {
				hasRoot = true
				break
			}
		}
		if !hasRoot {
			continue
		}
		for _, container := range pod.Spec.Containers {
			for _, mount := range container.VolumeMounts {
				if mount.Name != "host-root" || mount.MountPath != "/host" || mount.SubPath != "" || mount.SubPathExpr != "" {
					continue
				}
				return pod, container.Name
			}
		}
	}
	return nil, ""
}
