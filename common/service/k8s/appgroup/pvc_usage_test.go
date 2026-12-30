package appgroup

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	v1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

func TestPVCUsageCoverage(t *testing.T) {
	_, pvc, _, _ := volumeFixture(t)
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
	_, reader, _ := quotaFixture(t, "cpu", "1", node, pvc, second)
	got, err := s.ReadPVCUsage(t.Context(), reader)
	require.NoError(t, err)
	require.Equal(t, PVCUsage{Total: ptr.To(int64(20 << 30)), MeasuredUsage: ptr.To(int64(42)), CoveredCapacity: ptr.To(int64(10 << 30)), ClaimCount: 2, MeasuredCount: 1}, got)

	denied.Store(true)
	s.scope += "/denied"
	got, err = s.ReadPVCUsage(t.Context(), reader)
	require.NoError(t, err)
	require.Equal(t, PVCUsage{Total: ptr.To(int64(20 << 30)), ClaimCount: 2}, got)

	denied.Store(false)
	pvc.Status.Capacity = nil
	pvc.Spec.Resources.Requests = v1.ResourceList{v1.ResourceStorage: resource.MustParse("50Gi")}
	_, reader, _ = quotaFixture(t, "cpu", "1", node, pvc)
	got, err = s.ReadPVCUsage(t.Context(), reader)
	require.NoError(t, err)
	require.Equal(t, PVCUsage{Usage: ptr.To(int64(42)), ClaimCount: 1, MeasuredCount: 1}, got)
	_, reader, _ = quotaFixture(t, "cpu", "1", node)
	got, err = s.ReadPVCUsage(t.Context(), reader)
	require.NoError(t, err)
	require.Equal(t, PVCUsage{Total: ptr.To(int64(0)), Usage: ptr.To(int64(0))}, got)
}

