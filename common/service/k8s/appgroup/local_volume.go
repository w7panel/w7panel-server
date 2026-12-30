package appgroup

import (
	"context"
	"crypto/sha256"
	_ "embed"
	"fmt"
	"math"
	"os"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/cache"
	"k8s.io/apimachinery/pkg/util/validation"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

type agentExec func(context.Context, string, string, string, []string) ([]byte, []byte, error)

func (s *SummaryReader) WithVolumeAgent(namespace string, exec agentExec) *SummaryReader {
	s.agentNamespace, s.execAgent = namespace, exec
	return s
}

var (
	localScans    singleflight.Group
	scanningNodes sync.Map
	localSamples  = cache.NewLRUExpireCache(1024)
)

func localVolumeNode(pv *corev1.PersistentVolume) string {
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

// 只接受 local-path 动态供应的标准卷根目录，子目录由 Agent 从根目录逐级打开。
func localVolumeDir(pv *corev1.PersistentVolume, node string) string {
	if pv.Annotations["pv.kubernetes.io/provisioned-by"] != "rancher.io/local-path" || node == "" || localVolumeNode(pv) != node {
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

// CSI 和 NFS 使用实际运行 Pod 的 kubelet 挂载，避免访问存储驱动的内部数据目录。
func systemVolumeRoot(pod *corev1.Pod, pv *corev1.PersistentVolume) string {
	if pv.Spec.CSI == nil && pv.Spec.NFS == nil {
		return localVolumeDir(pv, pod.Spec.NodeName)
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

func (s *SummaryReader) agentVolumeUsage(ctx context.Context, reader client.Reader, pod *corev1.Pod, pv *corev1.PersistentVolume, dirs []string) diskSample {
	if len(dirs) == 0 && (pv.Spec.CSI != nil || pv.Spec.NFS != nil) {
		return diskSample{}
	}
	node := pod.Spec.NodeName
	dir := systemVolumeRoot(pod, pv)
	if dir == "" || s.execAgent == nil || s.agentNamespace == "" || ctx.Err() != nil {
		return diskSample{}
	}
	key := s.scope + "/" + node + "/" + string(pv.UID) + "/" + string(pv.Spec.ClaimRef.UID)
	if len(dirs) > 0 {
		// 排序、去重后的目录集合参与并发合并与缓存隔离，不能命中同一 PVC 的整卷或其他应用。
		key += fmt.Sprintf("/%x", sha256.Sum256([]byte(dir+"\x00"+strings.Join(dirs, "\x00"))))
	}
	result := localScans.DoChan(key, func() (any, error) {
		if sample, ok := localSamples.Get(key); ok {
			return sample, nil
		}
		// 不同应用、会话也不能同时扫描同一节点。忙时等下一轮轮询。
		if _, busy := scanningNodes.LoadOrStore(node, true); busy {
			return diskSample{}, nil
		}
		defer scanningNodes.Delete(node)
		// 容许慢扫描在本次响应后完成，严格限制远端命令和本地等待时间。
		scan, cancel := context.WithTimeout(context.WithoutCancel(ctx), 9*time.Second)
		defer cancel()
		sample := s.scanVolume(scan, reader, node, dir, dirs)
		ttl := time.Minute
		if sample.key == "" {
			ttl = 10 * time.Second
		}
		localSamples.Add(key, sample, ttl)
		return sample, nil
	})
	select {
	case <-ctx.Done():
		return diskSample{}
	case r := <-result:
		return r.Val.(diskSample)
	}
}

//go:embed system_disk.pl
var systemDiskScript string

func (s *SummaryReader) scanVolume(ctx context.Context, reader client.Reader, node, dir string, dirs []string) diskSample {
	pod, container := s.volumeAgent(ctx, reader, node, strings.HasPrefix(dir, "/proc/1/root/"))
	if pod == nil {
		return diskSample{}
	}
	return s.measureVolume(ctx, pod, container, dir, dirs)
}

func (s *SummaryReader) volumeAgent(ctx context.Context, reader client.Reader, node string, hostPID bool) (*corev1.Pod, string) {
	service := os.Getenv("SVC_NAME")
	account := os.Getenv("SERVICE_ACCOUNT_NAME")
	if service == "" || account == "" {
		return nil, ""
	}
	agents := &corev1.PodList{}
	name := service + "-agent"
	if err := reader.List(ctx, agents, client.InNamespace(s.agentNamespace),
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

func (s *SummaryReader) measureVolume(ctx context.Context, pod *corev1.Pod, container, dir string, dirs []string) diskSample {
	// 路径仅作为独立参数传入，固定脚本禁止跟随符号链接，在已打开的目录上执行 du。
	cmd := []string{"timeout", "-k", "1", "7", "du", "-sx", "-B1", "--", dir}
	expected := dir
	if len(dirs) != 0 {
		cmd = append([]string{"timeout", "-k", "1", "7", "/usr/bin/perl", "-e", systemDiskScript, "--", dir}, dirs...)
		expected = "total"
	}
	out, _, err := s.execAgent(ctx, pod.Namespace, pod.Name, container, cmd)
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	if err != nil || len(lines) != len(dirs)+1 {
		return diskSample{}
	}
	value, reported, ok := strings.Cut(lines[len(lines)-1], "\t")
	n, parseErr := strconv.ParseUint(value, 10, 64)
	if ok && reported == expected && parseErr == nil && n <= math.MaxInt64 {
		return diskSample{ResourceRootfsDiskSize, n}
	}
	return diskSample{}
}
