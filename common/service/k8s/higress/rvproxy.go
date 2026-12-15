package higress

import (
	"context"
	"fmt"

	"github.com/rancher/k3k/k3k-kubelet/translate"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/handler"
)

const (
	rvProxyFinalizer = "w7panel.com/rvproxy"
	rvProxyUID       = "w7panel.com/rvproxy-uid"
	legacyBridgeUID  = "w7panel.com/legacy-mcpbridge-uid"
)

var (
	rvProxyKind   = schema.GroupVersionKind{Group: "w7panel.com", Version: "v1alpha1", Kind: "RvProxy"}
	mcpBridgeKind = schema.GroupVersionKind{Group: "networking.higress.io", Version: "v1", Kind: "McpBridge"}
)

func setupRvProxy(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).Named("rvproxy").
		For(resourceOfKind(rvProxyKind)).
		Watches(resourceOfKind(mcpBridgeKind), &handler.EnqueueRequestForObject{}).
		Complete(&rvProxyReconciler{Client: mgr.GetClient()})
}

type rvProxyReconciler struct{ client.Client }

func resourceOfKind(kind schema.GroupVersionKind) *unstructured.Unstructured {
	obj := &unstructured.Unstructured{}
	obj.SetGroupVersionKind(kind)
	return obj
}

func (r *rvProxyReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	if req.Name == "default" {
		return ctrl.Result{}, nil
	}
	proxy, bridge := resourceOfKind(rvProxyKind), resourceOfKind(mcpBridgeKind)
	proxyErr := r.Get(ctx, req.NamespacedName, proxy)
	if err := client.IgnoreNotFound(proxyErr); err != nil {
		return ctrl.Result{}, err
	}
	bridgeErr := r.Get(ctx, req.NamespacedName, bridge)
	if err := client.IgnoreNotFound(bridgeErr); err != nil {
		return ctrl.Result{}, err
	}
	if proxyErr != nil {
		if bridgeErr != nil || !canMigrateBridge(bridge) {
			return ctrl.Result{}, nil
		}
		proxy.SetName(bridge.GetName())
		proxy.SetNamespace(bridge.GetNamespace())
		proxy.SetAnnotations(map[string]string{legacyBridgeUID: string(bridge.GetUID())})
		controllerutil.AddFinalizer(proxy, rvProxyFinalizer)
		registries, _, _ := unstructured.NestedSlice(bridge.Object, "spec", "registries")
		if err := unstructured.SetNestedSlice(proxy.Object, registries, "spec", "registries"); err != nil {
			return ctrl.Result{}, err
		}
		return ctrl.Result{}, r.Create(ctx, proxy)
	}
	owned := bridgeErr == nil && bridge.GetAnnotations()[translate.ResourceNameAnnotation] == "" && bridge.GetAnnotations()[rvProxyUID] == string(proxy.GetUID())
	adoptable := bridgeErr == nil && proxy.GetAnnotations()[legacyBridgeUID] == string(bridge.GetUID()) && canMigrateBridge(bridge)
	if !proxy.GetDeletionTimestamp().IsZero() {
		if !controllerutil.ContainsFinalizer(proxy, rvProxyFinalizer) {
			return ctrl.Result{}, nil
		}
		if owned || adoptable {
			if err := r.deleteProjection(ctx, bridge); err != nil {
				return ctrl.Result{}, err
			}
		}
		controllerutil.RemoveFinalizer(proxy, rvProxyFinalizer)
		return ctrl.Result{}, r.Update(ctx, proxy)
	}
	if bridgeErr == nil && !owned && !adoptable {
		return ctrl.Result{}, fmt.Errorf("McpBridge %s already exists without a matching RvProxy association", req.NamespacedName)
	}
	if controllerutil.AddFinalizer(proxy, rvProxyFinalizer) {
		if err := r.Update(ctx, proxy); err != nil {
			return ctrl.Result{}, err
		}
	}
	registries, _, err := unstructured.NestedSlice(proxy.Object, "spec", "registries")
	if err != nil {
		return ctrl.Result{}, err
	}
	before := bridge.DeepCopy()
	if err := unstructured.SetNestedSlice(bridge.Object, registries, "spec", "registries"); err != nil {
		return ctrl.Result{}, err
	}
	annotations := bridge.GetAnnotations()
	if annotations == nil {
		annotations = make(map[string]string, 1)
	}
	annotations[rvProxyUID] = string(proxy.GetUID())
	bridge.SetAnnotations(annotations)
	if apierrors.IsNotFound(bridgeErr) {
		bridge.SetName(proxy.GetName())
		bridge.SetNamespace(proxy.GetNamespace())
		return ctrl.Result{}, r.Create(ctx, bridge)
	}
	if equality.Semantic.DeepEqual(before.Object, bridge.Object) {
		return ctrl.Result{}, nil
	}
	return ctrl.Result{}, r.Patch(ctx, bridge, client.MergeFromWithOptions(before, client.MergeFromWithOptimisticLock{}))
}

func canMigrateBridge(bridge *unstructured.Unstructured) bool {
	annotations := bridge.GetAnnotations()
	if !bridge.GetDeletionTimestamp().IsZero() || annotations[rvProxyUID] != "" || annotations[translate.ResourceNameAnnotation] != "" {
		return false
	}
	registries, _, err := unstructured.NestedSlice(bridge.Object, "spec", "registries")
	if err != nil || len(registries) == 0 {
		return false
	}
	for _, entry := range registries {
		registry, ok := entry.(map[string]interface{})
		if !ok || (registry["type"] != "dns" && registry["type"] != "static") {
			return false
		}
	}
	return true
}

func (r *rvProxyReconciler) deleteProjection(ctx context.Context, bridge *unstructured.Unstructured) error {
	spec, _, err := unstructured.NestedMap(bridge.Object, "spec")
	if err != nil {
		return err
	}
	delete(spec, "registries")
	if len(spec) != 0 {
		before := bridge.DeepCopy()
		unstructured.RemoveNestedField(bridge.Object, "spec", "registries")
		annotations := bridge.GetAnnotations()
		delete(annotations, rvProxyUID)
		bridge.SetAnnotations(annotations)
		return r.Patch(ctx, bridge, client.MergeFromWithOptions(before, client.MergeFromWithOptimisticLock{}))
	}
	uid, version := bridge.GetUID(), bridge.GetResourceVersion()
	return client.IgnoreNotFound(r.Delete(ctx, bridge, client.Preconditions{UID: &uid, ResourceVersion: &version}))
}
