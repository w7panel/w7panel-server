package higress

import (
	"context"
	"errors"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
)

func rvFixture(t *testing.T, kind schema.GroupVersionKind, namespace, name, registryType string) *unstructured.Unstructured {
	t.Helper()
	obj := resourceOfKind(kind)
	obj.SetName(name)
	obj.SetNamespace(namespace)
	obj.SetUID(types.UID(kind.Kind + "-" + name))
	if err := unstructured.SetNestedSlice(obj.Object, []interface{}{map[string]interface{}{
		"name": "target-" + name, "type": registryType, "domain": "upstream.test", "protocol": "HTTPS", "sni": "tls.upstream.test",
	}}, "spec", "registries"); err != nil {
		t.Fatal(err)
	}
	return obj
}

func rvTestClient(objects ...client.Object) *fake.ClientBuilder {
	return fake.NewClientBuilder().WithScheme(runtime.NewScheme()).WithObjects(objects...)
}

func TestRvProxyMigratesInPlaceAndRetries(t *testing.T) {
	ctx := context.Background()
	bridge := rvFixture(t, mcpBridgeKind, "apps", "legacy", "dns")
	key := client.ObjectKeyFromObject(bridge)
	failed := errors.New("interrupted projection update")
	patches := 0
	kube := rvTestClient(bridge).WithInterceptorFuncs(interceptor.Funcs{
		Create: func(ctx context.Context, inner client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
			obj.SetUID("imported-proxy")
			return inner.Create(ctx, obj, opts...)
		},
		Patch: func(ctx context.Context, inner client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
			patches++
			if patches == 1 {
				return failed
			}
			return inner.Patch(ctx, obj, patch, opts...)
		},
	}).Build()
	reconciler := &rvProxyReconciler{Client: kube}
	request := ctrl.Request{NamespacedName: key}
	for _, want := range []error{nil, failed, nil, nil} {
		if _, err := reconciler.Reconcile(ctx, request); !errors.Is(err, want) {
			t.Fatalf("reconcile: got %v, want %v", err, want)
		}
	}
	if patches != 2 {
		t.Fatalf("repeat reconcile must not rewrite the bridge; got %d patches", patches)
	}
	proxy := resourceOfKind(rvProxyKind)
	if err := kube.Get(ctx, key, proxy); err != nil {
		t.Fatal(err)
	}
	if err := kube.Get(ctx, key, bridge); err != nil {
		t.Fatal(err)
	}
	if bridge.GetUID() != "McpBridge-legacy" || bridge.GetAnnotations()[rvProxyUID] != string(proxy.GetUID()) {
		t.Fatalf("legacy bridge replaced or not linked: %v", bridge.Object)
	}
	verifyRegistries(t, bridge, "upstream.test", "tls.upstream.test")
	registries, _, _ := unstructured.NestedSlice(proxy.Object, "spec", "registries")
	registries[0].(map[string]interface{})["domain"] = "changed.test"
	if err := unstructured.SetNestedSlice(proxy.Object, registries, "spec", "registries"); err != nil {
		t.Fatal(err)
	}
	if err := kube.Update(ctx, proxy); err != nil {
		t.Fatal(err)
	}
	if _, err := reconciler.Reconcile(ctx, request); err != nil {
		t.Fatal(err)
	}
	if err := kube.Get(ctx, key, bridge); err != nil {
		t.Fatal(err)
	}
	verifyRegistries(t, bridge, "changed.test", "tls.upstream.test")
	if err := kube.Delete(ctx, proxy); err != nil {
		t.Fatal(err)
	}
	for repeat := 0; repeat < 2; repeat++ {
		if _, err := reconciler.Reconcile(ctx, request); err != nil {
			t.Fatal(err)
		}
	}
	for _, obj := range []client.Object{proxy, bridge} {
		if err := kube.Get(ctx, key, obj); !apierrors.IsNotFound(err) {
			t.Fatalf("deleted resources must not reappear: %v", err)
		}
	}
}

