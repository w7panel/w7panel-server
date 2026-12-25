package appgroup

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	helmservice "github.com/w7panel/w7panel/common/service/helm"
	"github.com/w7panel/w7panel/common/service/k8s"
	appgroupv1alpha1 "github.com/w7panel/w7panel/k8s/pkg/apis/appgroup/v1alpha1"
	appgroupclient "github.com/w7panel/w7panel/k8s/pkg/client/appgroup/clientset/versioned"
	appgrouplister "github.com/w7panel/w7panel/k8s/pkg/client/appgroup/listers/appgroup/v1alpha1"
	"helm.sh/helm/v3/pkg/storage/driver"
	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	appsv1lister "k8s.io/client-go/listers/apps/v1"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/cache"
)

type mockWorkloadWrapper struct {
	isHelm bool
	name   string
}

func TestRemainingCRDDependent(t *testing.T) {
	groups := []appgroupv1alpha1.AppGroup{{
		ObjectMeta: metav1.ObjectMeta{Name: "new-dependent"},
		Spec:       appgroupv1alpha1.AppGroupSpec{Dependencies: []appgroupv1alpha1.AppGroupDependency{{Name: "root"}}},
	}}
	if got := remainingCRDDependent(groups, map[string]bool{"root": true}, "default"); got != "new-dependent" {
		t.Fatalf("new dependent not detected: %q", got)
	}
	if got := remainingCRDDependent(groups, map[string]bool{"root": true, "new-dependent": true}, "default"); got != "" {
		t.Fatalf("selected dependent was rejected: %q", got)
	}
}

func TestUninstallUsesRuntimeItemNames(t *testing.T) {
	var requests []string
	transport := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		requests = append(requests, r.Method+" "+r.URL.Path)
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"application/json"}},
			Body: io.NopCloser(strings.NewReader(`{"kind":"Status","apiVersion":"v1","status":"Success"}`)), Request: r}, nil
	})
	client, err := kubernetes.NewForConfig(&rest.Config{Host: "https://cluster.test", Transport: transport})
	require.NoError(t, err)
	manager := &WorkloadManager{sdk: &k8s.Sdk{ClientSet: client, Ctx: t.Context()}}
	for _, item := range []appgroupv1alpha1.AppGroupItemStatus{
		{Kind: "Deployment", Namespace: "team", Name: "web"},
		{Kind: "StatefulSet", Name: "db"},
		{Kind: "CronJob", Name: "backup"},
		{Kind: "Ingress", Namespace: "other", Name: "foreign"},
		{Kind: "Service", Name: "web"},
		{Kind: "MicroApp", Name: "web"},
	} {
		require.NoError(t, manager.deleteAppGroupStatusItemResource("team", item))
	}
	require.Equal(t, []string{
		"DELETE /apis/apps/v1/namespaces/team/deployments/web",
		"DELETE /apis/apps/v1/namespaces/team/statefulsets/db",
		"DELETE /apis/batch/v1/namespaces/team/cronjobs/backup",
	}, requests)
}

