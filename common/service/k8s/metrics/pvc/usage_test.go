package pvc

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/w7panel/w7panel/common/service/k8s/metrics/collector"
	v1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	coreclient "k8s.io/client-go/kubernetes/typed/core/v1"
	"k8s.io/client-go/rest"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
)

const localDir = "/var/lib/rancher/k3s/storage/pvc-id_team_default-volume"

func volumeFixture(t *testing.T) (*v1.PersistentVolumeClaim, *v1.PersistentVolume, *v1.Pod) {
	t.Helper()
	t.Setenv("SVC_NAME", "panel")
	t.Setenv("SERVICE_ACCOUNT_NAME", "panel")
	pvc := &v1.PersistentVolumeClaim{
		ObjectMeta: metav1.ObjectMeta{Namespace: "team", Name: "default-volume", UID: "id"},
		Spec:       v1.PersistentVolumeClaimSpec{VolumeName: "pvc-id"},
		Status:     v1.PersistentVolumeClaimStatus{Phase: v1.ClaimBound, Capacity: v1.ResourceList{v1.ResourceStorage: resource.MustParse("10Gi")}},
	}
	pv := &v1.PersistentVolume{
		ObjectMeta: metav1.ObjectMeta{Name: "pvc-id", UID: "pv-id", Annotations: map[string]string{"pv.kubernetes.io/provisioned-by": "rancher.io/local-path"}},
		Spec: v1.PersistentVolumeSpec{
			ClaimRef:               &v1.ObjectReference{Namespace: "team", Name: pvc.Name, UID: pvc.UID},
			PersistentVolumeSource: v1.PersistentVolumeSource{Local: &v1.LocalVolumeSource{Path: localDir}},
			NodeAffinity: &v1.VolumeNodeAffinity{Required: &v1.NodeSelector{NodeSelectorTerms: []v1.NodeSelectorTerm{
				{MatchExpressions: []v1.NodeSelectorRequirement{{Key: v1.LabelHostname, Operator: v1.NodeSelectorOpIn, Values: []string{"n1"}}}},
			}}},
		},
		Status: v1.PersistentVolumeStatus{Phase: v1.VolumeBound},
	}
	agent := &v1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "agent-1", Namespace: "panel", Labels: map[string]string{"app": "panel-agent", "w7.cc/daemonset": "w7"},
			OwnerReferences: []metav1.OwnerReference{{Name: "panel-agent", Kind: "DaemonSet", Controller: ptr.To(true)}}},
		Spec: v1.PodSpec{NodeName: "n1", ServiceAccountName: "panel",
			Volumes:    []v1.Volume{{Name: "host-root", VolumeSource: v1.VolumeSource{HostPath: &v1.HostPathVolumeSource{Path: "/"}}}},
			Containers: []v1.Container{{Name: "agent", VolumeMounts: []v1.VolumeMount{{Name: "host-root", MountPath: "/host"}}}}},
		Status: v1.PodStatus{Phase: v1.PodRunning},
	}
	return pvc, pv, agent
}

func mockSummary(t *testing.T, handler http.HandlerFunc) *Reader {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	kube, err := coreclient.NewForConfig(&rest.Config{Host: server.URL, QPS: -1})
	require.NoError(t, err)
	return &Reader{SummaryReader: collector.NewSummaryReader(kube.RESTClient(), t.Name()+server.URL, "panel", nil)}
}

