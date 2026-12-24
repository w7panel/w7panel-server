package ingress

import (
	"context"
	"encoding/json"
	"fmt"

	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	sigclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"strings"
)

const (
	TLSRouteAnnotation   = "addon.w7panel.com/tls-route"
	TLSServiceAnnotation = "w7panel.com/tls-service"
	TLSPortAnnotation    = "w7panel.com/tls-port"
	managedTLSRouteLabel = "w7panel.com/managed-tls-route"
)

var tlsRouteGVK = schema.GroupVersionKind{Group: "gateway.networking.k8s.io", Version: "v1", Kind: "TLSRoute"}
var gatewayGVK = schema.GroupVersionKind{Group: "gateway.networking.k8s.io", Version: "v1", Kind: "Gateway"}

func TLSRouteName(ing *networkingv1.Ingress) string {
	return "w7-tls-" + string(ing.UID)
}

func tlsRouteList() *unstructured.UnstructuredList {
	list := &unstructured.UnstructuredList{}
	list.SetGroupVersionKind(tlsRouteGVK.GroupVersion().WithKind("TLSRouteList"))
	return list
}

func TLSRouteConflict(ctx context.Context, client sigclient.Client, host, namespace, name string) (string, error) {
	list := tlsRouteList()
	if err := client.List(ctx, list); err != nil {
		return "", err
	}
	managed := 0
	for _, route := range list.Items {
		parents, _, _ := unstructured.NestedSlice(route.Object, "spec", "parentRefs")
		attached := false
		for _, entry := range parents {
			parent, ok := entry.(map[string]interface{})
			if ok && parent["name"] == "gateway" && (parent["namespace"] == "higress-system" || (parent["namespace"] == nil && route.GetNamespace() == "higress-system")) && (parent["sectionName"] == nil || parent["sectionName"] == "tls") {
				attached = true
			}
		}
		if !attached {
			continue
		}
		hosts, _, _ := unstructured.NestedStringSlice(route.Object, "spec", "hostnames")
		for _, current := range hosts {
			if current != host || (route.GetNamespace() == namespace && route.GetName() == name) {
				continue
			}
			if route.GetNamespace() == namespace && route.GetLabels()[managedTLSRouteLabel] == "true" && ingressOwner(&route) != "" {
				old := &networkingv1.Ingress{}
				if err := client.Get(ctx, sigclient.ObjectKey{Namespace: namespace, Name: ingressOwner(&route)}, old); err != nil {
					return "", fmt.Errorf("TLSRoute %s/%s 的 Ingress 归属不可用: %w", namespace, route.GetName(), err)
				}
				if rootName := old.Labels["w7.cc/ingress-rootname"]; rootName != "" {
					root := &networkingv1.Ingress{}
					if err := client.Get(ctx, sigclient.ObjectKey{Namespace: namespace, Name: rootName}, root); err != nil {
						return "", fmt.Errorf("TLSRoute %s/%s 的父域名不可用: %w", namespace, route.GetName(), err)
					}
				}
				managed++
				continue
			}
			return fmt.Sprintf("host %s 已被 TLSRoute %s/%s 使用", host, route.GetNamespace(), route.GetName()), nil
		}
	}
	if managed > 1 {
		return fmt.Sprintf("host %s 存在多个面板托管 TLSRoute", host), nil
	}
	return "", nil
}

func ingressOwner(route *unstructured.Unstructured) string {
	for _, owner := range route.GetOwnerReferences() {
		if owner.Kind == "Ingress" {
			return owner.Name
		}
	}
	return ""
}

