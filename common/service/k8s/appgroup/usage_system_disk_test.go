package appgroup

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/w7panel/w7panel/common/service/k8s/metrics/collector"
	v1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/cache"
	restfake "k8s.io/client-go/rest/fake"
	clocktesting "k8s.io/utils/clock/testing"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

func TestSystemDiskUsage(t *testing.T) {
	a := summaryPod("a", "node")
	attachClaim(a, "system", "claim")
	attachClaim(a, "other", "other")
	a.Annotations[rootfsSizeAnnotation] = "10Gi"
	a.Annotations[rootfsLayerAnnotation] = `[{"volumeName":"system"}]`
	valid := collector.VolumeStats{Name: "system", PVCRef: &collector.PVCRef{Namespace: "team", Name: "claim"}, UsedBytes: ptr.To(uint64(4096))}
	for _, tc := range []struct {
		name   string
		layer  string
		sample collector.VolumeStats
	}{
		{"no annotation", "", valid},
		{"bad JSON", "{", valid},
		{"empty list", "[]", valid},
		{"unresolved volume", `[{"volumeName":"unknown"}]`, valid},
		{"incomplete group", `[{"volumeName":"system"},{"volumeName":"other"}]`, valid},
		{"missing usedBytes", a.Annotations[rootfsLayerAnnotation], collector.VolumeStats{Name: "system", PVCRef: valid.PVCRef}},
		{"wrong name", a.Annotations[rootfsLayerAnnotation], collector.VolumeStats{Name: "other", PVCRef: valid.PVCRef, UsedBytes: valid.UsedBytes}},
		{"wrong claim", a.Annotations[rootfsLayerAnnotation], collector.VolumeStats{Name: "system", PVCRef: &collector.PVCRef{Namespace: "team", Name: "other"}, UsedBytes: valid.UsedBytes}},
		{"wrong namespace", a.Annotations[rootfsLayerAnnotation], collector.VolumeStats{Name: "system", PVCRef: &collector.PVCRef{Namespace: "other", Name: "claim"}, UsedBytes: valid.UsedBytes}},
		{"overflow", a.Annotations[rootfsLayerAnnotation], collector.VolumeStats{Name: "system", PVCRef: valid.PVCRef, UsedBytes: ptr.To(^uint64(0))}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pod := a.DeepCopy()
			if tc.layer == "" {
				delete(pod.Annotations, rootfsLayerAnnotation)
			} else {
				pod.Annotations[rootfsLayerAnnotation] = tc.layer
			}
			values := systemDiskUsage([]*v1.Pod{pod}, map[types.UID]*collector.PodStats{"a": {Volumes: []collector.VolumeStats{tc.sample}}}, nil)
			require.Empty(t, values)
		})
	}
	b := a.DeepCopy()
	b.Name, b.UID = "b", "b"
	values := systemDiskUsage([]*v1.Pod{a, b}, map[types.UID]*collector.PodStats{"a": {Volumes: []collector.VolumeStats{valid}}}, nil)
	q, ok := values[ResourceRootfsDiskSize]
	require.True(t, ok, "同一 PVC 只要一个副本上报即可")
	require.EqualValues(t, 4096, q.Value())

	// Kubelet 的 pvcRef 可选。已核对 Pod UID 和卷名时仍可从 PodSpec 定位声明。
	byName := collector.VolumeStats{Name: "system", UsedBytes: ptr.To(uint64(8192))}
	values = systemDiskUsage([]*v1.Pod{a, b}, map[types.UID]*collector.PodStats{
		"a": {Volumes: []collector.VolumeStats{byName}}, "b": {Volumes: []collector.VolumeStats{valid}},
	}, nil)
	q, ok = values[ResourceRootfsDiskSize]
	require.True(t, ok)
	require.EqualValues(t, 8192, q.Value(), "同卷同时间戳取较大用量")
}