func TestPVCUsageCoverage(t *testing.T) {
	pvc, _, _ := volumeFixture(t)
	second := pvc.DeepCopy()
	second.Name, second.UID = "detached", "id2"
	second.Spec.VolumeName = "other"
	node := &v1.Node{ObjectMeta: metav1.ObjectMeta{Name: "n1"}}
	var denied atomic.Bool
	s := mockSummary(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/nodes/n1/proxy/stats/summary" {
			t.Errorf("unexpected path %s", r.URL.Path)
		}
		if denied.Load() {
			http.Error(w, "denied", 403)
			return
		}
		fmt.Fprint(w, `{"pods":[{"podRef":{"namespace":"team","uid":"x"},"volume":[
			{"pvcRef":{"name":"default-volume","namespace":"team"},"usedBytes":0},
			{"pvcRef":{"name":"default-volume","namespace":"team"},"usedBytes":42},
			{"pvcRef":{"name":"detached","namespace":"team"},"capacityBytes":888},
			{"name":"host","usedBytes":777}]}]}`)
	})
	reader := fake.NewClientBuilder().WithObjects(node, pvc, second).Build()
	got, err := s.ReadUsage(t.Context(), reader)
	require.NoError(t, err)
	require.Equal(t, Usage{Total: ptr.To(int64(20 << 30)), MeasuredUsage: ptr.To(int64(42)), CoveredCapacity: ptr.To(int64(10 << 30)), ClaimCount: 2, MeasuredCount: 1}, got)

	denied.Store(true)
	s.Scope += "/denied"
	got, err = s.ReadUsage(t.Context(), reader)
	require.NoError(t, err)
	require.Equal(t, Usage{Total: ptr.To(int64(20 << 30)), ClaimCount: 2}, got)

	denied.Store(false)
	pvc.Status.Capacity = nil
	pvc.Spec.Resources.Requests = v1.ResourceList{v1.ResourceStorage: resource.MustParse("50Gi")}
	reader = fake.NewClientBuilder().WithObjects(node, pvc).Build()
	got, err = s.ReadUsage(t.Context(), reader)
	require.NoError(t, err)
	require.Equal(t, Usage{Usage: ptr.To(int64(42)), ClaimCount: 1, MeasuredCount: 1}, got)
	reader = fake.NewClientBuilder().WithObjects(node).Build()
	got, err = s.ReadUsage(t.Context(), reader)
	require.NoError(t, err)
	require.Equal(t, Usage{Total: ptr.To(int64(0)), Usage: ptr.To(int64(0))}, got)
}