func ValidateTLSRoute(ctx context.Context, client sigclient.Client, ing *networkingv1.Ingress) error {
	mode := ing.Annotations[TLSRouteAnnotation]
	if mode != "" && mode != "termination" && mode != "passthrough" {
		return fmt.Errorf("SSL 路由模式无效: %s", mode)
	}
	if mode != "passthrough" {
		return nil
	}
	if len(ing.Spec.Rules) != 1 || ing.Spec.Rules[0].Host == "" {
		return fmt.Errorf("SSL 透传需要单个明确的域名")
	}
	if len(ing.Spec.TLS) != 0 || ing.Annotations["cert-manager.io/cluster-issuer"] != "" || ing.Annotations["cert-manager.io/issuer"] != "" || ing.Annotations["cert-manager.io/renew-before"] != "" || ing.Annotations["w7.cc/dns-profile"] != "" || ing.Annotations["w7.cc/dns-grant"] != "" {
		return fmt.Errorf("SSL 透传不能同时配置 Ingress 证书或签发器")
	}
	if _, _, err := ingressTLSBackend(ctx, client, ing); err != nil {
		return err
	}
	gateway := &unstructured.Unstructured{}
	gateway.SetGroupVersionKind(gatewayGVK)
	if err := client.Get(ctx, sigclient.ObjectKey{Namespace: "higress-system", Name: "gateway"}, gateway); err != nil {
		return fmt.Errorf("SSL 透传 Gateway 不可用: %w", err)
	}
	listeners, _, _ := unstructured.NestedSlice(gateway.Object, "spec", "listeners")
	listenerReady := false
	for _, entry := range listeners {
		listener, ok := entry.(map[string]interface{})
		if !ok || listener["name"] != "tls" || listener["protocol"] != "TLS" {
			continue
		}
		tls, _ := listener["tls"].(map[string]interface{})
		listenerReady = tls["mode"] == "Passthrough"
	}
	if !listenerReady {
		return fmt.Errorf("Gateway 缺少 tls 透传 Listener")
	}
	conflict, err := TLSRouteConflict(ctx, client, ing.Spec.Rules[0].Host, ing.Namespace, TLSRouteName(ing))
	if err != nil {
		return err
	}
	if conflict != "" {
		return fmt.Errorf("%s", conflict)
	}
	return nil
}

func SyncTLSRoute(ctx context.Context, client sigclient.Client, ing *networkingv1.Ingress) error {
	name := TLSRouteName(ing)
	if name == "w7-tls-" {
		return nil
	}
	if ing.Annotations[TLSRouteAnnotation] != "passthrough" {
		return DeleteTLSRoute(ctx, client, ing)
	}
	if err := ValidateTLSRoute(ctx, client, ing); err != nil {
		return err
	}
	service, port, err := ingressTLSBackend(ctx, client, ing)
	if err != nil {
		return err
	}
	route := &unstructured.Unstructured{}
	route.SetGroupVersionKind(tlsRouteGVK)
	route.SetName(name)
	route.SetNamespace(ing.Namespace)
	op, err := controllerutil.CreateOrUpdate(ctx, client, route, func() error {
		labels := route.GetLabels()
		if labels == nil {
			labels = map[string]string{}
		}
		if len(labels) > 0 && labels[managedTLSRouteLabel] != "true" {
			return fmt.Errorf("TLSRoute %s/%s 不由面板管理", ing.Namespace, name)
		}
		labels[managedTLSRouteLabel] = "true"
		route.SetLabels(labels)
		route.SetOwnerReferences(nil)
		if err := controllerutil.SetControllerReference(ing, route, client.Scheme()); err != nil {
			return err
		}
		return unstructured.SetNestedField(route.Object, map[string]interface{}{
			"hostnames":  []interface{}{ing.Spec.Rules[0].Host},
			"parentRefs": []interface{}{map[string]interface{}{"name": "gateway", "namespace": "higress-system", "sectionName": "tls"}},
			"rules":      []interface{}{map[string]interface{}{"backendRefs": []interface{}{map[string]interface{}{"name": service, "port": int64(port)}}}},
		}, "spec")
	})
	if err != nil {
		return err
	}
	if err := replaceManagedTLSRoute(ctx, client, ing); err != nil {
		if op == controllerutil.OperationResultCreated {
			_ = client.Delete(ctx, route)
		}
		return err
	}
	return nil
}