func TestHelmLookupBlocksCRDCleanup(t *testing.T) {
	group := &appgroupv1alpha1.AppGroup{ObjectMeta: metav1.ObjectMeta{Annotations: map[string]string{
		helmservice.CRDCleanupAnnotation: `["widgets.example.com"]`,
	}}}
	assert.True(t, helmLookupBlocksCRDCleanup(group, errors.New("cannot read release")))
	assert.False(t, helmLookupBlocksCRDCleanup(group, driver.ErrReleaseNotFound))
	delete(group.Annotations, helmservice.CRDCleanupAnnotation)
	assert.False(t, helmLookupBlocksCRDCleanup(group, errors.New("cannot read release")))
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(request *http.Request) (*http.Response, error) {
	return f(request)
}

func TestWorkloadManager_Handle(t *testing.T) {

	// manager := NewWorkLoadTestManager()
	// deployment, err := manager.sdk.ClientSet.AppsV1().Deployments("default").Get(manager.sdk.Ctx, "test1-ypyvijxs", metav1.GetOptions{})
	// if err != nil {
	// 	t.Errorf("Error getting deployment: %v", err)
	// }
	// wrapper := NewWorkloadWrapper(deployment)
	// manager.Handle(wrapper, false)

	// 验证AppGroupApi的Persist方法是否被调用
	// 验证AppGroupApi的Persist方法是否返回错误
}

func TestWorkloadManager_HandleJob(t *testing.T) {

	// manager := NewWorkLoadTestManager()
	// deployment, err := manager.sdk.ClientSet.BatchV1().Jobs("default").Get(manager.sdk.Ctx, "w7-surveyking-ciobztnc-build-ouctj", metav1.GetOptions{})
	// if err != nil {
	// 	t.Errorf("Error getting deployment: %v", err)
	// }
	// wrapper := NewWorkloadWrapper(deployment)
	// manager.Handle(wrapper, false)

	// 验证AppGroupApi的Persist方法是否被调用
	// 验证AppGroupApi的Persist方法是否返回错误
}

func TestEnsureWorkloadGroupNameLabel(t *testing.T) {
	tests := []struct {
		name         string
		path         string
		workload     WorkloadWrapperInterface
		responseBody string
	}{
		{
			name: "deployment",
			path: "/apis/apps/v1/namespaces/default/deployments/demo",
			workload: NewWorkloadWrapper(&appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{
				Name: "demo", Namespace: "default",
			}}),
			responseBody: `{"apiVersion":"apps/v1","kind":"Deployment","metadata":{"name":"demo","namespace":"default"}}`,
		},
		{
			name: "statefulset",
			path: "/apis/apps/v1/namespaces/default/statefulsets/demo",
			workload: NewWorkloadWrapper(&appsv1.StatefulSet{ObjectMeta: metav1.ObjectMeta{
				Name: "demo", Namespace: "default",
			}}),
			responseBody: `{"apiVersion":"apps/v1","kind":"StatefulSet","metadata":{"name":"demo","namespace":"default"}}`,
		},
		{
			name: "daemonset",
			path: "/apis/apps/v1/namespaces/default/daemonsets/demo",
			workload: NewWorkloadWrapper(&appsv1.DaemonSet{ObjectMeta: metav1.ObjectMeta{
				Name: "demo", Namespace: "default",
			}}),
			responseBody: `{"apiVersion":"apps/v1","kind":"DaemonSet","metadata":{"name":"demo","namespace":"default"}}`,
		},
		{
			name: "job",
			path: "/apis/batch/v1/namespaces/default/jobs/demo",
			workload: NewWorkloadWrapper(&batchv1.Job{ObjectMeta: metav1.ObjectMeta{
				Name: "demo", Namespace: "default",
			}}),
			responseBody: `{"apiVersion":"batch/v1","kind":"Job","metadata":{"name":"demo","namespace":"default"}}`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			requestCount := 0
			transport := roundTripFunc(func(r *http.Request) (*http.Response, error) {
				requestCount++
				assert.Equal(t, http.MethodPatch, r.Method)
				assert.Equal(t, tt.path, r.URL.Path)
				var patch map[string]map[string]map[string]string
				require.NoError(t, json.NewDecoder(r.Body).Decode(&patch))
				assert.Equal(t, "demo-group", patch["metadata"]["labels"][groupNameKey])
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(strings.NewReader(tt.responseBody)),
					Request:    r,
				}, nil
			})

			clientset, err := kubernetes.NewForConfig(&rest.Config{Host: "https://cluster.test", Transport: transport})
			require.NoError(t, err)
			manager := &WorkloadManager{sdk: &k8s.Sdk{ClientSet: clientset, Ctx: context.Background()}}

			require.NoError(t, manager.ensureWorkloadGroupNameLabel(tt.workload, "demo-group"))
			assert.Equal(t, 1, requestCount)
		})
	}
}

func TestEnsureWorkloadGroupNameLabelSkipsExistingLabel(t *testing.T) {
	manager := &WorkloadManager{}
	workload := NewWorkloadWrapper(&appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{
		Name:      "demo",
		Namespace: "default",
		Labels:    map[string]string{groupNameKey: "existing-group"},
	}})

	require.NoError(t, manager.ensureWorkloadGroupNameLabel(workload, "demo-group"))
}