func TestPVCUsageLocalPath(t *testing.T) {
	pvc, pv, agent := volumeFixture(t)
	pvc.Spec.StorageClassName = ptr.To("local-path")
	node := &v1.Node{ObjectMeta: metav1.ObjectMeta{Name: "n1"}}
	reader := fake.NewClientBuilder().WithObjects(node, pvc, pv, agent).Build()
	var scans atomic.Int32
	s := mockSummary(t, func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"pods":[]}`)
	})
	s.ExecAgent = func(ctx context.Context, ns, name, container string, cmd []string) ([]byte, []byte, error) {
		scans.Add(1)
		if len(cmd) != 9 || cmd[6] != batchLocalUsage || cmd[8] != "/host"+localDir {
			t.Errorf("unexpected scan %v", cmd)
		}
		return []byte("4294967296\t/host" + localDir + "\n"), nil, nil
	}
	for range 2 {
		got, err := s.ReadUsage(t.Context(), reader)
		require.NoError(t, err)
		require.Equal(t, Usage{Total: ptr.To(int64(10 << 30)), Usage: ptr.To(int64(4 << 30)), ClaimCount: 1, MeasuredCount: 1}, got)
	}
	s.Scope += "/fresh"
	pv.Spec.ClaimRef.UID = "previous"
	require.NoError(t, reader.Update(t.Context(), pv))
	got, err := s.ReadUsage(t.Context(), reader)
	require.NoError(t, err)
	require.Nil(t, got.Usage)
	require.EqualValues(t, 1, scans.Load())
}

func TestPVCUsageNodeFallback(t *testing.T) {
	pvc, _, _ := volumeFixture(t)
	node := &v1.Node{ObjectMeta: metav1.ObjectMeta{Name: "n1"}}
	reader := fake.NewClientBuilder().WithObjects(node, pvc).Build()
	s := mockSummary(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/nodes/n1/proxy/stats/summary":
			http.Error(w, "not available", 500)
		case "/api/v1/nodes/n1/proxy/metrics":
			fmt.Fprintln(w, `kubelet_volume_stats_used_bytes{namespace="team",persistentvolumeclaim="default-volume"} 0`)
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
		}
	})
	got, err := s.ReadUsage(t.Context(), reader)
	require.NoError(t, err)
	require.Equal(t, Usage{Total: ptr.To(int64(10 << 30)), Usage: ptr.To(int64(0)), ClaimCount: 1, MeasuredCount: 1}, got)
}

func TestPVCUsageEstimates(t *testing.T) {
	pvc, pv, _ := volumeFixture(t)
	pv.Spec.PersistentVolumeSource = v1.PersistentVolumeSource{CSI: &v1.CSIPersistentVolumeSource{Driver: "driver.longhorn.io", VolumeHandle: "handle"}}
	vol := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "longhorn.io/v1beta2", "kind": "Volume",
		"metadata": map[string]any{"namespace": "longhorn-system", "name": "handle"},
		"spec":     map[string]any{"numberOfReplicas": int64(3)},
		"status":   map[string]any{"actualSize": int64(3 << 30), "state": "detached", "kubernetesStatus": map[string]any{"namespace": "team", "pvcName": pvc.Name, "pvName": pv.Name}},
	}}
	node := &v1.Node{ObjectMeta: metav1.ObjectMeta{Name: "n1"}}
	s := mockSummary(t, func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"pods":[{"podRef":{"namespace":"team","uid":"p"},"volume":[{"pvcRef":{"name":"other","namespace":"team"},"usedBytes":42}]}]}`)
	})
	second := pvc.DeepCopy()
	second.Name, second.UID, second.Spec.VolumeName = "other", "id-2", "pv-2"
	reader := fake.NewClientBuilder().WithObjects(node, pvc, pv, vol, second).Build()
	result, err := s.ReadUsage(t.Context(), reader)
	require.NoError(t, err)
	require.Equal(t, Usage{Total: ptr.To(int64(20 << 30)), ClaimCount: 2, MeasuredCount: 1, MeasuredUsage: ptr.To(int64(42)), EstimatedCount: 1, EstimatedUsage: ptr.To(int64(3 << 30))}, result)
	require.NoError(t, unstructured.SetNestedField(vol.Object, "previous", "status", "kubernetesStatus", "lastPVCRefAt"))
	reader = fake.NewClientBuilder().WithObjects(node, pvc, pv, vol).Build()
	result, err = s.ReadUsage(t.Context(), reader)
	require.NoError(t, err)
	require.Zero(t, result.EstimatedCount)
	require.Nil(t, result.Usage)
	require.NoError(t, unstructured.SetNestedField(vol.Object, "", "status", "kubernetesStatus", "lastPVCRefAt"))
	require.NoError(t, unstructured.SetNestedField(vol.Object, int64(0), "status", "actualSize"))
	reader = fake.NewClientBuilder().WithObjects(node, pvc, pv, vol).Build()
	s.Scope += "/zero"
	result, err = s.ReadUsage(t.Context(), reader)
	require.NoError(t, err)
	require.Equal(t, 1, result.EstimatedCount)
	require.Equal(t, ptr.To(int64(0)), result.EstimatedUsage)
}

