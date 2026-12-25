package ingress

import (
	"context"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func testTLSClient(t *testing.T, objects ...runtime.Object) *fake.ClientBuilder {
	t.Helper()
	scheme := runtime.NewScheme()
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := networkingv1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	scheme.AddKnownTypeWithName(tlsRouteGVK, &unstructured.Unstructured{})
	scheme.AddKnownTypeWithName(tlsRouteGVK.GroupVersion().WithKind("TLSRouteList"), &unstructured.UnstructuredList{})
	scheme.AddKnownTypeWithName(gatewayGVK, &unstructured.Unstructured{})
	return fake.NewClientBuilder().WithScheme(scheme).WithRuntimeObjects(objects...)
}

func testIngress() *networkingv1.Ingress {
	return &networkingv1.Ingress{
		ObjectMeta: metav1.ObjectMeta{Name: "app", Namespace: "test", UID: types.UID("12345678"), Annotations: map[string]string{
			TLSRouteAnnotation: "passthrough", TLSServiceAnnotation: "stale", TLSPortAnnotation: "1234",
		}},
		Spec: networkingv1.IngressSpec{Rules: []networkingv1.IngressRule{{Host: "app.example.com", IngressRuleValue: networkingv1.IngressRuleValue{HTTP: &networkingv1.HTTPIngressRuleValue{Paths: []networkingv1.HTTPIngressPath{{Path: "/", Backend: networkingv1.IngressBackend{Service: &networkingv1.IngressServiceBackend{Name: "backend", Port: networkingv1.ServiceBackendPort{Number: 8443}}}}}}}}}},
	}
}

func testGateway() *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "gateway.networking.k8s.io/v1", "kind": "Gateway",
		"metadata": map[string]interface{}{"name": "gateway", "namespace": "higress-system"},
		"spec":     map[string]interface{}{"listeners": []interface{}{map[string]interface{}{"name": "tls", "protocol": "TLS", "tls": map[string]interface{}{"mode": "Passthrough"}}}},
	}}
}

func TestSyncTLSRouteAndDelete(t *testing.T) {
	ctx := context.Background()
	ing := testIngress()
	service := &corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: "backend", Namespace: "test"}, Spec: corev1.ServiceSpec{Ports: []corev1.ServicePort{{Port: 8443}}}}
	client := testTLSClient(t, ing, service, testGateway()).Build()
	if err := SyncTLSRoute(ctx, client, ing); err != nil {
		t.Fatal(err)
	}
	route := &unstructured.Unstructured{}
	route.SetGroupVersionKind(tlsRouteGVK)
	if err := client.Get(ctx, types.NamespacedName{Namespace: "test", Name: TLSRouteName(ing)}, route); err != nil {
		t.Fatal(err)
	}
	hosts, _, _ := unstructured.NestedStringSlice(route.Object, "spec", "hostnames")
	if len(hosts) != 1 || hosts[0] != "app.example.com" {
		t.Fatalf("unexpected hostnames: %v", hosts)
	}
	refs, _, _ := unstructured.NestedSlice(route.Object, "spec", "rules")
	backend := refs[0].(map[string]interface{})["backendRefs"].([]interface{})[0].(map[string]interface{})
	if backend["name"] != "backend" || backend["port"] != int64(8443) {
		t.Fatalf("route did not use Ingress backend: %v", backend)
	}
	ing.Annotations[TLSRouteAnnotation] = "termination"
	if err := SyncTLSRoute(ctx, client, ing); err != nil {
		t.Fatal(err)
	}
	if err := client.Get(ctx, types.NamespacedName{Namespace: "test", Name: TLSRouteName(ing)}, route); err == nil {
		t.Fatal("TLSRoute still exists")
	}
}

