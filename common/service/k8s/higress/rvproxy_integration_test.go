package higress

import (
	"context"
	"io"
	"os"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/apimachinery/pkg/util/yaml"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
	"sigs.k8s.io/controller-runtime/pkg/metrics/server"
)

func TestRvProxyKubernetesLifecycle(t *testing.T) {
	assets := os.Getenv("KUBEBUILDER_ASSETS")
	if assets == "" {
		t.Skip("set KUBEBUILDER_ASSETS to run with an isolated API server")
	}
	t.Setenv("USE_EXISTING_CLUSTER", "false")
	environment := &envtest.Environment{BinaryAssetsDirectory: assets}
	environment.ControlPlane.GetAPIServer().Configure().Append("advertise-address", "127.0.0.1")
	config, err := environment.Start()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := environment.Stop(); err != nil {
			t.Error(err)
		}
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	kube, err := client.New(config, client.Options{})
	if err != nil {
		t.Fatal(err)
	}
	for _, namespace := range []string{"apps", "higress-system"} {
		if err := kube.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: namespace}}); err != nil {
			t.Fatal(err)
		}
	}
	mgr, err := ctrl.NewManager(config, ctrl.Options{Metrics: server.Options{BindAddress: "0"}})
	if err != nil {
		t.Fatal(err)
	}
	if err := SetupControllers(mgr); err != nil {
		t.Fatal(err)
	}
	stopped := make(chan error, 1)
	go func() { stopped <- mgr.Start(ctx) }()
	defer func() {
		cancel()
		if err := <-stopped; err != nil {
			t.Error(err)
		}
	}()
	select {
	case <-mgr.Elected():
	case <-time.After(5 * time.Second):
		t.Fatal("manager startup waited for gateway CRDs")
	}
	if _, err := envtest.InstallCRDs(config, envtest.CRDInstallOptions{CRDs: []*apiextensionsv1.CustomResourceDefinition{
		rvTestCRD(t, "w7panel.com_rvproxies.yaml", "rvproxies.w7panel.com"),
		rvTestCRD(t, "higress2.0.4.yaml", "mcpbridges.networking.higress.io"),
	}}); err != nil {
		t.Fatal(err)
	}
	create := func(kind schema.GroupVersionKind, name, registryType string) *unstructured.Unstructured {
		obj := rvFixture(t, kind, "apps", name, registryType)
		obj.SetUID("")
		if err := kube.Create(ctx, obj); err != nil {
			t.Fatal(err)
		}
		return obj
	}
	reserved := rvFixture(t, rvProxyKind, "apps", "default", "dns")
	reserved.SetUID("")
	if err := kube.Create(ctx, reserved); !apierrors.IsInvalid(err) {
		t.Fatalf("reserved name must fail CRD validation, got %v", err)
	}
	legacy := create(mcpBridgeKind, "legacy", "dns")
	newProxy := create(rvProxyKind, "new", "static")
	migrated := resourceOfKind(rvProxyKind)
	aggregate := resourceOfKind(mcpBridgeKind)
	aggregateKey := client.ObjectKey{Namespace: "higress-system", Name: "default"}
	await := func(condition wait.ConditionWithContextFunc) {
		t.Helper()
		if err := wait.PollUntilContextTimeout(ctx, 100*time.Millisecond, 15*time.Second, true, condition); err != nil {
			t.Fatal(err)
		}
	}
	legacyKey := client.ObjectKeyFromObject(legacy)
	legacyUID := legacy.GetUID()
	await(func(ctx context.Context) (bool, error) {
		if err := kube.Get(ctx, legacyKey, migrated); err != nil {
			return false, client.IgnoreNotFound(err)
		}
		if err := kube.Get(ctx, legacyKey, legacy); err != nil {
			return false, err
		}
		if err := kube.Get(ctx, aggregateKey, aggregate); err != nil {
			return false, client.IgnoreNotFound(err)
		}
		registries, _, err := unstructured.NestedSlice(aggregate.Object, "spec", "registries")
		return legacy.GetAnnotations()[rvProxyUID] == string(migrated.GetUID()) && len(registries) == 2, err
	})
	if legacy.GetUID() != legacyUID {
		t.Fatal("legacy bridge was replaced instead of adopted")
	}
	verifyRegistries(t, legacy, "upstream.test", "tls.upstream.test")
	registries, _, err := unstructured.NestedSlice(migrated.Object, "spec", "registries")
	if err != nil {
		t.Fatal(err)
	}
	registries[0].(map[string]interface{})["sni"] = "updated.upstream.test"
	if err := unstructured.SetNestedSlice(migrated.Object, registries, "spec", "registries"); err != nil {
		t.Fatal(err)
	}
	if err := kube.Update(ctx, migrated); err != nil {
		t.Fatal(err)
	}
	await(func(ctx context.Context) (bool, error) {
		if err := kube.Get(ctx, aggregateKey, aggregate); err != nil {
			return false, err
		}
		registries, _, err := unstructured.NestedSlice(aggregate.Object, "spec", "registries")
		return len(registries) == 2 && registries[0].(map[string]interface{})["sni"] == "updated.upstream.test", err
	})
	for _, proxy := range []*unstructured.Unstructured{migrated, newProxy} {
		if err := kube.Delete(ctx, proxy); err != nil {
			t.Fatal(err)
		}
	}
	await(func(ctx context.Context) (bool, error) {
		for _, proxy := range []*unstructured.Unstructured{migrated, newProxy} {
			key := client.ObjectKeyFromObject(proxy)
			for _, kind := range []schema.GroupVersionKind{mcpBridgeKind, rvProxyKind} {
				err := kube.Get(ctx, key, resourceOfKind(kind))
				if !apierrors.IsNotFound(err) {
					return false, err
				}
			}
		}
		if err := kube.Get(ctx, aggregateKey, aggregate); err != nil {
			return false, err
		}
		registries, _, err := unstructured.NestedSlice(aggregate.Object, "spec", "registries")
		return len(registries) == 0, err
	})
}

func rvTestCRD(t *testing.T, file, name string) *apiextensionsv1.CustomResourceDefinition {
	t.Helper()
	stream, err := os.Open("../../../../kodata/crds/" + file)
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Close()
	decoder := yaml.NewYAMLOrJSONDecoder(stream, 4096)
	for {
		definition := &apiextensionsv1.CustomResourceDefinition{}
		if err := decoder.Decode(definition); err == io.EOF {
			t.Fatalf("CRD %s not found in %s", name, file)
		} else if err != nil {
			t.Fatal(err)
		}
		if definition.Name == name {
			return definition
		}
	}
}