func TestOldUpgradePreservesIngressGroupLabel(t *testing.T) {
	var updated, group metav1.PartialObjectMetadata
	cfg := &rest.Config{Host: "https://cluster.test", Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		var body string
		switch r.Method + " " + r.URL.Path {
		case "GET /apis/networking.k8s.io/v1/namespaces/team/ingresses":
			body = `{"items":[{"metadata":{"name":"web","namespace":"team","labels":{"app":"shop","w7panel.com/group-name":"custom"}}}]}`
		case "GET /apis/apps/v1/namespaces/team/deployments/shop":
			body = `{"metadata":{"name":"shop","namespace":"team","labels":{"w7panel.com/group-name":"team.shop"},"annotations":{"w7panel.com/domains":"[]","w7panel.com/shells":"[{}]"}}}`
		case "PUT /apis/networking.k8s.io/v1/namespaces/team/ingresses/web":
			require.NoError(t, json.NewDecoder(r.Body).Decode(&updated))
			body = `{}`
		case "GET /apis/w7panel.com/v1alpha1/appgroups/team.shop":
			body = `{"metadata":{"name":"team.shop","labels":{"w7panel.com/namespace":"team"},"annotations":{"w7panel.com/helm-sync":"true"}}}`
		case "PUT /apis/w7panel.com/v1alpha1/appgroups/team.shop":
			require.NoError(t, json.NewDecoder(r.Body).Decode(&group))
			body = `{}`
		default:
			t.Fatalf("unexpected request: %s %s", r.Method, r.URL.Path)
		}
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"application/json"}},
			Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
	})}
	cfg.ContentType = "application/json"
	sdk, err := k8s.NewForRestConfig(cfg, "team")
	require.NoError(t, err)
	upgrade, err := NewOldUpgrade(sdk)
	require.NoError(t, err)
	require.NoError(t, upgrade.Upgrade())
	require.Equal(t, "team.shop", updated.Labels["group"])
	require.Equal(t, "custom", updated.Labels[groupNameKey])
	require.Equal(t, "[]", group.Annotations["w7panel.com/domains"])
	require.NotContains(t, group.Annotations, "w7panel.com/shells")
}