func TestSystemDiskSubdirectories(t *testing.T) {
	a := summaryPod("a", "n1")
	attachClaim(a, "system", "shared")
	attachClaim(a, "alias", "shared")
	a.Annotations[rootfsLayerAnnotation] = `[{"volumeName":"system","path":"root/app/system"},{"volumeName":"alias","path":"root/app/system/cache"}]`
	b := a.DeepCopy()
	b.Name, b.UID = "b", "b"
	b.Annotations[rootfsLayerAnnotation] = `[{"volumeName":"system","path":"root/app/system"},{"volumeName":"alias","path":"root/app/system2"}]`
	legacy := a.DeepCopy()
	legacy.Name, legacy.UID = "legacy", "legacy"
	legacy.Annotations[rootfsLayerAnnotation] = `[{"volumeName":"system"}]`
	stats := map[types.UID]*collector.PodStats{}
	for _, pod := range []*v1.Pod{a, b, legacy} {
		stats[pod.UID] = &collector.PodStats{Volumes: []collector.VolumeStats{{Name: "system", UsedBytes: ptr.To(uint64(53 << 30))}}}
	}
	calls := 0
	read := func(ref collector.PVCRef, pod *v1.Pod, dirs []string) diskSample {
		calls++
		require.Equal(t, collector.PVCRef{Namespace: "team", Name: "shared"}, ref)
		require.Equal(t, a.UID, pod.UID)
		require.Equal(t, []string{"root/app/system", "root/app/system2"}, dirs)
		return diskSample{ResourceRootfsDiskSize, 1024}
	}
	values := systemDiskUsage([]*v1.Pod{legacy, b, a}, stats, read)
	require.EqualValues(t, 1024, values.Name(ResourceRootfsDiskSize, resource.BinarySI).Value())
	require.Equal(t, 1, calls)
	require.Empty(t, systemDiskUsage([]*v1.Pod{a}, stats, nil), "缺少目录统计时不能用整卷读数")
	for _, raw := range []string{`""`, `null`, `false`, `"."`, `".."`, `"/root"`, `"a/../b"`, `"a/./b"`, `"a//b"`, `"a/"`, `"a\\b"`, `"a\u0000b"`, `"a\nb"`} {
		a.Annotations[rootfsLayerAnnotation] = `[{"volumeName":"system","path":` + raw + `}]`
		require.Empty(t, systemDiskUsage([]*v1.Pod{a}, stats, read), raw)
	}
	require.Equal(t, 1, calls)
}

const localDir = "/var/lib/rancher/k3s/storage/pvc-id_team_default-volume"

func volumeFixture(t *testing.T) (*v1.Pod, *v1.PersistentVolumeClaim, *v1.PersistentVolume, *v1.Pod) {
	t.Helper()
	t.Setenv("SVC_NAME", "panel")
	t.Setenv("SERVICE_ACCOUNT_NAME", "panel")
	pod := summaryPod("app", "n1")
	pod.Annotations[rootfsLayerAnnotation] = `[{"volumeName":"system"}]`
	attachClaim(pod, "system", "default-volume")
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
	return pod, pvc, pv, agent
}

