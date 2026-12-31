package appgroup

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/w7panel/w7panel/common/service/k8s"
	appv1 "github.com/w7panel/w7panel/k8s/pkg/apis/appgroup/v1alpha1"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/rest"
)

func TestCreateSvcAnnotationDoesNotCreateService(t *testing.T) {
	transport := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.Method != http.MethodDelete {
			t.Fatalf("unexpected request: %s %s", r.Method, r.URL.Path)
		}
		return &http.Response{StatusCode: http.StatusNotFound, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"kind":"Status","reason":"NotFound","code":404}`)), Request: r}, nil
	})
	client, err := kubernetes.NewForConfig(&rest.Config{Host: "https://cluster.test", Transport: transport, ContentConfig: rest.ContentConfig{ContentType: "application/json"}})
	require.NoError(t, err)
	manager := &WorkloadManager{sdk: &k8s.Sdk{ClientSet: client, Ctx: context.Background()}}
	workload := NewWorkloadWrapper(&appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: "demo", Namespace: "default", Annotations: map[string]string{"w7.cc/create-svc": "true"}},
		Spec: appsv1.DeploymentSpec{Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{Containers: []corev1.Container{{
			Ports: []corev1.ContainerPort{{ContainerPort: 80}},
		}}}}},
	})
	require.NoError(t, manager.fixSvc(workload, false))
}

func TestWorkloadServiceSyncRespectsGroup(t *testing.T) {
	var writes []string
	transport := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		name := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
		var labels map[string]string
		switch name {
		case "web-headless":
			labels = map[string]string{groupNameKey: "team.shop"}
		case "web-lb":
			labels = map[string]string{groupNameKey: "other"}
		case "legacy-lb":
			labels = map[string]string{"group": "team.shop"}
		}
		if r.Method != http.MethodGet {
			writes = append(writes, r.Method+" "+name)
			if r.Method == http.MethodDelete && name == "web-headless" {
				var options metav1.DeleteOptions
				require.NoError(t, json.NewDecoder(r.Body).Decode(&options))
				require.NotNil(t, options.Preconditions)
				require.NotNil(t, options.Preconditions.UID)
				require.EqualValues(t, "live", *options.Preconditions.UID)
			}
		}
		data, err := json.Marshal(&corev1.Service{ObjectMeta: metav1.ObjectMeta{
			Namespace: "team", Name: name, UID: "live", Labels: labels,
		}})
		require.NoError(t, err)
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(string(data))), Request: r}, nil
	})
	client, err := kubernetes.NewForConfig(&rest.Config{Host: "https://cluster.test", Transport: transport, ContentConfig: rest.ContentConfig{ContentType: "application/json"}})
	require.NoError(t, err)
	manager := &WorkloadManager{sdk: &k8s.Sdk{ClientSet: client, Ctx: t.Context()}}
	deployment := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: "team", Labels: map[string]string{groupNameKey: "team.shop"}, Annotations: map[string]string{"w7.cc.app/ports": `{"80":8080}`}},
		Spec:       appsv1.DeploymentSpec{Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{Containers: []corev1.Container{{Ports: []corev1.ContainerPort{{ContainerPort: 80}}}}}}},
	}
	for _, name := range []string{"unlabeled", "legacy", "web"} {
		deployment.Name = name
		workload := NewWorkloadWrapper(deployment)
		require.NoError(t, manager.fixSvc(workload, false))
		require.Empty(t, writes)
		require.NoError(t, manager.fixSvc(workload, true))
	}
	require.Equal(t, []string{"DELETE web-headless"}, writes)
}

func TestWorkloadDenyDeleteIsIndependentOfAppGroup(t *testing.T) {
	for key, want := range map[string]bool{"addon.w7panel.com/deny-delete": false, "w7.cc/deny-delete": false, "w7panel.com/deny-delete": true, "app.w7panel.com/deny-delete": false} {
		workload := NewWorkloadWrapper(&appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{Name: "demo", Annotations: map[string]string{key: "true"}},
		})
		require.Equal(t, want, workload.ToItemStatus().DenyDelete, key)
	}
}

func TestReconcilePanelServiceKeepsHelmService(t *testing.T) {
	ctx := context.Background()
	client := fake.NewSimpleClientset(&corev1.Service{ObjectMeta: metav1.ObjectMeta{
		Name: "demo", Namespace: "default", Labels: map[string]string{groupNameKey: "shop.v2"}, Annotations: map[string]string{"meta.helm.sh/release-name": "release"},
	}, Spec: corev1.ServiceSpec{Ports: []corev1.ServicePort{{Port: 9090}}}})
	workload := &metav1.ObjectMeta{Name: "demo", Namespace: "default", UID: types.UID("12345678-1234-1234-1234-123456789012"), Labels: map[string]string{groupNameKey: "shop.v2"}, Annotations: map[string]string{"meta.helm.sh/release-name": "release"}}
	template := corev1.PodTemplateSpec{ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{"app": "demo"}}, Spec: corev1.PodSpec{Containers: []corev1.Container{{Ports: []corev1.ContainerPort{{ContainerPort: 80}}}}}}
	service, err := ReconcilePanelService(ctx, client, workload, "Deployment", template)
	require.NoError(t, err)
	require.NotEqual(t, "demo", service.Name)
	require.Equal(t, int32(80), service.Spec.Ports[0].Port)
	require.Equal(t, workload.UID, service.OwnerReferences[0].UID)
	template.Spec.Containers[0].Ports[0].ContainerPort = 8080
	updated, err := ReconcilePanelService(ctx, client, workload, "Deployment", template)
	require.NoError(t, err)
	require.Equal(t, service.Name, updated.Name)
	require.Equal(t, int32(8080), updated.Spec.Ports[0].Port)
	helm, err := client.CoreV1().Services("default").Get(ctx, "demo", metav1.GetOptions{})
	require.NoError(t, err)
	require.Equal(t, int32(9090), helm.Spec.Ports[0].Port)
	items, err := ListAppGroupServices(ctx, client, "default", "shop.v2")
	require.NoError(t, err)
	require.Len(t, items, 2)
	template.Spec.Containers[0].Ports = nil
	_, err = ReconcilePanelService(ctx, client, workload, "Deployment", template)
	require.NoError(t, err)
	_, err = client.CoreV1().Services("default").Get(ctx, service.Name, metav1.GetOptions{})
	require.Error(t, err)
}

func TestReconcilePanelServiceRejectsUnownedName(t *testing.T) {
	workload := &metav1.ObjectMeta{Name: "demo", Namespace: "default", UID: types.UID("12345678-1234-1234-1234-123456789012")}
	name := PanelServiceName(workload.Name, string(workload.UID))
	client := fake.NewSimpleClientset(&corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "default"}})
	_, err := ReconcilePanelService(context.Background(), client, workload, "Deployment", corev1.PodTemplateSpec{})
	require.ErrorContains(t, err, "not owned")
}

func TestCrossNamespaceServices(t *testing.T) {
	client := fake.NewSimpleClientset()
	for _, owner := range []string{"default", "buyer"} {
		_, err := client.CoreV1().Services("shared").Create(context.Background(), &corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: owner, Namespace: "shared", Labels: map[string]string{groupNameKey: appv1.ClusterName(owner, "db")}, Annotations: map[string]string{"meta.helm.sh/release-name": "db", "meta.helm.sh/release-namespace": owner}}}, metav1.CreateOptions{})
		require.NoError(t, err)
	}
	items, err := ListAppGroupServices(context.Background(), client, "default", "db")
	require.NoError(t, err)
	require.Len(t, items, 1)
	require.Equal(t, "default", items[0].Name)
}

func TestServicesUseFullGroupLabel(t *testing.T) {
	client := fake.NewSimpleClientset()
	for _, tc := range []struct{ ns, name, label string }{
		{"default", "web", "shop"}, {"team", "unrelated", "shop"}, {"team", "web", "team.shop"},
		{"team", "shop", ""}, {"team", "api", "opaque-id"},
	} {
		svc := &corev1.Service{ObjectMeta: metav1.ObjectMeta{
			Name: tc.name, Namespace: tc.ns, Labels: map[string]string{groupNameKey: tc.label},
			Annotations: map[string]string{"meta.helm.sh/release-name": "shop", "meta.helm.sh/release-namespace": tc.ns},
		}}
		_, err := client.CoreV1().Services(tc.ns).Create(t.Context(), svc, metav1.CreateOptions{})
		require.NoError(t, err)
	}
	for _, tc := range []struct{ ns, group, name string }{
		{"team", "team.shop", "web"}, {"default", "shop", "web"}, {"team", "opaque-id", "api"},
	} {
		items, err := ListAppGroupServices(t.Context(), client, tc.ns, tc.group)
		require.NoError(t, err)
		require.Len(t, items, 1)
		require.Equal(t, tc.name, items[0].Name)
		require.Equal(t, tc.ns, items[0].Namespace)
	}
}

func TestCleanGroupServicesPreservesNamesakes(t *testing.T) {
	client := fake.NewSimpleClientset()
	for name, group := range map[string]string{"shop": "other", "shop-lb": "", "actual-web": "team.shop"} {
		_, err := client.CoreV1().Services("team").Create(t.Context(), &corev1.Service{ObjectMeta: metav1.ObjectMeta{
			Name: name, Namespace: "team", Labels: map[string]string{groupNameKey: group},
		}}, metav1.CreateOptions{})
		require.NoError(t, err)
	}
	require.NoError(t, cleanGroupServices(t.Context(), client, "team", "team.shop"))
	items, err := client.CoreV1().Services("team").List(t.Context(), metav1.ListOptions{})
	require.NoError(t, err)
	require.Len(t, items.Items, 2)
	for _, service := range items.Items {
		require.NotEqual(t, "actual-web", service.Name)
	}
}

func TestDefaultLegacyGroupServices(t *testing.T) {
	client := fake.NewSimpleClientset()
	for _, tc := range []struct{ ns, name, group, canonical string }{
		{"default", "legacy", "shop.v2", ""},
		{"default", "current", "shop.v2", "shop.v2"},
		{"default", "reassigned", "shop.v2", "other"},
		{"team", "other-space", "shop.v2", ""},
		{"default", "shop.v2", "", ""},
	} {
		svc := &corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: tc.name, Namespace: tc.ns, Labels: map[string]string{"group": tc.group}}}
		if tc.canonical != "" {
			svc.Labels[groupNameKey] = tc.canonical
		}
		_, err := client.CoreV1().Services(tc.ns).Create(t.Context(), svc, metav1.CreateOptions{})
		require.NoError(t, err)
	}
	items, err := ListAppGroupServices(t.Context(), client, "default", "shop.v2")
	require.NoError(t, err)
	var names []string
	for _, svc := range items {
		names = append(names, svc.Name)
	}
	require.ElementsMatch(t, []string{"current", "legacy"}, names)
}

func TestServicesIgnoreImplicitOwnership(t *testing.T) {
	helm := map[string]string{"meta.helm.sh/release-name": "shop", "meta.helm.sh/release-namespace": "default"}
	client := fake.NewSimpleClientset(
		&corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: "shop", Namespace: "default"}},
		&corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: "default", Annotations: helm}},
		&corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: "shared-web", Namespace: "shared", Annotations: helm}},
		&corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: "instance", Namespace: "default", Labels: map[string]string{"app.kubernetes.io/instance": "shop"}}},
		&corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: "moved", Namespace: "default", Labels: map[string]string{groupNameKey: "other"}, Annotations: helm}},
	)
	items, err := ListAppGroupServices(t.Context(), client, "default", "shop")
	require.NoError(t, err)
	require.Empty(t, items)
	for _, action := range client.Actions() {
		require.Equal(t, "list", action.GetVerb())
		require.Equal(t, "services", action.GetResource().Resource)
	}
}

func TestPanelServiceDoesNotInferGroupFromRelease(t *testing.T) {
	client := fake.NewSimpleClientset()
	workload := &metav1.ObjectMeta{Name: "demo", Namespace: "default", UID: "1234", Annotations: map[string]string{"meta.helm.sh/release-name": "shop"}}
	template := corev1.PodTemplateSpec{ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{"app": "demo"}}, Spec: corev1.PodSpec{Containers: []corev1.Container{{Ports: []corev1.ContainerPort{{ContainerPort: 80}}}}}}
	service, err := ReconcilePanelService(t.Context(), client, workload, "Deployment", template)
	require.NoError(t, err)
	require.Equal(t, workload.UID, service.OwnerReferences[0].UID)
	require.Empty(t, getResourceGroupName(service.Labels))
}