func TestWorkloadTrackingDoesNotRestoreLabels(t *testing.T) {
	groups := cache.NewIndexer(cache.MetaNamespaceKeyFunc, cache.Indexers{})
	workloads := cache.NewIndexer(cache.MetaNamespaceKeyFunc, cache.Indexers{cache.NamespaceIndex: cache.MetaNamespaceIndexFunc})
	var writes []string
	cfg := &rest.Config{Host: "https://cluster.test", Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		writes = append(writes, r.Method+" "+r.URL.Path)
		if r.Method == http.MethodPatch {
			var patch metav1.PartialObjectMetadata
			require.NoError(t, json.NewDecoder(r.Body).Decode(&patch))
			require.Equal(t, "standalone", patch.Labels[groupNameKey])
			return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"application/json"}},
				Body: io.NopCloser(strings.NewReader(`{"apiVersion":"apps/v1","kind":"Deployment","metadata":{"name":"standalone","namespace":"default"}}`)), Request: r}, nil
		}
		require.True(t, strings.HasPrefix(r.URL.Path, "/apis/w7panel.com/v1alpha1/appgroups"), "unexpected write: %v", writes)
		var group appgroupv1alpha1.AppGroup
		require.NoError(t, json.NewDecoder(r.Body).Decode(&group))
		require.NoError(t, groups.Update(&group))
		body, err := json.Marshal(group)
		require.NoError(t, err)
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"application/json"}},
			Body: io.NopCloser(strings.NewReader(string(body))), Request: r}, nil
	})}
	client, err := kubernetes.NewForConfig(cfg)
	require.NoError(t, err)
	groupClient, err := appgroupclient.NewForConfig(cfg)
	require.NoError(t, err)
	api := &AppGroupApi{sdk: &k8s.Sdk{ClientSet: client, Ctx: t.Context()}, clientset: groupClient}
	manager := NewWorkloadManager(api, nil)
	manager.SetGroupLister(appgrouplister.NewAppGroupLister(groups))
	manager.DeploymentLister = appsv1lister.NewDeploymentLister(workloads)
	manager.AppGroupItemResourceTracked.RegisterDeployment(manager.DeploymentLister)
	deploy := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "agent", Namespace: "default",
		OwnerReferences: []metav1.OwnerReference{*metav1.NewControllerRef(&metav1.ObjectMeta{Name: "metrics"}, appsv1.SchemeGroupVersion.WithKind("Operator"))},
		Labels:          map[string]string{"app.kubernetes.io/instance": "metrics", "w7.cc/group-name": "metrics"},
		Annotations:     map[string]string{"w7.cc/create-headless-svc": "true"},
	}, Status: appsv1.DeploymentStatus{Replicas: 1, ReadyReplicas: 1}}
	handle := func(event string) {
		t.Helper()
		require.NoError(t, workloads.Update(deploy.DeepCopy()))
		key := NewK8sResourceEvent(metav1.TypeMeta{Kind: "Deployment", APIVersion: "apps/v1"}, deploy.ObjectMeta, event, false)
		require.NoError(t, manager.HandleQueue(key.ToString()))
	}
	handle("add")
	require.Empty(t, writes, "must not adopt an operator workload")
	var notices atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		notices.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()
	metrics := CreateAppGroup("metrics", "default")
	metrics.Annotations = map[string]string{appgroupv1alpha1.TicketAnnotation: "test-ticket"}
	metrics.Spec.Install = &appgroupv1alpha1.InstallSpec{ZpkUrl: server.URL}
	require.NoError(t, groups.Add(metrics.ClusterCopy()))
	handle("add") // 即使分组已存在，也不能给 Operator 的新工作负载写标签。
	require.Equal(t, []string{"PUT /apis/w7panel.com/v1alpha1/appgroups/metrics"}, writes)
	writes = nil
	deploy.Labels[groupNameKey] = "metrics"
	handle("update")
	delete(deploy.Labels, groupNameKey)
	for range 10 {
		handle("update")
	}
	require.Empty(t, writes)
	require.Zero(t, notices.Load(), "operator workload updates must not send installation notices")
	groupEvent := NewK8sResourceEvent(metav1.TypeMeta{Kind: "AppGroup"}, metrics.ObjectMeta, "update", false)
	for range 2 {
		require.NoError(t, manager.HandleQueue(groupEvent.ToString()))
	}
	require.Equal(t, int32(1), notices.Load())
	writes = nil
	deploy.Status.ReadyReplicas = 0
	handle("update")
	require.Equal(t, []string{"PUT /apis/w7panel.com/v1alpha1/appgroups/metrics"}, writes)
	group, err := api.GetAppGroupRO("default", "metrics")
	require.NoError(t, err)
	require.Len(t, group.Status.Runtime.Items, 1)
	require.False(t, group.Status.Runtime.Items[0].Ready)

	writes = nil
	deploy = &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "standalone", Namespace: "default", UID: "web-uid"}}
	handle("add")
	require.Equal(t, []string{"POST /apis/w7panel.com/v1alpha1/appgroups", "PATCH /apis/apps/v1/namespaces/default/deployments/standalone"}, writes)
	writes = nil
	deploy.Labels = map[string]string{groupNameKey: "standalone"}
	handle("update")
	require.Equal(t, []string{"PUT /apis/w7panel.com/v1alpha1/appgroups/standalone"}, writes)
	writes = nil
	// 入队时已有标签，消费新增事件时标签已被移除，也不能补回去。
	pending := NewK8sResourceEvent(metav1.TypeMeta{Kind: "Deployment", APIVersion: "apps/v1"}, deploy.ObjectMeta, "add", false).ToString()
	delete(deploy.Labels, groupNameKey)
	require.NoError(t, workloads.Update(deploy.DeepCopy()))
	require.Empty(t, resourceGroupKeys(deploy))
	for range 10 {
		handle("update")
	}
	relist := NewK8sResourceEvent(metav1.TypeMeta{Kind: "Deployment", APIVersion: "apps/v1"}, deploy.ObjectMeta, "add", true)
	require.Empty(t, resourceGroupKeys(relist))
	require.NoError(t, manager.HandleQueue(relist.ToString()))
	require.Empty(t, writes, "deleted label must stay deleted after repeated updates and restart")
	group, err = api.GetAppGroupRO("default", "standalone")
	require.NoError(t, err)
	require.Len(t, group.Status.Runtime.Items, 1)
	changed, err := manager.AppGroupItemResourceTracked.scanAppGroupResourceTracked(NewAppGroupWrapper(group, true))
	require.NoError(t, err)
	require.True(t, changed)
	require.Empty(t, group.Status.Runtime.Items, "a name alone must not establish membership on rescan")
	require.NoError(t, manager.HandleQueue(pending))
	require.Equal(t, []string{"PUT /apis/w7panel.com/v1alpha1/appgroups/standalone"}, writes, "only remove the stale status entry")

	// 更新只负责同步状态。安装回执统一由 AppGroup 处理，后续事件不会重复发送。
	group, err = api.GetAppGroupRO("default", "standalone")
	require.NoError(t, err)
	group.Status.Runtime.Ready = true
	group.Annotations = map[string]string{appgroupv1alpha1.TicketAnnotation: "standalone-ticket"}
	group.Spec.Install = &appgroupv1alpha1.InstallSpec{ZpkUrl: server.URL}
	require.NoError(t, groups.Update(group.ClusterCopy()))
	writes = nil
	for range 10 {
		handle("update")
	}
	require.Equal(t, int32(1), notices.Load())
	require.Empty(t, writes)
	groupEvent = NewK8sResourceEvent(metav1.TypeMeta{Kind: "AppGroup"}, group.ObjectMeta, "update", false)
	for range 3 {
		require.NoError(t, manager.HandleQueue(groupEvent.ToString()))
	}
	require.Equal(t, int32(2), notices.Load())
	require.Len(t, writes, 1)

	deploy = &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "child", Namespace: "default", UID: "child-uid",
		Labels: map[string]string{groupNameKey: "metrics"}}}
	handle("add")
	writes = nil
	delete(deploy.Labels, groupNameKey)
	handle("update")
	require.Empty(t, writes, "removing the only group label must not create an empty group")
	_, exists, err := groups.GetByKey("child")
	require.NoError(t, err)
	require.False(t, exists)
}