func TestPassthroughAnnotationMigrationPreservesRouteAndCertificate(t *testing.T) {
	ctx := t.Context()
	ing := testIngress()
	service := &corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: "backend", Namespace: "test"}, Spec: corev1.ServiceSpec{Ports: []corev1.ServicePort{{Port: 8443}}}}
	client := testTLSClient(t, ing, service, testGateway()).Build()
	if err := SyncTLSRoute(ctx, client, ing); err != nil {
		t.Fatal(err)
	}
	delete(ing.Annotations, TLSRouteAnnotation)
	ing.Annotations["w7panel.com/tls-route"] = "passthrough"
	ing.Annotations[tlsRestoreAnnotation] = `{"tls":[{"secretName":"original"}],"annotations":{"cert-manager.io/cluster-issuer":"issuer"}}`

	migrated := ing.DeepCopy()
	migrated.Annotations[TLSRouteAnnotation] = ing.Annotations["w7panel.com/tls-route"]
	if err := PrepareTLSIngress(migrated, ing); err != nil {
		t.Fatal(err)
	}
	if migrated.Annotations[tlsRestoreAnnotation] != ing.Annotations[tlsRestoreAnnotation] {
		t.Fatal("adding the route annotation overwrote the certificate backup")
	}
	OnUpdate(client, ing, migrated)
	edited := migrated.DeepCopy()
	edited.Annotations["example.org/comment"] = "edited"
	OnUpdate(client, migrated, edited)
	route := &unstructured.Unstructured{}
	route.SetGroupVersionKind(tlsRouteGVK)
	if err := client.Get(ctx, types.NamespacedName{Namespace: ing.Namespace, Name: TLSRouteName(ing)}, route); err != nil {
		t.Fatal(err)
	}
	disabled := edited.DeepCopy()
	disabled.Annotations[TLSRouteAnnotation] = "termination"
	if err := PrepareTLSIngress(disabled, edited); err != nil {
		t.Fatal(err)
	}
	if len(disabled.Spec.TLS) != 1 || disabled.Spec.TLS[0].SecretName != "original" || disabled.Annotations["cert-manager.io/cluster-issuer"] != "issuer" {
		t.Fatalf("certificate was not restored: %+v", disabled)
	}
}

func TestSyncTLSRouteReplacesManagedRoute(t *testing.T) {
	ctx := context.Background()
	ing := testIngress()
	old := testIngress()
	old.Name, old.UID = "old", types.UID("old-uid")
	old.Annotations[tlsRestoreAnnotation] = `{"tls":[],"annotations":{}}`
	oldRoute := &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "gateway.networking.k8s.io/v1", "kind": "TLSRoute",
		"metadata": map[string]interface{}{
			"name": TLSRouteName(old), "namespace": "test",
			"labels":          map[string]interface{}{managedTLSRouteLabel: "true"},
			"ownerReferences": []interface{}{map[string]interface{}{"apiVersion": "networking.k8s.io/v1", "kind": "Ingress", "name": old.Name, "uid": string(old.UID)}},
		},
		"spec": map[string]interface{}{"hostnames": []interface{}{"app.example.com"}, "parentRefs": []interface{}{map[string]interface{}{"name": "gateway", "namespace": "higress-system", "sectionName": "tls"}}},
	}}
	service := &corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: "backend", Namespace: "test"}, Spec: corev1.ServiceSpec{Ports: []corev1.ServicePort{{Port: 8443}}}}
	client := testTLSClient(t, ing, old, service, oldRoute, testGateway()).Build()
	if err := SyncTLSRoute(ctx, client, ing); err != nil {
		t.Fatal(err)
	}
	if err := client.Get(ctx, types.NamespacedName{Namespace: "test", Name: TLSRouteName(old)}, oldRoute); err == nil {
		t.Fatal("old managed TLSRoute still exists")
	}
	if err := client.Get(ctx, types.NamespacedName{Namespace: "test", Name: old.Name}, old); err != nil || old.Annotations[TLSRouteAnnotation] != "termination" {
		t.Fatalf("old Ingress was not demoted: %v, %+v", err, old.Annotations)
	}
}

func TestSyncTLSRouteReplacesManagedChildRoute(t *testing.T) {
	ctx := context.Background()
	ing := testIngress()
	old := testIngress()
	old.Name, old.UID = "root-child", types.UID("child-uid")
	old.Labels = map[string]string{"w7.cc/ingress-rootname": "root"}
	root := &networkingv1.Ingress{ObjectMeta: metav1.ObjectMeta{Name: "root", Namespace: "test", Annotations: map[string]string{
		"w7.cc/child-hosts": `[{"name":"child","host":"app.example.com","tlsRoute":"passthrough","autoSsl":false,"tlsRestore":"{\"autoSsl\":true}"}]`,
	}}}
	oldRoute := &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "gateway.networking.k8s.io/v1", "kind": "TLSRoute",
		"metadata": map[string]interface{}{
			"name": TLSRouteName(old), "namespace": "test", "labels": map[string]interface{}{managedTLSRouteLabel: "true"},
			"ownerReferences": []interface{}{map[string]interface{}{"apiVersion": "networking.k8s.io/v1", "kind": "Ingress", "name": old.Name, "uid": string(old.UID)}},
		},
		"spec": map[string]interface{}{"hostnames": []interface{}{"app.example.com"}, "parentRefs": []interface{}{map[string]interface{}{"name": "gateway", "namespace": "higress-system", "sectionName": "tls"}}},
	}}
	service := &corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: "backend", Namespace: "test"}, Spec: corev1.ServiceSpec{Ports: []corev1.ServicePort{{Port: 8443}}}}
	client := testTLSClient(t, ing, old, root, service, oldRoute, testGateway()).Build()
	if err := SyncTLSRoute(ctx, client, ing); err != nil {
		t.Fatal(err)
	}
	if err := client.Get(ctx, types.NamespacedName{Namespace: "test", Name: "root"}, root); err != nil || !strings.Contains(root.Annotations["w7.cc/child-hosts"], `"tlsRoute":"termination"`) {
		t.Fatalf("parent annotation was not updated: %v, %+v", err, root.Annotations)
	}
}

