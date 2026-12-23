package appgroup

import (
	"errors"
	"strconv"
	"testing"

	"github.com/stretchr/testify/require"
	api "github.com/w7panel/w7panel/k8s/pkg/apis/appgroup/v1alpha1"
	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestEventQueueCleanupRetry(t *testing.T) {
	queue := NewDefaultEventQueue(nil)
	defer queue.queue.ShutDown()
	now := metav1.Now()
	key := NewK8sResourceEvent(
		metav1.TypeMeta{Kind: "AppGroup", APIVersion: "w7panel.com/v1alpha1"},
		metav1.ObjectMeta{Name: "demo", Namespace: "default", DeletionTimestamp: &now},
		"update", false,
	).ToString()

	// 即便事件带有删除时间，普通错误也只重试三次。
	err := errors.New("sync failed")
	for i := 1; i <= maxRetries; i++ {
		queue.handleErr(err, key)
		require.Equal(t, i, queue.queue.NumRequeues(key))
	}
	queue.handleErr(err, key)
	require.Zero(t, queue.queue.NumRequeues(key))

	for range maxRetries + 1 {
		queue.handleErr(newAppGroupCleanupRetryError(err), key)
	}
	require.Equal(t, maxRetries+1, queue.queue.NumRequeues(key))
	queue.handleErr(nil, key)
	require.Zero(t, queue.queue.NumRequeues(key))
}

func TestEventQueueOnUpdateOnlyQueuesCurrentResource(t *testing.T) {
	queue := NewDefaultEventQueue(nil)
	defer queue.queue.ShutDown()
	before := &networkingv1.Ingress{ObjectMeta: metav1.ObjectMeta{
		Name: "demo", Namespace: "default", Labels: map[string]string{"group": "old"},
	}}
	after := before.DeepCopy()
	after.Labels["group"] = "new"

	queue.OnUpdate(before, after)
	require.Equal(t, 1, queue.queue.Len())
	key, shutdown := queue.queue.Get()
	require.False(t, shutdown)
	defer queue.queue.Done(key)
	event, err := ParseEvent(key)
	require.NoError(t, err)
	require.Equal(t, "Ingress", event.Kind)
	require.Equal(t, "update", event.EventType)
	require.Equal(t, "new", event.Labels["group"])
}

func TestAppGroupQueueSkipsOnlySchedulingUpdates(t *testing.T) {
	queue := NewDefaultEventQueue(nil)
	defer queue.queue.ShutDown()
	before := (&api.AppGroup{ObjectMeta: metav1.ObjectMeta{Name: "demo", Namespace: "team", UID: "one"}}).ClusterCopy()
	for i := range 10 {
		next := before.DeepCopy()
		next.ResourceVersion = strconv.Itoa(i + 1)
		next.Generation++
		next.Status.Scheduling = &api.SchedulingStatus{Items: []api.AppGroupItem{{Kind: "Job", Name: "task", AdmittedReplicas: int32(i)}}}
		queue.OnUpdate(before, next)
		require.NotNil(t, next.Status.Scheduling)
		before = next
	}
	require.Zero(t, queue.queue.Len())
	for i := range 3 {
		next := before.DeepCopy()
		next.ResourceVersion = strconv.Itoa(i + 11)
		next.Status.Runtime.Ready = !before.Status.Runtime.Ready
		queue.OnUpdate(before, next)
		before = next
	}
	require.Equal(t, 1, queue.queue.Len())
	key, _ := queue.queue.Get()
	event, err := ParseEvent(key)
	require.NoError(t, err)
	require.Equal(t, "team", event.Namespace)
	require.Equal(t, "team.demo", event.Name)
	queue.queue.Done(key)
	now := metav1.Now()
	next := before.DeepCopy()
	next.DeletionTimestamp = &now
	queue.OnUpdate(before, next)
	require.Equal(t, 1, queue.queue.Len())
}
