package webhook

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"

	"github.com/w7panel/w7panel/common/helper"
	"github.com/w7panel/w7panel/common/service/k8s/dnsprofile"
	"github.com/w7panel/w7panel/common/service/k8s/user/k3k"
	ingApi "github.com/w7panel/w7panel/common/service/k8s/webhook/ingress"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"
)

// 处理 Deployment 资源

// 处理 Ingress 资源
func (m *ResourceMutator) handleIngress(ctx context.Context, req admission.Request) admission.Response {
	// slog.Info("处理 Ingress admission 请求")

	ingress := &networkingv1.Ingress{}
	// 判断是否Delete 请求
	delete := false
	if req.Operation == "DELETE" {
		delete = true
		if err := (m.decoder).DecodeRaw(req.OldObject, ingress); err != nil {
			return admission.Errored(http.StatusBadRequest, err)
		}
	} else {
		if err := (m.decoder).Decode(req, ingress); err != nil {
			return admission.Errored(http.StatusBadRequest, err)
		}
	}
	// 解码请求中的 Ingress 资源

	if delete {
		if helper.IsChildAgent() {
			defer k3k.SyncHttpAfter(ingress, "sync-ingress")
		}
		defer handlerIngressSync(req, m.decoder, m.client)
		defer m.handleIngressDelete(m.client, ingress.DeepCopy())
		return admission.Allowed("删除请求")
	}

	var previous *networkingv1.Ingress
	if req.Operation == "UPDATE" {
		previous = &networkingv1.Ingress{}
		if err := m.decoder.DecodeRaw(req.OldObject, previous); err != nil {
			return admission.Errored(http.StatusBadRequest, err)
		}
	}
	if err := ingApi.PrepareTLSIngress(ingress, previous); err != nil {
		return admission.Denied(err.Error())
	}
	if err := ingApi.PrepareChildTLSModes(ingress, previous); err != nil {
		return admission.Denied(err.Error())
	}
	if err := validateIngressDomains(ctx, m.liveReader, ingress, previous); err != nil {
		return admission.Denied(err.Error())
	}
	conflict, err := findIngressHostConflict(ctx, m.client, ingress)
	if err != nil {
		slog.Error("ingress webhook list ingress error", "error", err)
		return admission.Errored(http.StatusInternalServerError, err)
	}
	if conflict != "" {
		return admission.Denied(conflict)
	}
	if err := ingApi.ValidateTLSRoute(ctx, m.client, ingress); err != nil {
		return admission.Denied(err.Error())
	}
	if helper.IsChildAgent() {
		defer k3k.SyncHttpAfter(ingress, "sync-ingress")
	}
	defer handlerIngressSync(req, m.decoder, m.client)

	ann := ingress.Annotations
	if ann == nil {
		return admission.Allowed("annotations empty")
	}
	if raw := ann["w7.cc/child-hosts"]; raw != "" {
		var children []struct {
			Name         string `json:"name"`
			Host         string `json:"host"`
			AutoSsl      bool   `json:"autoSsl"`
			DNSProfileID string `json:"dnsProfileId"`
			DNSGrant     string `json:"dnsGrant"`
			TLSRoute     string `json:"tlsRoute"`
			TLSService   string `json:"tlsService"`
			TLSPort      int32  `json:"tlsPort"`
		}
		if err := json.Unmarshal([]byte(raw), &children); err != nil {
			return admission.Denied("子域名配置无效")
		}
		for _, child := range children {
			if child.TLSRoute != "" && child.TLSRoute != "termination" && child.TLSRoute != "passthrough" {
				return admission.Denied("子域名 SSL 路由模式无效")
			}
			if child.TLSRoute == "passthrough" {
				if child.AutoSsl {
					return admission.Denied("SSL 透传不能同时启用自动 SSL")
				}
				clone := ingress.DeepCopy()
				_ = m.client.Get(ctx, client.ObjectKey{Namespace: ingress.Namespace, Name: ingress.Name + "-" + child.Name}, clone)
				clone.Namespace = ingress.Namespace
				clone.Annotations = map[string]string{ingApi.TLSRouteAnnotation: "passthrough"}
				if len(clone.Spec.Rules) == 0 {
					return admission.Denied("SSL 透传域名没有后端路径")
				}
				clone.Spec.Rules = []networkingv1.IngressRule{{Host: child.Host, IngressRuleValue: clone.Spec.Rules[0].IngressRuleValue}}
				clone.Spec.TLS = nil
				if err := ingApi.ValidateTLSRoute(ctx, m.client, clone); err != nil {
					return admission.Denied(err.Error())
				}
			}
			if child.AutoSsl && len(child.Host) > 2 && child.Host[:2] == "*." {
				if err := (dnsprofile.Store{SDK: m.sdk}).CheckIngressGrant(ctx, ingress.Namespace,
					ingress.Name+"-"+child.Name, child.Host, "w7-dns-"+child.DNSProfileID,
					child.DNSProfileID, child.DNSGrant); err != nil {
					return admission.Denied(err.Error())
				}
			}
		}
	}
	issuer := ann["cert-manager.io/cluster-issuer"]
	for _, tls := range ingress.Spec.TLS {
		for _, host := range tls.Hosts {
			if len(host) < 2 || host[:2] != "*." {
				continue
			}
			if err := (dnsprofile.Store{SDK: m.sdk}).CheckIngressGrant(ctx, ingress.Namespace, ingress.Name, host,
				issuer, ann[dnsprofile.ProfileAnnotation], ann[dnsprofile.GrantAnnotation]); err != nil {
				return admission.Denied(err.Error())
			}
			if issuer == "w7-letsencrypt-prod" {
				return admission.Denied("泛域名自动 HTTPS 必须使用 DNS-01 签发器")
			}
		}
	}

	if !helper.IsChildAgent() { //子集群不处理
		sslredirect, ok := ingress.Annotations["addon.w7panel.com/ssl-redirect"]
		if ok && ingress.Annotations["higress.io/ssl-redirect"] != sslredirect {
			ingress.Annotations["higress.io/ssl-redirect"] = sslredirect
		}
	}
	marshaledIngress, err := json.Marshal(ingress)
	if err != nil {
		return admission.Errored(http.StatusInternalServerError, err)
	}
	return admission.PatchResponseFromRaw(req.Object.Raw, marshaledIngress)
}