func TestReadUsageLocalVolume(t *testing.T) {
	clock := clocktesting.NewFakeClock(time.Now())
	previous := localSamples
	localSamples = cache.NewLRUExpireCacheWithClock(16, clock)
	t.Cleanup(func() { localSamples = previous })
	pod, pvc, pv, agent := volumeFixture(t)
	replica := pod.DeepCopy()
	replica.Name, replica.UID = "replica", "replica"
	group, reader, _ := quotaFixture(t, "cpu", "1", pod, replica, pvc, pv, agent)
	var scans, code atomic.Int32
	code.Store(500)
	s := mockSummary(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/nodes/n1/proxy/stats/summary":
			if code.Load() == 200 {
				fmt.Fprint(w, `{"pods":[{"podRef":{"namespace":"team","name":"app","uid":"app"},"volume":[{"name":"system","usedBytes":0}]}]}`)
				return
			}
			http.Error(w, "failed", int(code.Load()))
		case "/api/v1/nodes/n1/proxy/metrics/cadvisor":
			http.Error(w, "failed", 500)
		default:
			t.Errorf("unexpected request %s", r.URL.Path)
		}
	})
	s.ExecAgent = func(ctx context.Context, ns, name, container string, cmd []string) ([]byte, []byte, error) {
		if ns != "panel" || name != "agent-1" || container != "agent" ||
			fmt.Sprint(cmd) != "[timeout -k 1 7 du -sx -B1 -- /host"+localDir+"]" {
			t.Errorf("unexpected agent call %s/%s %s %q", ns, name, container, cmd)
		}
		if _, ok := ctx.Deadline(); !ok {
			t.Error("missing scan deadline")
		}
		count := scans.Add(1)
		if count == 2 {
			return []byte("1\t/host" + localDir + "\n"), nil, errors.New("denied")
		}
		return []byte("5242880\t/host" + localDir + "\n"), nil, nil
	}
	fallback := func(context.Context, string) (map[string]v1.ResourceList, error) {
		values := v1.ResourceList{"cpu": resource.MustParse("10m"), "memory": resource.MustParse("1Mi")}
		return map[string]v1.ResourceList{"app": values, "replica": values}, nil
	}
	query := func() v1.ResourceList {
		t.Helper()
		v, err := ReadUsage(t.Context(), reader, "team", group.Name, fallback, s)
		require.NoError(t, err)
		require.EqualValues(t, 20, v.Cpu().MilliValue())
		require.EqualValues(t, 2<<20, v.Memory().Value())
		return v
	}
	const disk = ResourceRootfsDiskSize
	used := func() string {
		t.Helper()
		v := query()
		require.Contains(t, v, disk)
		return v.Name(ResourceRootfsDiskSize, resource.BinarySI).String()
	}
	require.Equal(t, "5Mi", used())
	clock.Step(59 * time.Second)
	require.Equal(t, "5Mi", used())
	require.EqualValues(t, 1, scans.Load())
	code.Store(200)
	require.Equal(t, "0", used(), "Summary 零值优先于缓存")
	code.Store(403)
	require.NotContains(t, query(), disk, "鉴权失败不能使用旧读数")
	code.Store(500)
	clock.Step(2 * time.Second)
	require.NotContains(t, query(), disk, "失败不采纳部分输出或申请容量")
	require.NotContains(t, query(), disk)
	require.EqualValues(t, 2, scans.Load())
	clock.Step(11 * time.Second)
	require.Equal(t, "5Mi", used())
	s.Scope += "-other"
	require.Equal(t, "5Mi", used())
	require.EqualValues(t, 4, scans.Load())
	pv.Spec.ClaimRef.UID = "old-claim"
	require.NoError(t, reader.Update(t.Context(), pv))
	require.NotContains(t, query(), disk, "命中缓存前必须校验绑定")
}

