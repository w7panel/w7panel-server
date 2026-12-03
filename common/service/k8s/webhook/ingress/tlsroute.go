package ingress

import (
	"context"
	"fmt"

	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	sigclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
)

const (
	TLSRouteAnnotation   = "w7panel.com/tls-route"
	TLSServiceAnnotation = "w7panel.com/tls-service"
	TLSPortAnnotation    = "w7panel.com/tls-port"
	TLSRestoreAnnotation = "w7panel.com/tls-restore"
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
			return fmt.Sprintf("host %s 已被 TLSRoute %s/%s 使用", host, route.GetNamespace(), route.GetName()), nil
		}
	}
	return "", nil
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
	_, err = controllerutil.CreateOrUpdate(ctx, client, route, func() error {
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
	return err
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
