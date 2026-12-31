package appgroup

import (
	"context"
	"fmt"
	"time"

	"github.com/w7panel/w7panel/common/service/k8s/metrics/collector"
	api "github.com/w7panel/w7panel/k8s/pkg/apis/appgroup/v1alpha1"
	"golang.org/x/sync/singleflight"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/validation"
	metricsclient "k8s.io/metrics/pkg/client/clientset/versioned"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

type PodUsage func(context.Context, string) (map[string]corev1.ResourceList, error)

var metricRequests singleflight.Group

// NewPodUsageReader 只合并同一凭据和空间内尚未完成的请求，完成后不缓存指标。
func NewPodUsageReader(metrics metricsclient.Interface, scope string) PodUsage {
	return func(ctx context.Context, namespace string) (map[string]corev1.ResourceList, error) {
		key := scope + "/" + namespace
		sample := metricRequests.DoChan(key, func() (any, error) {
			// 某个页面离开后，其他等待同一请求的调用方仍能取得结果。
			fetch, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
			defer cancel()
			list, err := metrics.MetricsV1beta1().PodMetricses(namespace).List(fetch, metav1.ListOptions{})
			if err != nil {
				return nil, err
			}
			values := make(map[string]corev1.ResourceList, len(list.Items))
			for _, pod := range list.Items {
				usage := corev1.ResourceList{}
				for _, container := range pod.Containers {
					addResources(usage, container.Usage)
				}
				values[pod.Name] = usage
			}
			return values, nil
		})
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case result := <-sample:
			if result.Err != nil {
				return nil, result.Err
			}
			return result.Val.(map[string]corev1.ResourceList), nil
		}
	}
}

// 优先复用控制器已记录的工作负载 UID。旧版本或刚新建的应用可能只有运行条目，
// 这时才查询实际对象并重新核对归属，不能直接靠名称匹配 Pod。
func usageMembers(ctx context.Context, reader client.Reader, group *api.AppGroup) (workloadMembers, error) {
	members := workloadMembers{}
	if status := group.Status.Scheduling; status != nil {
		for _, item := range status.Items {
			switch item.Kind {
			case "Deployment", "StatefulSet", "DaemonSet", "Job":
				if item.UID != "" {
					members[workloadKey{item.Kind, item.Name}] = types.UID(item.UID)
				}
			}
		}
	}
	for _, item := range group.Status.Runtime.Items {
		key := workloadKey{item.Kind, item.Name}
		if item.Name == "" || members[key] != "" || (item.Namespace != "" && item.Namespace != group.Namespace) {
			continue
		}
		var obj client.Object
		switch item.Kind {
		case "Deployment":
			obj = &appsv1.Deployment{}
		case "StatefulSet":
			obj = &appsv1.StatefulSet{}
		case "DaemonSet":
			obj = &appsv1.DaemonSet{}
		default:
			continue
		}
		if err := reader.Get(ctx, client.ObjectKey{Namespace: group.Namespace, Name: item.Name}, obj); err != nil {
			if apierrors.IsNotFound(err) {
				continue
			}
			return nil, err
		}
		created := obj.GetCreationTimestamp()
		if obj.GetDeletionTimestamp() == nil && (item.CreationTimestamp.IsZero() || item.CreationTimestamp.Equal(&created)) &&
			SchedulingGroupName(group.Namespace, obj) == group.GroupName() {
			members[key] = obj.GetUID()
		}
	}
	return members, nil
}

// ReadUsage 仅聚合当前空间未进入删除流程的运行中 Pod，既不执行调度，也不向 AppGroup 写入。
func ReadUsage(ctx context.Context, reader client.Reader, namespace, name string, fallback PodUsage, summary *UsageReader) (corev1.ResourceList, error) {
	if len(validation.IsDNS1123Label(namespace)) != 0 || len(validation.IsDNS1123Subdomain(name)) != 0 {
		return nil, apierrors.NewBadRequest("应用组或空间名无效")
	}
	stored := &api.AppGroup{}
	if err := reader.Get(ctx, client.ObjectKey{Name: name}, stored); err != nil {
		return nil, err
	}
	if err := stored.CheckNamespace(namespace); err != nil || stored.DeletionTimestamp != nil {
		return nil, apierrors.NewNotFound(api.Resource("appgroups"), name)
	}
	group := stored.LogicalCopy()
	members, err := usageMembers(ctx, reader, group)
	if err != nil {
		return nil, err
	}
	pods, _, err := listGroupPods(ctx, reader, group, members)
	if err != nil {
		return nil, err
	}
	var selected []*corev1.Pod
	for i := range pods {
		if pod := &pods[i]; pod.Status.Phase == corev1.PodRunning && pod.DeletionTimestamp == nil {
			selected = append(selected, pod)
		}
	}
	total := corev1.ResourceList{}
	if len(selected) == 0 {
		return total, nil
	}
	var stats map[types.UID]*collector.PodStats
	var volumeNodes map[string]bool
	if summary != nil {
		var bandwidth corev1.ResourceList
		stats, volumeNodes, bandwidth = summary.read(ctx, selected)
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		addResources(total, bandwidth)
	}

	// 整个组最多回退一次。只补缺失的维度，避免重复累计或覆盖实测零值。
	var metrics map[string]corev1.ResourceList
	for _, pod := range selected {
		for _, name := range []corev1.ResourceName{corev1.ResourceCPU, corev1.ResourceMemory} {
			q, ok := stats[pod.UID].Compute(name)
			if !ok {
				if metrics == nil && fallback != nil {
					var err error
					metrics, err = fallback(ctx, namespace)
					if err != nil {
						return nil, err
					}
				}
				q, ok = metrics[pod.Name][name]
				if !ok {
					return nil, fmt.Errorf("Pod %s 缺少 %s 指标", pod.Name, name)
				}
			}
			sum := total[name]
			sum.Add(q)
			total[name] = sum
		}
	}
	if summary != nil {
		// 本地卷冷启动或缓存过期时，允许等到 du 完成。所有卷共享上限，留出响应时间。
		wait := 8 * time.Second
		if deadline, ok := ctx.Deadline(); ok {
			wait = min(wait, time.Until(deadline)-500*time.Millisecond)
		}
		diskCtx, cancel := context.WithTimeout(ctx, wait)
		defer cancel()
		addResources(total, systemDiskUsage(selected, stats, summary.volumeFallback(diskCtx, reader, volumeNodes)))
	}
	return total, nil
}