func TestReadUsageSlowLocalVolume(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		pod, pvc, pv, agent := volumeFixture(t)
		group, reader, _ := quotaFixture(t, "cpu", "1", pod, pvc, pv, agent)
		s := newTestUsageReader(&restfake.RESTClient{Err: errors.New("node stats unavailable")}, t.Name())
		t.Cleanup(func() {
			localSamples.Remove(s.Scope + "/n1/pv-id/id")
			cadvisorSamples.Remove(s.Scope + "/n1")
		})
		const bytesPerScan int64 = 55359096 * 1024
		var scans atomic.Int32
		s.ExecAgent = func(ctx context.Context, _, _, _ string, cmd []string) ([]byte, []byte, error) {
			count := scans.Add(1)
			if count == 4 {
				<-ctx.Done()
				return nil, nil, ctx.Err()
			}
			time.Sleep(3 * time.Second)
			return fmt.Appendf(nil, "%d\t%s\n", int64(count)*bytesPerScan, cmd[len(cmd)-1]), nil, ctx.Err()
		}
		fallback := func(context.Context, string) (map[string]v1.ResourceList, error) {
			return map[string]v1.ResourceList{pod.Name: {"cpu": resource.MustParse("20m"), "memory": resource.MustParse("1Mi")}}, nil
		}
		read := func(timeout, wait time.Duration) v1.ResourceList {
			t.Helper()
			ctx, cancel := context.WithTimeout(t.Context(), timeout)
			defer cancel()
			start := time.Now()
			values, err := ReadUsage(ctx, reader, "team", group.Name, fallback, s)
			require.NoError(t, err)
			require.NoError(t, ctx.Err())
			require.EqualValues(t, 20, values.Cpu().MilliValue())
			require.EqualValues(t, 1<<20, values.Memory().Value())
			require.Equal(t, wait, time.Since(start))
			return values
		}
		const full = 10 * time.Second
		values := read(full, 3*time.Second)
		require.Equal(t, "55359096Ki", values.Name(ResourceRootfsDiskSize, resource.BinarySI).String())
		time.Sleep(10 * time.Second)
		require.Equal(t, values, read(full, 0))
		require.EqualValues(t, 1, scans.Load())
		time.Sleep(51 * time.Second)
		values = read(full, 3*time.Second)
		require.Equal(t, 2*bytesPerScan, values.Name(ResourceRootfsDiskSize, resource.BinarySI).Value(), "过期当次直接返回新读数")

		time.Sleep(61 * time.Second)
		require.NotContains(t, read(time.Second, 500*time.Millisecond), ResourceRootfsDiskSize)
		time.Sleep(3 * time.Second)
		values = read(full, 0)
		require.Equal(t, 3*bytesPerScan, values.Name(ResourceRootfsDiskSize, resource.BinarySI).Value(), "预算不足时复用后台完成的扫描")
		require.EqualValues(t, 3, scans.Load())

		time.Sleep(61 * time.Second)
		require.NotContains(t, read(full, 8*time.Second), ResourceRootfsDiskSize, "扫描卡住时应限时返回其余指标")
		time.Sleep(2 * time.Second)
		require.NotContains(t, read(full, 0), ResourceRootfsDiskSize)
		require.EqualValues(t, 4, scans.Load(), "扫描失败后按原规则冷却")
	})
}

func TestLocalVolumeGuard(t *testing.T) {
	_, pvc, pv, agent := volumeFixture(t)
	require.Equal(t, "/host"+localDir, collector.LocalDir(pv, "n1"))
	require.Empty(t, collector.LocalDir(pv, "n2"))
	for _, dir := range []string{"/", "/etc", "/var/lib/rancher/k3s/storage/other", "/unsafe/pvc-id_team_default-volume", "/var/lib/rancher/k3s/storage/../storage/pvc-id_team_default-volume"} {
		pv.Spec.Local.Path = dir
		require.Empty(t, collector.LocalDir(pv, "n1"))
	}
	pv.Spec.Local = nil
	pv.Spec.HostPath = &v1.HostPathVolumeSource{Path: localDir}
	require.Equal(t, "/host"+localDir, collector.LocalDir(pv, "n1"))
	agent.Spec.Volumes[0].HostPath.Path = "/tmp"
	_, reader, _ := quotaFixture(t, "cpu", "1", pvc, pv, agent)
	s := newTestUsageReader(nil, t.Name())
	s.ExecAgent = func(context.Context, string, string, string, []string) ([]byte, []byte, error) {
		t.Error("不允许通过未挂载宿主机根目录的 Pod 执行命令")
		return nil, nil, nil
	}
	require.Empty(t, s.scanVolume(t.Context(), reader, "n1", "/host"+localDir, nil))
	delete(pv.Annotations, "pv.kubernetes.io/provisioned-by")
	require.Empty(t, collector.LocalDir(pv, "n1"))
}