func replaceManagedTLSRoute(ctx context.Context, client sigclient.Client, ing *networkingv1.Ingress) error {
	list := tlsRouteList()
	if err := client.List(ctx, list); err != nil {
		return err
	}
	for i := range list.Items {
		oldRoute := &list.Items[i]
		if oldRoute.GetNamespace() != ing.Namespace || oldRoute.GetName() == TLSRouteName(ing) || oldRoute.GetLabels()[managedTLSRouteLabel] != "true" {
			continue
		}
		parents, _, _ := unstructured.NestedSlice(oldRoute.Object, "spec", "parentRefs")
		attached := false
		for _, entry := range parents {
			parent, ok := entry.(map[string]interface{})
			attached = attached || ok && parent["name"] == "gateway" && parent["namespace"] == "higress-system" && parent["sectionName"] == "tls"
		}
		hosts, _, _ := unstructured.NestedStringSlice(oldRoute.Object, "spec", "hostnames")
		if !attached || len(hosts) == 0 || hosts[0] != ing.Spec.Rules[0].Host {
			continue
		}
		old := &networkingv1.Ingress{}
		if err := client.Get(ctx, sigclient.ObjectKey{Namespace: ing.Namespace, Name: ingressOwner(oldRoute)}, old); err != nil {
			return err
		}
		if old.Name == ing.Name {
			return client.Delete(ctx, oldRoute)
		}
		if rootName := old.Labels["w7.cc/ingress-rootname"]; rootName != "" {
			root := &networkingv1.Ingress{}
			if err := client.Get(ctx, sigclient.ObjectKey{Namespace: ing.Namespace, Name: rootName}, root); err != nil {
				return err
			}
			var children []map[string]json.RawMessage
			if err := json.Unmarshal([]byte(root.Annotations["w7.cc/child-hosts"]), &children); err != nil {
				return err
			}
			name := strings.TrimPrefix(old.Name, rootName+"-")
			found := false
			for _, child := range children {
				if childString(child, "name") == name {
					child["tlsRoute"] = json.RawMessage(`"termination"`)
					found = true
					break
				}
			}
			if !found {
				return fmt.Errorf("TLSRoute %s/%s 的子域名配置不存在", ing.Namespace, oldRoute.GetName())
			}
			data, _ := json.Marshal(children)
			root.Annotations["w7.cc/child-hosts"] = string(data)
			if err := client.Update(ctx, root); err != nil {
				return err
			}
		}
		if old.Annotations == nil {
			old.Annotations = map[string]string{}
		}
		old.Annotations[TLSRouteAnnotation] = "termination"
		if err := client.Update(ctx, old); err != nil {
			return err
		}
		return client.Delete(ctx, oldRoute)
	}
	return nil
}

func DeleteTLSRoute(ctx context.Context, client sigclient.Client, ing *networkingv1.Ingress) error {
	name := TLSRouteName(ing)
	if name == "w7-tls-" {
		return nil
	}
	route := &unstructured.Unstructured{}
	route.SetGroupVersionKind(tlsRouteGVK)
	if err := client.Get(ctx, sigclient.ObjectKey{Namespace: ing.Namespace, Name: name}, route); apierrors.IsNotFound(err) {
		return nil
	} else if err != nil {
		return err
	}
	if route.GetLabels()[managedTLSRouteLabel] != "true" {
		return fmt.Errorf("TLSRoute %s/%s 不由面板管理", ing.Namespace, name)
	}
	return client.Delete(ctx, route)
}

func ingressTLSBackend(ctx context.Context, client sigclient.Client, ing *networkingv1.Ingress) (string, int32, error) {
	rule := ing.Spec.Rules[0]
	if rule.HTTP == nil || len(rule.HTTP.Paths) == 0 {
		return "", 0, fmt.Errorf("SSL 透传域名没有后端路径")
	}
	var name string
	var port int32
	for _, path := range rule.HTTP.Paths {
		backend := path.Backend.Service
		if backend == nil || backend.Name == "" {
			return "", 0, fmt.Errorf("SSL 透传路径没有 Service 后端")
		}
		item := &corev1.Service{}
		if err := client.Get(ctx, sigclient.ObjectKey{Namespace: ing.Namespace, Name: backend.Name}, item); err != nil {
			return "", 0, fmt.Errorf("SSL 透传 Service %s 不存在: %w", backend.Name, err)
		}
		var resolved int32
		for _, servicePort := range item.Spec.Ports {
			if (backend.Port.Name != "" && servicePort.Name == backend.Port.Name || backend.Port.Number != 0 && servicePort.Port == backend.Port.Number) && (servicePort.Protocol == "" || servicePort.Protocol == corev1.ProtocolTCP) {
				resolved = servicePort.Port
				break
			}
		}
		if resolved == 0 {
			return "", 0, fmt.Errorf("Service %s 没有对应的 TCP 端口", backend.Name)
		}
		if name != "" && (name != backend.Name || port != resolved) {
			return "", 0, fmt.Errorf("SSL 透传要求该域名所有路径使用同一个后端")
		}
		name, port = backend.Name, resolved
	}
	return name, port, nil
}
