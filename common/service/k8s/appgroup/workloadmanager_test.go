package appgroup

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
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

func TestRemoveManagedAppGroupFinalizers(t *testing.T) {
	group := &appgroupv1alpha1.AppGroup{ObjectMeta: metav1.ObjectMeta{Finalizers: []string{
		"other.example.com/finalizer",
		appGroupFinalizer,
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
		Finalizers: []string{appgroupv1alpha1.Finalizer},
	}}
	manager := &WorkloadManager{}
	// 调度控制器的 finalizer 不应触发应用卸载。
	require.NoError(t, manager.HandleAppGroup(group, false, false))

	failure := errors.New("parent lookup failed")
	transport := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		require.Equal(t, "/apis/w7panel.com/v1alpha1/appgroups/parent", r.URL.Path)
		return nil, failure
	})
	client, err := appgroupclient.NewForConfig(&rest.Config{Host: "https://cluster.test", Transport: transport})
	require.NoError(t, err)
	manager.groupApi = &AppGroupApi{sdk: &k8s.Sdk{Ctx: t.Context()}, clientset: client}
	group.Finalizers = append(group.Finalizers, appGroupFinalizer)
	err = manager.HandleAppGroup(group, false, false)
	var retryErr *appGroupCleanupRetryError
	require.ErrorAs(t, err, &retryErr)
	require.ErrorIs(t, err, failure)
	require.Equal(t, []string{appgroupv1alpha1.Finalizer, appGroupFinalizer}, group.Finalizers)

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
		Finalizers: []string{appGroupFinalizer},
	}}
	require.NoError(t, indexer.Add(original.ClusterCopy()))
	manager := &WorkloadManager{AppGroupLister: appgrouplister.NewAppGroupLister(indexer)}

	group, err := manager.GetAppGroupFromRO("default", "demo")
	require.NoError(t, err)
	removeManagedAppGroupFinalizers(group)

	cached, err := manager.AppGroupLister.Get("demo")
	require.NoError(t, err)
	assert.Equal(t, []string{appGroupFinalizer}, cached.Finalizers)
}

func TestHandleAppGroupWaitsForChildren(t *testing.T) {
	now := metav1.Now()
	group := &appgroupv1alpha1.AppGroup{ObjectMeta: metav1.ObjectMeta{
		Name: "root", Namespace: "team", DeletionTimestamp: &now, Finalizers: []string{appGroupFinalizer},
	}}
	child := &appgroupv1alpha1.AppGroup{ObjectMeta: metav1.ObjectMeta{
		Name: "worker", Namespace: "team", UID: "worker-uid",
		Labels: map[string]string{appgroupv1alpha1.ParentLabel: "root"},
	}}
	failure := errors.New("child delete failed")
	transport := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.Method == http.MethodDelete {
			require.Equal(t, "/apis/w7panel.com/v1alpha1/appgroups/w7ns.team.worker", r.URL.Path)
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
	require.Equal(t, []string{appGroupFinalizer}, group.Finalizers)
}