func TestLonghornVolumeFallback(t *testing.T) {
	pod, pvc, pv, _ := volumeFixture(t)
	pv.Spec.PersistentVolumeSource = v1.PersistentVolumeSource{CSI: &v1.CSIPersistentVolumeSource{Driver: "driver.longhorn.io", VolumeHandle: "volume-handle"}}
	vol := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "longhorn.io/v1beta2", "kind": "Volume",
		"metadata": map[string]any{"namespace": "longhorn-system", "name": "volume-handle"},
		"status":   map[string]any{"actualSize": int64(3 << 30), "kubernetesStatus": map[string]any{"namespace": "team", "pvcName": pvc.Name, "pvName": pv.Name}},
	}}
	group, reader, _ := quotaFixture(t, "cpu", "1", pvc, pv, pod, vol)
	var withMetrics atomic.Bool
	var calls atomic.Int32
	s := mockSummary(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/nodes/n1/proxy/stats/summary":
			fmt.Fprint(w, `{"pods":[{"podRef":{"namespace":"team","name":"app","uid":"app"},"cpu":{"usageNanoCores":1},"memory":{"workingSetBytes":1}}]}`)
		case "/api/v1/nodes/n1/proxy/metrics":
			calls.Add(1)
			fmt.Fprintln(w, `kubelet_volume_stats_used_bytes{namespace="other",persistentvolumeclaim="default-volume"} 900`)
			if withMetrics.Load() {
				fmt.Fprintln(w, `kubelet_volume_stats_used_bytes{persistentvolumeclaim="default-volume",namespace="team"} 2.097152e+06`)
			}
		default:
			t.Errorf("unexpected request %s", r.URL.Path)
		}
	})
	query := func() v1.ResourceList {
		t.Helper()
		values, err := ReadUsage(t.Context(), reader, "team", group.Name, nil, s)
		require.NoError(t, err)
		return values
	}
	withMetrics.Store(true)
	values := query()
	require.Equal(t, "2Mi", values.Name(ResourceRootfsDiskSize, resource.BinarySI).String())
	require.NotContains(t, values, longhornActualSize)
	withMetrics.Store(false)
	values = query()
	require.NotContains(t, values, ResourceRootfsDiskSize)
	size, ok := values[longhornActualSize]
	require.True(t, ok)
	require.Equal(t, "3Gi", size.String())
	require.EqualValues(t, 2, calls.Load())
	require.NoError(t, reader.Get(t.Context(), client.ObjectKeyFromObject(vol), vol))
	require.NoError(t, unstructured.SetNestedField(vol.Object, "old", "status", "kubernetesStatus", "lastPVCRefAt"))
	require.NoError(t, reader.Update(t.Context(), vol))
	require.NotContains(t, query(), longhornActualSize)
	attachClaim(pod, "second", "second")
	pod.Annotations[rootfsLayerAnnotation] = `[{"volumeName":"system"},{"volumeName":"second"}]`
	require.Empty(t, systemDiskUsage([]*v1.Pod{pod}, nil, func(claim collector.PVCRef, _ *v1.Pod, _ []string) diskSample {
		if claim.Name == "second" {
			return diskSample{longhornActualSize, 100}
		}
		return diskSample{ResourceRootfsDiskSize, 200}
	}), "不能混合不同口径")
}

func TestLocalVolumeSharedScan(t *testing.T) {
	pod, pvc, pv, agent := volumeFixture(t)
	_, reader, _ := quotaFixture(t, "cpu", "1", pvc, pv, agent)
	started, finish := make(chan struct{}), make(chan struct{})
	var calls atomic.Int32
	s := newTestUsageReader(nil, t.Name())
	s.ExecAgent = func(ctx context.Context, _, _, _ string, _ []string) ([]byte, []byte, error) {
		if calls.Add(1) == 1 {
			close(started)
		}
		select {
		case <-finish:
			return []byte("4096\t/host" + localDir + "\n"), nil, nil
		case <-ctx.Done():
			return nil, nil, ctx.Err()
		}
	}
	t.Cleanup(func() { localSamples.Remove(s.Scope + "/n1/pv-id/id") })
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan diskSample, 1)
	go func() { done <- s.agentVolumeUsage(ctx, reader, pod, pv, nil) }()
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("agent scan did not start")
	}
	cancel()
	require.Empty(t, <-done, "退出页面不必等待磁盘扫描")
	other := *s
	other.Scope += "-other"
	require.Empty(t, other.agentVolumeUsage(t.Context(), reader, pod, pv, nil), "同节点不能并发扫描其他会话")
	close(finish)
	for range 3 {
		require.Equal(t, diskSample{ResourceRootfsDiskSize, 4096}, s.agentVolumeUsage(t.Context(), reader, pod, pv, nil))
	}
	require.EqualValues(t, 1, calls.Load())
}

