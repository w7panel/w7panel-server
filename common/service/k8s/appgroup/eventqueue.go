package appgroup

import (
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"time"

	"github.com/w7panel/w7panel/k8s/pkg/apis/appgroup/v1alpha1"
	"golang.org/x/time/rate"
	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/tools/cache"
	"k8s.io/client-go/util/workqueue"
)

const maxRetries = 3

type EventQueue struct {
	queue  workqueue.TypedRateLimitingInterface[any]
	handle func(key interface{}) error
}

func EnhancedDefaultControllerRateLimiter() workqueue.TypedRateLimiter[any] {
	return workqueue.NewTypedMaxOfRateLimiter[any](
		workqueue.NewTypedItemExponentialFailureRateLimiter[any](5*time.Millisecond, 1000*time.Second),
		// 100 qps, 1000 bucket size
		&workqueue.TypedBucketRateLimiter[any]{Limiter: rate.NewLimiter(rate.Limit(100), 1000)},
	)
}

func NewDefaultEventQueue(handle func(key interface{}) error) *EventQueue {
	name := "groupcontroller"
	nameConfig := workqueue.TypedRateLimitingQueueConfig[any]{Name: name}
	queue := workqueue.NewTypedRateLimitingQueueWithConfig[any](EnhancedDefaultControllerRateLimiter(), nameConfig)
	return NewEventQueue(queue, handle)
}

func NewEventQueue(queue workqueue.TypedRateLimitingInterface[any], handle func(key interface{}) error) *EventQueue {
	return &EventQueue{
		queue:  queue,
		handle: handle,
	}
}

func (c *EventQueue) Run(workers int, stopCh <-chan struct{}) {
	defer utilruntime.HandleCrash()
	defer c.queue.ShutDown()

	slog.Error("Starting groupcontroller queue")
	defer slog.Error("Shut down groupcontroller queue")

	for i := 0; i < workers; i++ {
		go wait.Until(c.worker, time.Second, stopCh)
	}

	<-stopCh
}

func (c *EventQueue) worker() {
	for c.processNextWorkItem() {
	}
}

func (c *EventQueue) processNextWorkItem() bool {
	key, quit := c.queue.Get()

	if quit {
		return false
	}
	defer c.queue.Done(key)

	err := c.handle(key)
	c.handleErr(err, key)

	return true
}

func (c *EventQueue) handleErr(err error, key interface{}) {
	if err == nil {
		c.queue.Forget(key)
		return
	}

	var cleanupErr *appGroupCleanupRetryError
	if errors.As(err, &cleanupErr) || c.queue.NumRequeues(key) < maxRetries {
		c.queue.AddRateLimited(key)
		return
	}

	utilruntime.HandleError(err)
	c.queue.Forget(key)
}

func (c *EventQueue) OnAdd(obj interface{}, isInit bool) {
	c.OnEvent(obj, "add", isInit)
}

func (c *EventQueue) OnUpdate(old, obj interface{}) {
	if group, ok := obj.(*v1alpha1.AppGroup); ok && group.DeletionTimestamp == nil {
		if prev, ok := old.(*v1alpha1.AppGroup); ok && sameApplicationState(prev, group) {
			return
		}
	}
	c.onEvent(old, obj, "update", false)
}

// AppGroup 没有 status 子资源，调度状态更新也会递增 generation。
// 只调整浅拷贝上的字段，避免复制调度明细或修改 informer 缓存。
func sameApplicationState(before, after *v1alpha1.AppGroup) bool {
	a, b := *before, *after
	a.Status.Scheduling, b.Status.Scheduling = nil, nil
	a.ResourceVersion, a.Generation, a.ManagedFields = b.ResourceVersion, b.Generation, b.ManagedFields
	return reflect.DeepEqual(&a, &b)
}

func (c *EventQueue) OnDelete(obj interface{}) {
	if deleted, ok := obj.(cache.DeletedFinalStateUnknown); ok {
		// Extract the actual object from the DeletedFinalStateUnknown struct
		obj = deleted.Obj
	}
	c.OnEvent(obj, "delete", false)
}

func (c *EventQueue) Push(key string) {
	c.queue.Add(key)
}

func (c *EventQueue) OnEvent(obj interface{}, eventType string, isInit bool) {
	c.onEvent(nil, obj, eventType, isInit)
}