func TestPVCUsageParallelSources(t *testing.T) {
	local, pv, agent := volumeFixture(t)
	remote, csi := local.DeepCopy(), pv.DeepCopy()
	remote.Name, remote.UID, remote.Spec.VolumeName = "remote", "remote-id", "pv-remote"
	csi.Name, csi.UID = remote.Spec.VolumeName, "pv-remote-id"
	csi.Spec.ClaimRef.Name, csi.Spec.ClaimRef.UID = remote.Name, remote.UID
	csi.Spec.PersistentVolumeSource = v1.PersistentVolumeSource{CSI: &v1.CSIPersistentVolumeSource{Driver: "driver.longhorn.io", VolumeHandle: "handle"}}
	vol := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "longhorn.io/v1beta2", "kind": "Volume",
		"metadata": map[string]any{"namespace": "longhorn-system", "name": "handle"},
		"status":   map[string]any{"actualSize": int64(72), "kubernetesStatus": map[string]any{"namespace": "team", "pvcName": remote.Name, "pvName": csi.Name}},
	}}
	// 两个采集源互相等待对方开始，串行执行时会缺少其中一项。
	scanning, querying := make(chan struct{}), make(chan struct{})
	reader := fake.NewClientBuilder().WithObjects(local, pv, remote, csi, vol, agent, &v1.Node{ObjectMeta: metav1.ObjectMeta{Name: "n1"}}).
		WithInterceptorFuncs(interceptor.Funcs{List: func(ctx context.Context, c client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
			if _, ok := list.(*unstructured.UnstructuredList); ok {
				close(querying)
				select {
				case <-scanning:
				case <-ctx.Done():
					return ctx.Err()
				}
			}
			return c.List(ctx, list, opts...)
		}}).Build()
	s := mockSummary(t, func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, `{"pods":[]}`) })
	s.ExecAgent = func(ctx context.Context, _, _, _ string, cmd []string) ([]byte, []byte, error) {
		close(scanning)
		select {
		case <-querying:
			return []byte("42\t/host" + localDir + "\n"), nil, nil
		case <-ctx.Done():
			return nil, nil, ctx.Err()
		}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	got, err := s.ReadUsage(ctx, reader)
	require.NoError(t, err)
	require.Equal(t, Usage{Total: ptr.To(int64(20 << 30)), ClaimCount: 2, MeasuredCount: 1, MeasuredUsage: ptr.To(int64(42)), EstimatedCount: 1, EstimatedUsage: ptr.To(int64(72))}, got)
}

func TestPVCUsageBatchAndCache(t *testing.T) {
	first, volume, agent := volumeFixture(t)
	items := []client.Object{agent, &v1.Node{ObjectMeta: metav1.ObjectMeta{Name: "n1"}}}
	for i := 0; i < 65; i++ {
		pvc, pv := first.DeepCopy(), volume.DeepCopy()
		pvc.Name = fmt.Sprintf("data-%02d", i)
		pvc.UID = types.UID("id-" + pvc.Name)
		pv.Name = "pv-" + pvc.Name
		pv.UID = types.UID(pv.Name)
		pvc.Spec.VolumeName = pv.Name
		pvc.Spec.StorageClassName = ptr.To("local-path")
		pv.Spec.StorageClassName = "local-path"
		pv.Spec.ClaimRef.UID, pv.Spec.ClaimRef.Name = pvc.UID, pvc.Name
		pv.Spec.Local.Path = "/var/lib/rancher/k3s/storage/" + pv.Name + "_team_" + pvc.Name
		if i == 0 {
			delete(pv.Annotations, "pv.kubernetes.io/provisioned-by")
			pv.Spec.Local.Path = "/var/lib/rancher/k3s/storage/" + pvc.Name
			require.NotEmpty(t, localDirForClaim(pv, pvc, "n1"))
			require.Empty(t, localDirForClaim(pv, pvc, "other"))
			invalid := pv.DeepCopy()
			invalid.Spec.Local.Path = "/var/lib/rancher/k3s/storage/incorrect"
			require.Empty(t, localDirForClaim(invalid, pvc, "n1"))
			invalid.Spec.Local = nil
			invalid.Spec.HostPath = &v1.HostPathVolumeSource{Path: pv.Spec.Local.Path}
			require.Empty(t, localDirForClaim(invalid, pvc, "n1"))
		}
		items = append(items, pvc, pv)
	}
	reader := fake.NewClientBuilder().WithObjects(items...).Build()
	s := mockSummary(t, func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, `{"pods":[]}`) })
	var calls atomic.Int32
	resume := make(chan struct{})
	release := sync.OnceFunc(func() { close(resume) })
	t.Cleanup(release)
	s.ExecAgent = func(ctx context.Context, _, _, _ string, cmd []string) ([]byte, []byte, error) {
		n := calls.Add(1)
		if len(cmd) > 40 || cmd[6] != batchLocalUsage {
			return nil, nil, errors.New("invalid batch")
		}
		if n == 1 {
			select {
			case <-resume:
			case <-ctx.Done():
				return nil, nil, ctx.Err()
			}
		}
		if len(cmd[8:]) == 1 {
			return []byte("999\t/host/unknown\n"), nil, errors.New("timeout")
		}
		out := []byte{}
		for _, dir := range cmd[8:] {
			out = fmt.Appendf(out, "1024\t%s\n", dir)
		}
		return out, nil, nil
	}
	// 第一批阻塞时，其余两批仍能执行。接口超时只能给出容量，不能发布已完成批次的用量。
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	got, err := s.ReadUsage(ctx, reader)
	require.NoError(t, err)
	require.Equal(t, Usage{Total: ptr.To(int64(650 << 30)), ClaimCount: 65, Refreshing: true}, got)
	require.EqualValues(t, 3, calls.Load())
	release()
	for range 2 {
		got, err = s.ReadUsage(t.Context(), reader)
		require.NoError(t, err)
		require.Equal(t, Usage{Total: ptr.To(int64(650 << 30)), ClaimCount: 65, MeasuredCount: 64,
			CoveredCapacity: ptr.To(int64(640 << 30)), MeasuredUsage: ptr.To(int64(64 * 1024))}, got)
	}
	require.EqualValues(t, 3, calls.Load())
}