func TestReadUsageSystemSubdirectory(t *testing.T) {
	// 直接度量 PVC 中声明的目录，不进入容器的合并根目录，也不自行追加层名。
	const dir = "system-rootfs/app-id/desktop-kde/system/upper"
	for _, kind := range []string{"local-path", "longhorn", "nfs"} {
		t.Run(kind, func(t *testing.T) {
			pod, pvc, pv, agent := volumeFixture(t)
			agent.Spec.HostPID = true
			root := "/host" + localDir
			switch kind {
			case "longhorn":
				pv.Spec.PersistentVolumeSource = v1.PersistentVolumeSource{CSI: &v1.CSIPersistentVolumeSource{Driver: "driver.longhorn.io", VolumeHandle: "volume-handle"}}
				root = "/proc/1/root/var/lib/kubelet/pods/app/volumes/kubernetes.io~csi/pvc-id/mount"
			case "nfs":
				pv.Spec.PersistentVolumeSource = v1.PersistentVolumeSource{NFS: &v1.NFSVolumeSource{Server: "server", Path: "/mnt"}}
				root = "/proc/1/root/var/lib/kubelet/pods/app/volumes/kubernetes.io~nfs/pvc-id"
			}
			setPath := func(path string) {
				pod.Annotations[rootfsLayerAnnotation] = fmt.Sprintf(`[{"name":"desktop","volumeName":"system","path":%q,"persistentSpecialMounts":true}]`, path)
			}
			setPath(dir)
			group, reader, _ := quotaFixture(t, "cpu", "1", pod, pvc, pv, agent)
			s := mockSummary(t, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/api/v1/nodes/n1/proxy/stats/summary" {
					t.Errorf("不应再查整卷指标 %s", r.URL.Path)
				}
				fmt.Fprint(w, `{"pods":[{"podRef":{"namespace":"team","name":"app","uid":"app"},"volume":[{"name":"system","usedBytes":56687714304}],"cpu":{"usageNanoCores":1},"memory":{"workingSetBytes":1}}]}`)
			})
			var calls atomic.Int32
			s.ExecAgent = func(ctx context.Context, ns, name, container string, cmd []string) ([]byte, []byte, error) {
				calls.Add(1)
				if len(cmd) != 10 || cmd[4] != "/usr/bin/perl" || cmd[5] != "-e" || cmd[6] != systemDiskScript || cmd[7] != "--" || cmd[8] != root {
					t.Errorf("未使用固定脚本和绑定卷根目录 %s", root)
					return nil, nil, errors.New("invalid command")
				}
				switch cmd[9] {
				case dir:
					return []byte("2097152\t/proc/self/fd/4/.\n2097152\ttotal\n"), nil, nil
				case "other/system":
					return []byte("0\t/proc/self/fd/4/.\n0\ttotal\n"), nil, nil
				default:
					return nil, nil, errors.New("directory unavailable")
				}
			}
			query := func() v1.ResourceList {
				t.Helper()
				values, err := ReadUsage(t.Context(), reader, "team", group.Name, nil, s)
				require.NoError(t, err)
				require.Contains(t, values, v1.ResourceCPU)
				require.NotContains(t, values, v1.ResourceEphemeralStorage)
				require.NotContains(t, values, longhornActualSize)
				return values
			}
			values := query()
			require.Equal(t, "2Mi", values.Name(ResourceRootfsDiskSize, resource.BinarySI).String())
			require.Equal(t, values, query())
			require.EqualValues(t, 1, calls.Load())
			for _, path := range []string{"other/system", "missing", dir} {
				require.NoError(t, reader.Get(t.Context(), client.ObjectKeyFromObject(pod), pod))
				setPath(path)
				require.NoError(t, reader.Update(t.Context(), pod))
				values = query()
				switch path {
				case "other/system":
					require.Contains(t, values, ResourceRootfsDiskSize)
					require.True(t, values.Name(ResourceRootfsDiskSize, resource.BinarySI).IsZero())
				case "missing":
					require.NotContains(t, values, ResourceRootfsDiskSize)
				default:
					require.Equal(t, "2Mi", values.Name(ResourceRootfsDiskSize, resource.BinarySI).String())
				}
			}
			require.EqualValues(t, 3, calls.Load(), "按同卷目录集合隔离缓存")
		})
	}
}