func TestSyncInstallJobOnlyPersistsChangedGroup(t *testing.T) {
	child := NewAppGroupWrapper(CreateAppGroup("child", "default"), true)
	parent := NewAppGroupWrapper(CreateAppGroup("parent", "default"), true)
	child.SetParent(parent)
	parent.Status.Install = appgroupv1alpha1.InstallStatus{Phase: "deploying", Job: &appgroupv1alpha1.InstallJobRef{Namespace: "default", Name: "install"}}
	job := &batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: "install", Namespace: "default"}}
	item := NewWorkloadWrapper(job).ToItemStatus()
	child.SyncInstallJob(item)
	require.False(t, child.IsChange())
	item.DeployStatus = "deployed"
	child.SyncInstallJob(item)
	require.False(t, child.changed)
	require.True(t, child.IsChange())
	require.Equal(t, "deployed", parent.Status.Install.Phase)
	var writes []string
	client, err := appgroupclient.NewForConfig(&rest.Config{Host: "https://cluster.test", Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		writes = append(writes, r.Method+" "+r.URL.Path)
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"application/json"}},
			Body: r.Body, Request: r}, nil
	})})
	require.NoError(t, err)
	api := &AppGroupApi{sdk: &k8s.Sdk{Ctx: t.Context()}, clientset: client}
	_, err = api.Persist(child)
	require.NoError(t, err)
	require.Equal(t, []string{"PUT /apis/w7panel.com/v1alpha1/appgroups/parent"}, writes)
	parent.changed = false
	child.SyncInstallJob(item)
	item.DeployStatus = "deploying"
	child.SyncInstallJob(item)
	require.False(t, child.IsChange())
}

func TestWorkloadQueueMergesRepeatedStatusUpdates(t *testing.T) {
	q := NewDefaultEventQueue(nil)
	defer q.queue.ShutDown()
	deploy := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: "default", UID: "one", ResourceVersion: "1"}}
	q.OnUpdate(nil, deploy)
	deploy.ResourceVersion = "2"
	deploy.ManagedFields = []metav1.ManagedFieldsEntry{{Manager: "operator"}}
	q.OnUpdate(nil, deploy)
	require.Equal(t, 1, q.queue.Len())
	require.Equal(t, "2", deploy.ResourceVersion)
	require.Len(t, deploy.ManagedFields, 1)
	deploy.UID = "two"
	q.OnUpdate(nil, deploy)
	q.OnDelete(deploy)
	require.Equal(t, 3, q.queue.Len())
}