func TestTLSRouteResolvesNamedBackendPort(t *testing.T) {
	ing := testIngress()
	ing.Spec.Rules[0].HTTP.Paths[0].Backend.Service.Port = networkingv1.ServiceBackendPort{Name: "https"}
	service := &corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: "backend", Namespace: "test"},
		Spec: corev1.ServiceSpec{Ports: []corev1.ServicePort{{Name: "https", Port: 8443, Protocol: corev1.ProtocolTCP}}}}
	client := testTLSClient(t, service).Build()
	name, port, err := ingressTLSBackend(t.Context(), client, ing)
	if err != nil || name != "backend" || port != 8443 {
		t.Fatalf("unexpected TLS backend %s:%d: %v", name, port, err)
	}
}

func TestTLSRouteRejectsDifferentPathBackends(t *testing.T) {
	ing := testIngress()
	ing.Spec.Rules[0].HTTP.Paths = append(ing.Spec.Rules[0].HTTP.Paths, networkingv1.HTTPIngressPath{
		Path: "/other", Backend: networkingv1.IngressBackend{Service: &networkingv1.IngressServiceBackend{Name: "other", Port: networkingv1.ServiceBackendPort{Number: 8443}}},
	})
	service := &corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: "backend", Namespace: "test"}, Spec: corev1.ServiceSpec{Ports: []corev1.ServicePort{{Port: 8443}}}}
	other := &corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: "other", Namespace: "test"}, Spec: corev1.ServiceSpec{Ports: []corev1.ServicePort{{Port: 8443}}}}
	client := testTLSClient(t, service, other, testGateway()).Build()
	if err := ValidateTLSRoute(context.Background(), client, ing); err == nil || !strings.Contains(err.Error(), "同一个后端") {
		t.Fatalf("expected conflicting backend rejection, got %v", err)
	}
}

func TestValidateTLSRouteRejectsCertificateAndConflict(t *testing.T) {
	ctx := context.Background()
	ing := testIngress()
	service := &corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: "backend", Namespace: "test"}, Spec: corev1.ServiceSpec{Ports: []corev1.ServicePort{{Port: 8443}}}}
	client := testTLSClient(t, service, testGateway()).Build()
	ing.Spec.TLS = []networkingv1.IngressTLS{{Hosts: []string{"app.example.com"}, SecretName: "old"}}
	if err := ValidateTLSRoute(ctx, client, ing); err == nil || !strings.Contains(err.Error(), "证书") {
		t.Fatalf("expected certificate rejection, got %v", err)
	}
	ing.Spec.TLS = nil
	route := &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "gateway.networking.k8s.io/v1", "kind": "TLSRoute",
		"metadata": map[string]interface{}{"name": "foreign", "namespace": "other"},
		"spec":     map[string]interface{}{"hostnames": []interface{}{"app.example.com"}, "parentRefs": []interface{}{map[string]interface{}{"name": "gateway", "namespace": "higress-system", "sectionName": "tls"}}},
	}}
	client = testTLSClient(t, service, route, testGateway()).Build()
	if err := ValidateTLSRoute(ctx, client, ing); err == nil || !strings.Contains(err.Error(), "foreign") {
		t.Fatalf("expected host conflict, got %v", err)
	}
}

