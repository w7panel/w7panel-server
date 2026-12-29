package appgroup

import (
	"context"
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

// 只接受 local-path 动态供应的标准目录。路径取自已绑定的 PV，不使用 Sysbox 的子目录或请求参数。
func localVolumeDir(pv *corev1.PersistentVolume, node string) string {
	if pv.Annotations["pv.kubernetes.io/provisioned-by"] != "rancher.io/local-path" ||
		node == "" || pv.Spec.NodeAffinity == nil || pv.Spec.NodeAffinity.Required == nil {
		return ""
	}
	terms := pv.Spec.NodeAffinity.Required.NodeSelectorTerms
	if len(terms) != 1 {
		return ""
	}
	for _, expr := range terms[0].MatchExpressions {
		if expr.Key != corev1.LabelHostname || expr.Operator != corev1.NodeSelectorOpIn ||
			len(expr.Values) != 1 || expr.Values[0] != node {
			continue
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
	}
	return ""
}

func (s *SummaryReader) localVolumeUsage(ctx context.Context, reader client.Reader, node string, pv *corev1.PersistentVolume) diskSample {
	dir := localVolumeDir(pv, node)
	if dir == "" || s.execAgent == nil || s.agentNamespace == "" || ctx.Err() != nil {
		return diskSample{}
	}
	key := s.scope + "/" + node + "/" + string(pv.UID) + "/" + string(pv.Spec.ClaimRef.UID)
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
		sample := s.scanVolume(scan, reader, node, dir)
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

func (s *SummaryReader) scanVolume(ctx context.Context, reader client.Reader, node, dir string) diskSample {
	service := os.Getenv("SVC_NAME")
	account := os.Getenv("SERVICE_ACCOUNT_NAME")
	if service == "" || account == "" {
		return diskSample{}
	}
	agents := &corev1.PodList{}
	name := service + "-agent"
	if err := reader.List(ctx, agents, client.InNamespace(s.agentNamespace),
		client.MatchingLabels{"app": name, "w7.cc/daemonset": "w7"}); err != nil {
		return diskSample{}
	}
	for i := range agents.Items {
		pod := &agents.Items[i]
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
				// 复用调用者的 Kubernetes 凭据。固定参数直接执行，不经 shell，不跟随符号链接或跨文件系统。
				cmd := []string{"timeout", "-k", "1", "7", "du", "-sx", "-B1", "--", dir}
				out, _, err := s.execAgent(ctx, pod.Namespace, pod.Name, container.Name, cmd)
				value, reported, ok := strings.Cut(strings.TrimSpace(string(out)), "\t")
				n, parseErr := strconv.ParseUint(value, 10, 64)
				if err == nil && ok && reported == dir && parseErr == nil && n <= math.MaxInt64 {
					return diskSample{corev1.ResourceEphemeralStorage, n}
				}
				return diskSample{}
			}
		}
	}
	return diskSample{}
}