func TestWorkloadStatusSkipsServiceSync(t *testing.T) {
	q := NewDefaultEventQueue(nil)
	defer q.queue.ShutDown()
	old := &appsv1.StatefulSet{ObjectMeta: metav1.ObjectMeta{Name: "db", Namespace: "default", UID: "db", Generation: 1}}
	check := func(current *appsv1.StatefulSet, skip bool) {
		t.Helper()
		q.OnUpdate(old, current)
		require.Equal(t, 1, q.queue.Len())
		key, _ := q.queue.Get()
		defer q.queue.Done(key)
		event, err := ParseEvent(key)
		require.NoError(t, err)
		require.Equal(t, skip, event.SkipServiceSync)
	}
	current := old.DeepCopy()
	current.Status.ReadyReplicas = 1
	check(current, true)
	current.Labels = map[string]string{groupNameKey: "db"}
	check(current, false)
	current.Labels = nil
	current.Annotations = map[string]string{"w7.cc/create-headless-svc": "true"}
	check(current, false)
	current.Annotations = map[string]string{"w7.cc.app/ports": `{"80":8080}`}
	check(current, false)
	current.Annotations = nil
	current.Generation++
	check(current, false)
}

func TestRemoveManagedAppGroupFinalizers(t *testing.T) {
	group := &appgroupv1alpha1.AppGroup{ObjectMeta: metav1.ObjectMeta{Finalizers: []string{
		"other.example.com/finalizer",
		appgroupv1alpha1.Finalizer,
		legacyAppGroupFinalizer,
	}}}

	require.True(t, removeManagedAppGroupFinalizers(group))
	assert.Equal(t, []string{"other.example.com/finalizer"}, group.Finalizers)
	require.False(t, removeManagedAppGroupFinalizers(group))
}

func TestNewAppGroupCleanupRetryError(t *testing.T) {
	original := errors.New("helm uninstall failed")
	err := newAppGroupCleanupRetryError(original)

	var retryErr *appGroupCleanupRetryError
	require.ErrorAs(t, err, &retryErr)
	require.ErrorIs(t, err, original)
}

func TestShouldHandleAppGroupEvent(t *testing.T) {
	now := metav1.Now()
	tests := []struct {
		name  string
		group *appgroupv1alpha1.AppGroup
		want  bool
	}{
		{
			name:  "default namespace app group",
			group: &appgroupv1alpha1.AppGroup{ObjectMeta: metav1.ObjectMeta{Name: "demo", Namespace: "default"}},
			want:  true,
		},
		{
			name:  "non-default deleting app group",
			group: &appgroupv1alpha1.AppGroup{ObjectMeta: metav1.ObjectMeta{Name: "demo", Namespace: "apps", DeletionTimestamp: &now}},
			want:  true,
		},
		{
			name:  "non-default active app group",
			group: &appgroupv1alpha1.AppGroup{ObjectMeta: metav1.ObjectMeta{Name: "demo", Namespace: "apps"}},
			want:  false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, shouldHandleAppGroupEvent(tt.group))
		})
	}
}

func TestHandleAppGroupCleanupRetry(t *testing.T) {
	now := metav1.Now()
	group := &appgroupv1alpha1.AppGroup{ObjectMeta: metav1.ObjectMeta{
		Name: "demo", Namespace: "default", DeletionTimestamp: &now,
		Labels:     map[string]string{appgroupv1alpha1.ParentLabel: "parent"},
		Finalizers: []string{"example.org/hold"},
	}}
	manager := &WorkloadManager{}
	// 外部控制器的 finalizer 不应触发应用卸载。
	require.NoError(t, manager.HandleAppGroup(group, false, false))

	failure := errors.New("parent lookup failed")
	transport := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		require.Equal(t, "/apis/w7panel.com/v1alpha1/appgroups/parent", r.URL.Path)
		return nil, failure
	})
	client, err := appgroupclient.NewForConfig(&rest.Config{Host: "https://cluster.test", Transport: transport})
	require.NoError(t, err)
	manager.groupApi = &AppGroupApi{sdk: &k8s.Sdk{Ctx: t.Context()}, clientset: client}
	group.Finalizers = append(group.Finalizers, appgroupv1alpha1.Finalizer)
	err = manager.HandleAppGroup(group, false, false)
	var retryErr *appGroupCleanupRetryError
	require.ErrorAs(t, err, &retryErr)
	require.ErrorIs(t, err, failure)
	require.Equal(t, []string{"example.org/hold", appgroupv1alpha1.Finalizer}, group.Finalizers)

	group.DeletionTimestamp = nil
	err = manager.HandleAppGroup(group, false, false)
	require.ErrorIs(t, err, failure)
	require.NotErrorAs(t, err, &retryErr)
}