func (c *EventQueue) onEvent(old, obj interface{}, eventType string, isInit bool) {
	obj2 := obj.(runtime.Object)
	typeMeta := metav1.TypeMeta{
		Kind:       obj2.GetObjectKind().GroupVersionKind().Kind,
		APIVersion: obj2.GetObjectKind().GroupVersionKind().GroupVersion().String(),
	}
	switch v := obj.(type) {
	case *appsv1.Deployment:
		typeMeta = metav1.TypeMeta{
			Kind:       "Deployment",
			APIVersion: "apps/v1",
		}
		c.enqueueWorkload(old, typeMeta, v.ObjectMeta, eventType, isInit)
	case *appsv1.StatefulSet:
		typeMeta = metav1.TypeMeta{
			Kind:       "StatefulSet",
			APIVersion: "apps/v1",
		}
		c.enqueueWorkload(old, typeMeta, v.ObjectMeta, eventType, isInit)
	case *appsv1.DaemonSet:
		typeMeta = metav1.TypeMeta{
			Kind:       "DaemonSet",
			APIVersion: "apps/v1",
		}
		c.enqueueWorkload(old, typeMeta, v.ObjectMeta, eventType, isInit)
	case *batchv1.Job:
		typeMeta = metav1.TypeMeta{
			Kind:       "Job",
			APIVersion: "batch/v1",
		}
		c.enqueueWorkload(old, typeMeta, v.ObjectMeta, eventType, isInit)
	case *corev1.Secret:
		typeMeta = metav1.TypeMeta{
			Kind:       "Secret",
			APIVersion: "v1",
		}
		c.queue.Add(NewK8sResourceEvent(typeMeta, v.ObjectMeta, eventType, isInit).ToString())
	case *networkingv1.Ingress:
		typeMeta = metav1.TypeMeta{
			Kind:       "Ingress",
			APIVersion: "networking.k8s.io/v1",
		}
		c.queue.Add(NewK8sResourceEvent(typeMeta, v.ObjectMeta, eventType, isInit).ToString())
	case *v1alpha1.AppGroup:
		// 消费时读取最新对象，同一组的连续变更共用一个队列键。
		ns := v.Labels[v1alpha1.NamespaceLabel]
		meta := metav1.ObjectMeta{Name: v.GroupName(), Namespace: ns, UID: v.UID}
		if v.Namespace != "" {
			meta.Namespace = v.Namespace
		}
		typeMeta = metav1.TypeMeta{Kind: "AppGroup", APIVersion: "w7panel.com/v1alpha1"}
		c.AddEvent(NewK8sResourceEvent(typeMeta, meta, "update", isInit))
	case *corev1.Event:
		typeMeta = metav1.TypeMeta{
			Kind:       "Event",
			APIVersion: "v1",
		}
		c.queue.Add(NewK8sResourceEvent(typeMeta, v.ObjectMeta, eventType, isInit).ToString())
	default:
		return
	}
}

func (c *EventQueue) enqueueWorkload(old any, kind metav1.TypeMeta, meta metav1.ObjectMeta, eventType string, isInit bool) {
	// 消费时从 informer 读最新状态。保留 UID、归属和删除信息，让同一工作负载的状态更新合并排队。
	meta.ManagedFields = nil
	meta.ResourceVersion = ""
	event := NewK8sResourceEvent(kind, meta, eventType, isInit)
	// 副本状态更新不改变端口和 Service 配置，避免重复更新或删除 Service。
	if prev, ok := old.(metav1.Object); ok && kind.APIVersion == "apps/v1" {
		a := prev.GetAnnotations()
		event.SkipServiceSync = prev.GetUID() == meta.UID && prev.GetGeneration() == meta.Generation &&
			prev.GetLabels()[groupNameKey] == meta.Labels[groupNameKey] &&
			a["w7.cc.app/ports"] == meta.Annotations["w7.cc.app/ports"] &&
			a["w7.cc/create-headless-svc"] == meta.Annotations["w7.cc/create-headless-svc"] &&
			metav1.GetControllerOfNoCopy(prev) == nil
	}
	c.AddEvent(event)
}

func (c *EventQueue) AddEvent(event *K8sResourceEvent) {
	c.queue.Add(event.ToString())
}

func (c *EventQueue) AddAfter(event *K8sResourceEvent, duration time.Duration) {
	c.queue.AddAfter(event.ToString(), duration)
}

func ParseEvent(obj interface{}) (*K8sResourceEvent, error) {
	keystr, ok := obj.(string)
	if !ok {
		return nil, fmt.Errorf("key is not a string")
	}
	event, err := NewK8sResourceEventFromJson([]byte(keystr))
	return event, err
}

func ExtractMetadata(obj runtime.Object) (metav1.TypeMeta, metav1.ObjectMeta, error) {
	// 通过反射获取 TypeMeta
	typeMeta := metav1.TypeMeta{}
	if err := runtime.DefaultUnstructuredConverter.FromUnstructured(obj.(runtime.Unstructured).UnstructuredContent(), &typeMeta); err != nil {
		return metav1.TypeMeta{}, metav1.ObjectMeta{}, fmt.Errorf("failed to extract TypeMeta: %v", err)
	}

	// 通过反射获取 ObjectMeta
	objectMeta := metav1.ObjectMeta{}
	if err := runtime.DefaultUnstructuredConverter.FromUnstructured(obj.(runtime.Unstructured).UnstructuredContent(), &objectMeta); err != nil {
		return metav1.TypeMeta{}, metav1.ObjectMeta{}, fmt.Errorf("failed to extract ObjectMeta: %v", err)
	}

	return typeMeta, objectMeta, nil
}