func TestRvProxyCreatesProjectionAndSkipsIneligibleBridges(t *testing.T) {
	ctx := context.Background()
	proxy := rvFixture(t, rvProxyKind, "apps", "new", "static")
	defaultBridge := rvFixture(t, mcpBridgeKind, "apps", "default", "dns")
	mixed := rvFixture(t, mcpBridgeKind, "apps", "mixed", "dns")
	registries, _, _ := unstructured.NestedSlice(mixed.Object, "spec", "registries")
	if err := unstructured.SetNestedSlice(mixed.Object, append(registries, map[string]interface{}{"type": "nacos"}), "spec", "registries"); err != nil {
		t.Fatal(err)
	}
	translated := rvFixture(t, mcpBridgeKind, "apps", "translated", "dns")
	translated.SetAnnotations(map[string]string{"k3k.io/name": "tenant"})
	kube := rvTestClient(proxy, defaultBridge, mixed, translated).Build()
	reconciler := &rvProxyReconciler{Client: kube}
	for _, obj := range []client.Object{proxy, defaultBridge, mixed, translated} {
		if _, err := reconciler.Reconcile(ctx, ctrl.Request{NamespacedName: client.ObjectKeyFromObject(obj)}); err != nil {
			t.Fatal(err)
		}
	}
	bridge := resourceOfKind(mcpBridgeKind)
	if err := kube.Get(ctx, client.ObjectKeyFromObject(proxy), bridge); err != nil {
		t.Fatal(err)
	}
	if bridge.GetAnnotations()[rvProxyUID] != string(proxy.GetUID()) {
		t.Fatalf("missing projection association: %v", bridge.Object)
	}
	for _, name := range []string{"default", "mixed", "translated"} {
		if err := kube.Get(ctx, client.ObjectKey{Namespace: "apps", Name: name}, resourceOfKind(rvProxyKind)); !apierrors.IsNotFound(err) {
			t.Fatalf("unexpected migration for %s: %v", name, err)
		}
	}
}

func TestRvProxyDoesNotAdoptSameNameReplacement(t *testing.T) {
	ctx := context.Background()
	proxy := rvFixture(t, rvProxyKind, "apps", "shared-name", "dns")
	proxy.SetAnnotations(map[string]string{legacyBridgeUID: "original-uid"})
	proxy.SetFinalizers([]string{rvProxyFinalizer})
	bridge := rvFixture(t, mcpBridgeKind, "apps", "shared-name", "static")
	kube := rvTestClient(proxy, bridge).Build()
	reconciler := &rvProxyReconciler{Client: kube}
	request := ctrl.Request{NamespacedName: client.ObjectKeyFromObject(proxy)}
	if _, err := reconciler.Reconcile(ctx, request); err == nil {
		t.Fatal("expected an association conflict")
	}
	if err := kube.Delete(ctx, proxy); err != nil {
		t.Fatal(err)
	}
	if _, err := reconciler.Reconcile(ctx, request); err != nil {
		t.Fatal(err)
	}
	if err := kube.Get(ctx, request.NamespacedName, bridge); err != nil {
		t.Fatalf("replacement bridge was removed: %v", err)
	}
	if bridge.GetAnnotations()[rvProxyUID] != "" {
		t.Fatalf("replacement bridge was adopted: %v", bridge.Object)
	}
}

func TestDefaultBridgePreservesUnmanagedConfigOnProjectionDelete(t *testing.T) {
	ctx := context.Background()
	bridge := rvFixture(t, mcpBridgeKind, "higress-system", "default", "dns")
	if err := unstructured.SetNestedSlice(bridge.Object, []interface{}{map[string]interface{}{"name": "http-proxy"}}, "spec", "proxies"); err != nil {
		t.Fatal(err)
	}
	child := rvFixture(t, mcpBridgeKind, "apps", "child", "dns")
	kube := rvTestClient(bridge, child).Build()
	if err := reconcileDefaultBridge(ctx, kube); err != nil {
		t.Fatal(err)
	}
	if err := kube.Get(ctx, client.ObjectKeyFromObject(bridge), bridge); err != nil {
		t.Fatal(err)
	}
	registries, _, _ := unstructured.NestedSlice(bridge.Object, "spec", "registries")
	if len(registries) != 2 || registries[1].(map[string]interface{})["sni"] != "tls.upstream.test" {
		t.Fatalf("missing merged registry or SNI: %v", registries)
	}
	if err := kube.Delete(ctx, child); err != nil {
		t.Fatal(err)
	}
	if err := reconcileDefaultBridge(ctx, kube); err != nil {
		t.Fatal(err)
	}
	if err := kube.Get(ctx, client.ObjectKeyFromObject(bridge), bridge); err != nil {
		t.Fatal(err)
	}
	verifyRegistries(t, bridge, "upstream.test", "tls.upstream.test")
	if proxies, _, _ := unstructured.NestedSlice(bridge.Object, "spec", "proxies"); len(proxies) != 1 {
		t.Fatalf("unmanaged McpBridge fields were removed: %v", bridge.Object)
	}
}

func verifyRegistries(t *testing.T, bridge *unstructured.Unstructured, domain, sni string) {
	t.Helper()
	registries, _, err := unstructured.NestedSlice(bridge.Object, "spec", "registries")
	if err != nil || len(registries) != 1 {
		t.Fatalf("want one registry: %v, %v", registries, err)
	}
	registry := registries[0].(map[string]interface{})
	if registry["domain"] != domain || registry["sni"] != sni {
		t.Fatalf("registry domain or SNI mismatch: %v", registry)
	}
}