// func TestIgnoreDeleteNotFound(t *testing.T) {
// 	notFound := apierrors.NewNotFound(schema.GroupResource{Group: "apps", Resource: "deployments"}, "demo")
// 	require.NoError(t, ignoreDeleteNotFound(notFound))

// 	wantErr := context.DeadlineExceeded
// 	require.ErrorIs(t, ignoreDeleteNotFound(wantErr), wantErr)
// }

func TestGetAppGroupFromROReturnsDeepCopy(t *testing.T) {
	indexer := cache.NewIndexer(cache.MetaNamespaceKeyFunc, cache.Indexers{cache.NamespaceIndex: cache.MetaNamespaceIndexFunc})
	original := &appgroupv1alpha1.AppGroup{ObjectMeta: metav1.ObjectMeta{
		Name:       "demo",
		Namespace:  "default",
		Finalizers: []string{appgroupv1alpha1.Finalizer},
	}}
	require.NoError(t, indexer.Add(original.ClusterCopy()))
	manager := &WorkloadManager{AppGroupLister: appgrouplister.NewAppGroupLister(indexer)}

	group, err := manager.GetAppGroupFromRO("default", "demo")
	require.NoError(t, err)
	removeManagedAppGroupFinalizers(group)

	cached, err := manager.AppGroupLister.Get("demo")
	require.NoError(t, err)
	assert.Equal(t, []string{appgroupv1alpha1.Finalizer}, cached.Finalizers)
}

func TestHandleAppGroupWaitsForChildren(t *testing.T) {
	now := metav1.Now()
	group := &appgroupv1alpha1.AppGroup{ObjectMeta: metav1.ObjectMeta{
		Name: "root", Namespace: "team", DeletionTimestamp: &now, Finalizers: []string{appgroupv1alpha1.Finalizer},
	}, Spec: appgroupv1alpha1.AppGroupSpec{Install: &appgroupv1alpha1.InstallSpec{Type: "helm"}}}
	child := &appgroupv1alpha1.AppGroup{ObjectMeta: metav1.ObjectMeta{
		Name: "worker", Namespace: "team", UID: "worker-uid",
		Labels: map[string]string{appgroupv1alpha1.ParentLabel: "root"},
	}}
	failure := errors.New("child delete failed")
	transport := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.Method == http.MethodDelete {
			require.Equal(t, "/apis/w7panel.com/v1alpha1/appgroups/team.worker", r.URL.Path)
			var opts metav1.DeleteOptions
			require.NoError(t, json.NewDecoder(r.Body).Decode(&opts))
			require.Equal(t, &metav1.Preconditions{UID: &child.UID}, opts.Preconditions)
			return nil, failure
		}
		require.Equal(t, http.MethodGet, r.Method)
		require.Equal(t, "/apis/w7panel.com/v1alpha1/appgroups", r.URL.Path)
		body, err := json.Marshal(appgroupv1alpha1.AppGroupList{Items: []appgroupv1alpha1.AppGroup{*child.ClusterCopy()}})
		require.NoError(t, err)
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"application/json"}},
			Body: io.NopCloser(strings.NewReader(string(body))), Request: r}, nil
	})
	client, err := appgroupclient.NewForConfig(&rest.Config{Host: "https://cluster.test", Transport: transport})
	require.NoError(t, err)
	manager := &WorkloadManager{groupApi: &AppGroupApi{sdk: &k8s.Sdk{Ctx: t.Context()}, clientset: client}}
	var retryErr *appGroupCleanupRetryError
	err = manager.HandleAppGroup(group, false, false)
	require.ErrorAs(t, err, &retryErr)
	require.ErrorIs(t, err, failure)
	child.DeletionTimestamp = &now
	err = manager.HandleAppGroup(group, false, false)
	require.ErrorAs(t, err, &retryErr)
	require.ErrorContains(t, err, "waiting for child applications")
	require.Equal(t, []string{appgroupv1alpha1.Finalizer}, group.Finalizers)
}