func findIngressHostConflict(ctx context.Context, c client.Client, current *networkingv1.Ingress) (string, error) {
	hosts := ingressRuleHosts(current)
	if len(hosts) == 0 {
		return "", nil
	}

	ingresses := &networkingv1.IngressList{}
	if err := c.List(ctx, ingresses); err != nil {
		return "", err
	}

	for _, ingress := range ingresses.Items {
		if ingress.Namespace == current.Namespace {
			continue
		}
		for _, rule := range ingress.Spec.Rules {
			if rule.Host == "" {
				continue
			}
			if _, ok := hosts[rule.Host]; ok {
				return fmt.Sprintf("host %s 已被命名空间 %s 下的 Ingress %s 使用", rule.Host, ingress.Namespace, ingress.Name), nil
			}
		}
	}

	return "", nil
}

func ingressRuleHosts(ingress *networkingv1.Ingress) map[string]struct{} {
	hosts := map[string]struct{}{}
	for _, rule := range ingress.Spec.Rules {
		if rule.Host == "" {
			continue
		}
		hosts[rule.Host] = struct{}{}
	}
	return hosts
}

func (m *ResourceMutator) handleIngressDelete(client client.Client, ingress *networkingv1.Ingress) {

	for _, tls := range ingress.Spec.TLS {
		secretName := tls.SecretName
		if secretName != "" {
			// 检查是否有其他 Ingress 引用了该 Secret
			if isSecretReferencedByOtherIngress(client, ingress, secretName) {
				slog.Info("secret is still referenced by other ingresses, skipping deletion", "namespace", ingress.Namespace, "secret", secretName)
				continue
			}
			delSecret := &corev1.Secret{
				TypeMeta: metav1.TypeMeta{
					Kind:       "Secret",
					APIVersion: "v1",
				},
				ObjectMeta: metav1.ObjectMeta{
					Name:      secretName,
					Namespace: ingress.Namespace,
				},
			}

			err := client.Delete(context.Background(), delSecret)
			if err != nil {
				slog.Error("ingress webhook delete secret error", "error", err)
				continue
			}
		}
	}

}

func handlerIngressSync(req admission.Request, decoder admission.Decoder, k8sClient client.Client) {
	// slog.Info("处理 Ingress admission 请求")

	switch req.Operation {
	case "CREATE":
		ing := &networkingv1.Ingress{}
		if err := decoder.Decode(req, ing); err == nil {
			helper.After2SecondRun(func() {
				current := &networkingv1.Ingress{}
				if err := k8sClient.Get(context.Background(), client.ObjectKey{Namespace: ing.Namespace, Name: ing.Name}, current); err == nil {
					ingApi.OnAdd(k8sClient, current)
				}
			})
		}
	case "UPDATE":
		olding := &networkingv1.Ingress{}
		ing := &networkingv1.Ingress{}
		err := decoder.Decode(req, ing)
		err2 := decoder.DecodeRaw(req.OldObject, olding)
		if err == nil && err2 == nil {
			helper.After2SecondRun(func() {
				current := &networkingv1.Ingress{}
				if err := k8sClient.Get(context.Background(), client.ObjectKey{Namespace: ing.Namespace, Name: ing.Name}, current); err == nil {
					ingApi.OnUpdate(k8sClient, olding, current)
				}
			})
		}
	case "DELETE":
		ing := &networkingv1.Ingress{}
		if err := decoder.DecodeRaw(req.OldObject, ing); err == nil {
			helper.After2SecondRun(func() {
				ingApi.OnDelete(k8sClient, ing)
			})
		}
	default:
		slog.Error("不支持的操作类型", "operation", req.Operation)
		return
	}

}

func isSecretReferencedByOtherIngress(clientset client.Client, deletedIngress *networkingv1.Ingress, secretName string) bool {
	// 获取当前命名空间下的所有 Ingress 资源
	ingresses := &networkingv1.IngressList{}
	if err := clientset.List(context.TODO(), ingresses, client.InNamespace(deletedIngress.Namespace)); err != nil {
		slog.Error("Failed to list Ingresses", "error", err)
		return false
	}
	for _, ingress := range ingresses.Items {
		// 跳过已删除的 Ingress
		if ingress.Name == deletedIngress.Name && ingress.Namespace == deletedIngress.Namespace {
			continue
		}

		// 检查当前 Ingress 是否引用了指定的 Secret
		for _, tls := range ingress.Spec.TLS {
			if tls.SecretName == secretName {
				return true
			}
		}
	}

	return false
}