func TestPVCUsageLocalPath(t *testing.T) {
	_, pvc, pv, agent := volumeFixture(t)
	pvc.Spec.StorageClassName = ptr.To("local-path")
	node := &v1.Node{ObjectMeta: metav1.ObjectMeta{Name: "n1"}}
	_, reader, _ := quotaFixture(t, "cpu", "1", node, pvc, pv, agent)
	var scans atomic.Int32
	s := mockSummary(t, func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"pods":[]}`)
	})
	s.WithVolumeAgent("panel", func(ctx context.Context, ns, name, container string, cmd []string) ([]byte, []byte, error) {
		scans.Add(1)
		if len(cmd) != 9 || cmd[6] != batchLocalUsage || cmd[8] != "/host"+localDir {
			t.Errorf("unexpected scan %v", cmd)
		}
		return []byte("4294967296\t/host" + localDir + "\n"), nil, nil
	})
	for range 2 {
		got, err := s.ReadPVCUsage(t.Context(), reader)
		require.NoError(t, err)
		require.Equal(t, PVCUsage{Total: ptr.To(int64(10 << 30)), Usage: ptr.To(int64(4 << 30)), ClaimCount: 1, MeasuredCount: 1}, got)
	}
	s.scope += "/fresh"
	pv.Spec.ClaimRef.UID = "previous"
	require.NoError(t, reader.Update(t.Context(), pv))
	got, err := s.ReadPVCUsage(t.Context(), reader)
	require.NoError(t, err)
	require.Nil(t, got.Usage)
	require.EqualValues(t, 1, scans.Load())
}

func TestPVCUsageNodeFallback(t *testing.T) {
	_, pvc, _, _ := volumeFixture(t)
	node := &v1.Node{ObjectMeta: metav1.ObjectMeta{Name: "n1"}}
	_, reader, _ := quotaFixture(t, "cpu", "1", node, pvc)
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
	got, err := s.ReadPVCUsage(t.Context(), reader)
	require.NoError(t, err)
	require.Equal(t, PVCUsage{Total: ptr.To(int64(10 << 30)), Usage: ptr.To(int64(0)), ClaimCount: 1, MeasuredCount: 1}, got)
}

func TestPVCUsageEstimates(t *testing.T) {
	_, pvc, pv, _ := volumeFixture(t)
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
	_, reader, _ := quotaFixture(t, "cpu", "1", node, pvc, pv, vol, second)
	result, err := s.ReadPVCUsage(t.Context(), reader)
	require.NoError(t, err)
	require.Equal(t, PVCUsage{Total: ptr.To(int64(20 << 30)), ClaimCount: 2, MeasuredCount: 1, MeasuredUsage: ptr.To(int64(42)), EstimatedCount: 1, EstimatedUsage: ptr.To(int64(3 << 30))}, result)
	require.NoError(t, unstructured.SetNestedField(vol.Object, "previous", "status", "kubernetesStatus", "lastPVCRefAt"))
	_, reader, _ = quotaFixture(t, "cpu", "1", node, pvc, pv, vol)
	result, err = s.ReadPVCUsage(t.Context(), reader)
	require.NoError(t, err)
	require.Zero(t, result.EstimatedCount)
	require.Nil(t, result.Usage)
	require.NoError(t, unstructured.SetNestedField(vol.Object, "", "status", "kubernetesStatus", "lastPVCRefAt"))
	require.NoError(t, unstructured.SetNestedField(vol.Object, int64(0), "status", "actualSize"))
	_, reader, _ = quotaFixture(t, "cpu", "1", node, pvc, pv, vol)
	s.scope += "/zero"
	result, err = s.ReadPVCUsage(t.Context(), reader)
	require.NoError(t, err)
	require.Equal(t, 1, result.EstimatedCount)
	require.Equal(t, ptr.To(int64(0)), result.EstimatedUsage)
}

func TestPVCUsageBatchAndCache(t *testing.T) {
	_, first, volume, agent := volumeFixture(t)
	items := []client.Object{agent, &v1.Node{ObjectMeta: metav1.ObjectMeta{Name: "n1"}}}
	for i := 0; i < 33; i++ {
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
			require.NotEmpty(t, overviewLocalDir(pv, pvc, "n1"))
			require.Empty(t, overviewLocalDir(pv, pvc, "other"))
			invalid := pv.DeepCopy()
			invalid.Spec.Local.Path = "/var/lib/rancher/k3s/storage/incorrect"
			require.Empty(t, overviewLocalDir(invalid, pvc, "n1"))
			invalid.Spec.Local = nil
			invalid.Spec.HostPath = &v1.HostPathVolumeSource{Path: pv.Spec.Local.Path}
			require.Empty(t, overviewLocalDir(invalid, pvc, "n1"))
		}
		items = append(items, pvc, pv)
	}
	_, reader, _ := quotaFixture(t, "cpu", "1", items...)
	s := mockSummary(t, func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, `{"pods":[]}`) })
	var calls atomic.Int32
	resume := make(chan struct{})
	s.WithVolumeAgent("panel", func(ctx context.Context, _, _, _ string, cmd []string) ([]byte, []byte, error) {
		n := calls.Add(1)
		if len(cmd) > 40 || cmd[6] != batchLocalUsage {
			return nil, nil, errors.New("invalid batch")
		}
		if n == 2 {
			select {
			case <-resume:
			case <-ctx.Done():
				return nil, nil, ctx.Err()
			}
			return []byte("999\t/host/unknown\n"), nil, errors.New("timeout")
		}
		out := []byte{}
		for _, dir := range cmd[8:] {
			out = fmt.Appendf(out, "1024\t%s\n", dir)
		}
		return out, nil, nil
	})
	got, err := s.ReadPVCUsage(t.Context(), reader)
	close(resume)
	require.NoError(t, err)
	require.True(t, got.Refreshing)
	require.Equal(t, 32, got.MeasuredCount)
	require.Equal(t, ptr.To(int64(320<<30)), got.CoveredCapacity)
	require.Eventually(t, func() bool {
		got, err = s.ReadPVCUsage(t.Context(), reader)
		return err == nil && !got.Refreshing
	}, 2*time.Second, 10*time.Millisecond)
	require.Nil(t, got.Usage)
	require.Equal(t, ptr.To(int64(32*1024)), got.MeasuredUsage)
	require.EqualValues(t, 2, calls.Load())
}

func TestPVCUsageCacheIdentity(t *testing.T) {
	_, claim, _, _ := volumeFixture(t)
	claims := pvcClaims{pvcRef{claim.Namespace, claim.Name}: claim}
	key := claims.cacheKey("one")
	require.NotEqual(t, key, claims.cacheKey("two"))
	old := claim.UID
	claim.UID = "new"
	require.NotEqual(t, key, claims.cacheKey("one"))
	claim.UID = old
	claim.Status.Capacity[v1.ResourceStorage] = resource.MustParse("20Gi")
	require.NotEqual(t, key, claims.cacheKey("one"))
}