func TestPersistEmptyGroupDeletesStoredNameWithUID(t *testing.T) {
	group := &appgroupv1alpha1.AppGroup{ObjectMeta: metav1.ObjectMeta{Name: "opaque.shop", UID: "original", Labels: map[string]string{appgroupv1alpha1.NamespaceLabel: "team"}}}
	wrapper := NewAppGroupWrapper(group.LogicalCopy(), true)
	wrapper.deleteEnabled = true
	var calls int
	client, err := appgroupclient.NewForConfig(&rest.Config{Host: "https://cluster.test", Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		calls++
		require.Equal(t, "DELETE", r.Method)
		require.Equal(t, "/apis/w7panel.com/v1alpha1/appgroups/opaque.shop", r.URL.Path)
		body, err := io.ReadAll(r.Body)
		require.NoError(t, err)
		require.Contains(t, string(body), `"uid":"original"`)
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(`{}`)), Request: r}, nil
	})})
	require.NoError(t, err)
	api := &AppGroupApi{sdk: &k8s.Sdk{Ctx: t.Context()}, clientset: client}
	_, err = api.Persist(wrapper)
	require.NoError(t, err)
	require.Equal(t, 1, calls)
}

func TestAppGroupInstallCallback(t *testing.T) {
	const panel = "https://panel.example.test"
	for _, prefix := range []string{"addon.w7panel.com/", "w7panel.com/", "w7.cc/"} {
		t.Run(prefix, func(t *testing.T) {
			var installs, deletes atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPost || r.FormValue("ticket") != "fixture" || r.FormValue("panel_url") != panel {
					t.Error("unexpected callback data")
				}
				switch r.URL.Path {
				case "/zpk/respo/install/complete-notify":
					installs.Add(1)
				case "/zpk/respo/uninstall/complete-notify":
					deletes.Add(1)
				default:
					t.Error("unexpected callback path")
				}
			}))
			defer server.Close()
			g := &appgroupv1alpha1.AppGroup{}
			g.Spec.Install = &appgroupv1alpha1.InstallSpec{ZpkUrl: server.URL + "/zpk/respo/info/demo"}
			g.Annotations = map[string]string{prefix + "ticket": "fixture", prefix + "panel-install-url": panel, prefix + "notify-installed": "true"}
			require.False(t, NeedNotifyInstalled(g))
			require.NoError(t, NotifyInstalled(g))
			require.Zero(t, installs.Load())
			delete(g.Annotations, prefix+"notify-installed")
			if prefix != appgroupv1alpha1.AddonPrefix {
				before := g.DeepCopy()
				require.False(t, NeedNotifyInstalled(g))
				require.NoError(t, NotifyInstalled(g))
				require.NoError(t, NotifyDeleted(g))
				g.MarkInstallNotified()
				require.Equal(t, before.Annotations, g.Annotations)
				require.Zero(t, installs.Load())
				require.Zero(t, deletes.Load())
				return
			}
			require.True(t, NeedNotifyInstalled(g))
			require.NoError(t, NotifyInstalled(g))
			g.MarkInstallNotified()
			require.Equal(t, map[string]string{
				"addon.w7panel.com/ticket": "fixture", "addon.w7panel.com/panel-install-url": panel,
				"addon.w7panel.com/notify-installed": "true",
			}, g.Annotations)
			require.NoError(t, NotifyInstalled(g))
			require.NoError(t, NotifyDeleted(g))
			require.Equal(t, int32(1), installs.Load())
			require.Equal(t, int32(1), deletes.Load())
		})
	}
}

func TestAppGroupInstallCallbackKeepsAttemptsSeparate(t *testing.T) {
	g := &appgroupv1alpha1.AppGroup{}
	g.Annotations = map[string]string{
		"w7.cc/ticket": "history", "w7panel.com/ticket": "old", "w7panel.com/panel-install-url": "old",
		"w7panel.com/notify-installed": "true", "addon.w7panel.com/ticket": "new",
	}
	ticket, panel, sent := g.InstallCallback()
	require.Equal(t, "new", ticket)
	require.Empty(t, panel)
	require.False(t, sent)
	before := g.DeepCopy()
	g.MarkInstallNotified()
	before.Annotations[appgroupv1alpha1.NotifyInstalledAnnotation] = "true"
	require.Equal(t, before.Annotations, g.Annotations)
	g.Annotations["addon.w7panel.com/ticket"] = ""
	require.False(t, NeedNotifyInstalled(g))
	require.NoError(t, NotifyDeleted(g))
	g.Annotations = map[string]string{"w7.cc/ticket": "history"}
	require.False(t, NeedNotifyInstalled(g))
	g.Annotations = map[string]string{"w7panel.com/parent-root": "true", "addon.w7panel.com/ticket": "ignored"}
	require.False(t, NeedNotifyInstalled(g))
	require.NoError(t, NotifyDeleted(g))
}
