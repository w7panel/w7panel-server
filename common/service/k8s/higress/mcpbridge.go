package higress

import (
	"context"
	"encoding/json"
	"maps"
	"slices"

	"github.com/w7panel/w7panel/common/helper"
	"github.com/w7panel/w7panel/common/service/k8s/user/k3k"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const managedRegistries = "w7panel.com/managed-mcpbridge-registries"

func syncMcpBridge(ctx context.Context, kube client.Client, name, namespace string) error {
	if helper.IsK3kShared() {
		if name == "default" {
			return nil
		}
		return k3k.SyncMcpBridgeHttp(k3k.NewSyncObject(name, namespace))
	}
	return retry.OnError(retry.DefaultRetry, func(err error) bool {
		return apierrors.IsConflict(err) || apierrors.IsAlreadyExists(err)
	}, func() error {
		return reconcileDefaultBridge(ctx, kube)
	})
}

func reconcileDefaultBridge(ctx context.Context, kube client.Client) error {
	key := types.NamespacedName{Namespace: "higress-system", Name: "default"}
	bridge := resourceOfKind(mcpBridgeKind)
	getErr := kube.Get(ctx, key, bridge)
	if err := client.IgnoreNotFound(getErr); err != nil {
		return err
	}
	all := &unstructured.UnstructuredList{}
	all.SetGroupVersionKind(mcpBridgeKind.GroupVersion().WithKind("McpBridgeList"))
	if err := kube.List(ctx, all); err != nil {
		return err
	}
	merged := make(map[string]interface{})
	for _, child := range all.Items {
		if child.GetName() == "default" || !child.GetDeletionTimestamp().IsZero() {
			continue
		}
		registries, _, err := unstructured.NestedSlice(child.Object, "spec", "registries")
		if err != nil {
			return err
		}
		for _, entry := range registries {
			if destination := registryDestination(entry); destination != "" {
				merged[destination] = entry
			}
		}
	}
	previous := make(map[string]bool)
	annotations := bridge.GetAnnotations()
	if stored := annotations[managedRegistries]; stored != "" {
		var names []string
		if err := json.Unmarshal([]byte(stored), &names); err != nil {
			return err
		}
		for _, name := range names {
			previous[name] = true
		}
	}
	current, _, err := unstructured.NestedSlice(bridge.Object, "spec", "registries")
	if err != nil {
		return err
	}
	registries := make([]interface{}, 0, len(current)+len(merged))
	for _, entry := range current {
		destination := registryDestination(entry)
		if !previous[destination] && merged[destination] == nil {
			registries = append(registries, entry)
		}
	}
	names := slices.Sorted(maps.Keys(merged))
	for _, name := range names {
		registries = append(registries, merged[name])
	}
	before := bridge.DeepCopy()
	if len(registries) == 0 {
		unstructured.RemoveNestedField(bridge.Object, "spec", "registries")
	} else if err := unstructured.SetNestedSlice(bridge.Object, registries, "spec", "registries"); err != nil {
		return err
	}
	if len(names) == 0 {
		delete(annotations, managedRegistries)
	} else {
		encoded, err := json.Marshal(names)
		if err != nil {
			return err
		}
		if annotations == nil {
			annotations = make(map[string]string, 1)
		}
		annotations[managedRegistries] = string(encoded)
	}
	bridge.SetAnnotations(annotations)
	if apierrors.IsNotFound(getErr) {
		if len(registries) == 0 {
			return nil
		}
		bridge.SetName(key.Name)
		bridge.SetNamespace(key.Namespace)
		return kube.Create(ctx, bridge)
	}
	if equality.Semantic.DeepEqual(before.Object, bridge.Object) {
		return nil
	}
	return kube.Patch(ctx, bridge, client.MergeFromWithOptions(before, client.MergeFromWithOptimisticLock{}))
}

func registryDestination(entry interface{}) string {
	registry, _ := entry.(map[string]interface{})
	name, _ := registry["name"].(string)
	if name == "" {
		return ""
	}
	registryType, _ := registry["type"].(string)
	return name + "." + registryType
}
