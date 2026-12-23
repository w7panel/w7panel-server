package appgroup

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	appv1 "github.com/w7panel/w7panel/k8s/pkg/apis/appgroup/v1alpha1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/fake"
)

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