func TestPVCUsageWaitsForFinalResult(t *testing.T) {
	pvc, _, _ := volumeFixture(t)
	node := &v1.Node{ObjectMeta: metav1.ObjectMeta{Name: "n1"}}
	reader := fake.NewClientBuilder().WithObjects(node, pvc).Build()
	var calls atomic.Int32
	s := mockSummary(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		time.Sleep(600 * time.Millisecond) // 超过旧版等待窗口。
		fmt.Fprint(w, `{"pods":[{"podRef":{"namespace":"team","uid":"x"},"volume":[{"pvcRef":{"name":"default-volume","namespace":"team"},"usedBytes":42}]}]}`)
	})
	got, err := s.ReadUsage(t.Context(), reader)
	require.NoError(t, err)
	require.Equal(t, Usage{Total: ptr.To(int64(10 << 30)), Usage: ptr.To(int64(42)), ClaimCount: 1, MeasuredCount: 1}, got)

	claims := claimSet{collector.PVCRef{Namespace: pvc.Namespace, Name: pvc.Name}: pvc}
	old := got
	old.Usage = ptr.To(int64(21))
	snapshots.Add(claims.cacheKey(s.Scope), snapshot{old, time.Now().Add(-time.Second)}, time.Minute)
	ctx, cancel := context.WithTimeout(t.Context(), 400*time.Millisecond)
	defer cancel()
	stale, err := s.ReadUsage(ctx, reader)
	require.NoError(t, err)
	old.Stale, old.Refreshing = true, true
	require.Equal(t, old, stale)

	// 复用同一轮扫描，返回的完成结果不带旧值和采集中标记。
	latest, err := s.ReadUsage(t.Context(), reader)
	require.NoError(t, err)
	require.Equal(t, got, latest)
	require.EqualValues(t, 2, calls.Load())
}

func TestPVCUsageCacheIdentity(t *testing.T) {
	claim, _, _ := volumeFixture(t)
	claims := claimSet{collector.PVCRef{Namespace: claim.Namespace, Name: claim.Name}: claim}
	key := claims.cacheKey("one")
	require.NotEqual(t, key, claims.cacheKey("two"))
	old := claim.UID
	claim.UID = "new"
	require.NotEqual(t, key, claims.cacheKey("one"))
	claim.UID = old
	claim.Status.Capacity[v1.ResourceStorage] = resource.MustParse("20Gi")
	require.NotEqual(t, key, claims.cacheKey("one"))
}