func TestPathIngressCertificateFollowsParentMode(t *testing.T) {
	ctx := context.Background()
	root := testIngress()
	child := &networkingv1.Ingress{
		ObjectMeta: metav1.ObjectMeta{Name: "path", Namespace: "test", Labels: map[string]string{"parents": "app"}, Annotations: map[string]string{"cert-manager.io/cluster-issuer": "w7-letsencrypt-prod"}},
		Spec:       networkingv1.IngressSpec{TLS: []networkingv1.IngressTLS{{Hosts: []string{"app.example.com"}, SecretName: "old"}}},
	}
	client := testTLSClient(t, root, child).Build()
	sync := &ingressSync{client: client, ingress: &ingress{root}}
	if err := sync.syncPathCertificates(&networkingv1.IngressList{Items: []networkingv1.Ingress{*child}}); err != nil {
		t.Fatal(err)
	}
	actual := &networkingv1.Ingress{}
	if err := client.Get(ctx, types.NamespacedName{Namespace: "test", Name: "path"}, actual); err != nil {
		t.Fatal(err)
	}
	if len(actual.Spec.TLS) != 0 || actual.Annotations["w7panel.com/tls-restore"] != "" || actual.Annotations["cert-manager.io/cluster-issuer"] != "" {
		t.Fatalf("path certificate was not cleared: %#v", actual)
	}
	root.Annotations[TLSRouteAnnotation] = "termination"
	actual.Annotations = map[string]string{}
	actual.Annotations["w7panel.com/tls-restore"] = `{"tls":[{"secretName":"old"}],"annotations":{"cert-manager.io/cluster-issuer":"w7-letsencrypt-prod"}}`
	if err := client.Update(ctx, actual); err != nil {
		t.Fatal(err)
	}
	if err := sync.syncPathCertificates(&networkingv1.IngressList{Items: []networkingv1.Ingress{*actual}}); err != nil {
		t.Fatal(err)
	}
	if err := client.Get(ctx, types.NamespacedName{Namespace: "test", Name: "path"}, actual); err != nil {
		t.Fatal(err)
	}
	if len(actual.Spec.TLS) != 0 || actual.Annotations["w7panel.com/tls-restore"] != "" || actual.Annotations["cert-manager.io/cluster-issuer"] != "" {
		t.Fatalf("path certificate was unexpectedly restored: %#v", actual)
	}
}

func TestBoundChildCreatesOneTLSRoute(t *testing.T) {
	ctx := context.Background()
	parent := testIngress()
	parent.Labels = map[string]string{}
	clone := parent.DeepCopy()
	clone.Name = "app-child"
	clone.UID = types.UID("child-uid")
	clone.Labels = map[string]string{"w7.cc/ingress-rootname": parent.Name}
	clone.Annotations["w7panel.com/tls-restore"] = "stale"
	service := &corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: "backend", Namespace: "test"}, Spec: corev1.ServiceSpec{Ports: []corev1.ServicePort{{Port: 8443}}}}
	client := testTLSClient(t, clone, service, testGateway()).Build()
	input := parent.DeepCopy()
	input.Name = clone.Name
	child, err := syncIngress(client, input, domain{Name: "child", Host: "child.example.com", TLSRoute: "passthrough"}, "", parent.Name)
	if err != nil {
		t.Fatal(err)
	}
	if len(child.Spec.TLS) != 0 || child.Annotations[TLSRouteAnnotation] != "passthrough" || child.Annotations["w7panel.com/tls-restore"] != "" {
		t.Fatalf("bound child has certificate termination: %#v", child)
	}
	route := &unstructured.Unstructured{}
	route.SetGroupVersionKind(tlsRouteGVK)
	if err := client.Get(ctx, types.NamespacedName{Namespace: "test", Name: TLSRouteName(child)}, route); err != nil {
		t.Fatal(err)
	}
	hosts, _, _ := unstructured.NestedStringSlice(route.Object, "spec", "hostnames")
	if len(hosts) != 1 || hosts[0] != "child.example.com" {
		t.Fatalf("unexpected route host: %v", hosts)
	}
	child, err = syncIngress(client, input, domain{Name: "child", Host: "child.example.com", AutoSsl: true}, "", parent.Name)
	if err != nil {
		t.Fatal(err)
	}
	if len(child.Spec.TLS) != 1 || child.Spec.TLS[0].SecretName != "child-example-com-tls-secret" || child.Annotations["cert-manager.io/cluster-issuer"] != "w7-letsencrypt-prod" || child.Annotations["w7panel.com/tls-restore"] != "" {
		t.Fatalf("bound child did not use new automatic SSL configuration: %#v", child)
	}
}
