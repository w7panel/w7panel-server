package ingress

import (
	"context"
	"encoding/json"
	"log/slog"
	"strconv"
	"strings"

	"github.com/w7panel/w7panel/common/helper"
	"github.com/w7panel/w7panel/common/service/k8s/appgroup"
	"github.com/w7panel/w7panel/common/service/k8s/dnsprofile"

	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/selection"
	sigclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
)

type ingress struct {
	*networkingv1.Ingress
}

func (ing *ingress) GetChildDomainConfig() string {
	if ing.Annotations == nil {
		return ""
	}
	return ing.Annotations["w7.cc/child-hosts"]
}

func (ing *ingress) IsChild() bool {
	_, ok := ing.Labels["parents"]
	return ok
}

func (ing *ingress) ParentName() string {
	name, ok := ing.Labels["parents"]
	if ok {
		return name
	}
	return ""
}

func (ing *ingress) GetChildDomains() []domain {
	config := ing.GetChildDomainConfig()
	if config == "" {
		return []domain{}
	}
	result := &[]domain{}
	err := json.Unmarshal([]byte(config), result)
	if err != nil {
		return []domain{}
	}
	return *result
}
func (ing *ingress) Has(d domain) bool {
	for _, d2 := range ing.GetChildDomains() {
		if d.Name == d2.Name && d.Host == d2.Host {
			return true
		}
	}
	return false
}

func (ing *ingress) IsEmptyChildDomain() bool {
	return len(ing.GetChildDomains()) == 0
}

type domain struct {
	Name         string `json:"name"`
	Host         string `json:"host"`
	AutoSsl      bool   `json:"autoSsl"`     //自动申请证书
	SslRedirect  bool   `json:"sslRedirect"` //https强制跳转
	DNSProfileID string `json:"dnsProfileId,omitempty"`
	DNSGrant     string `json:"dnsGrant,omitempty"`
	TLSRoute     string `json:"tlsRoute,omitempty"`
	TLSService   string `json:"tlsService,omitempty"`
	TLSPort      int32  `json:"tlsPort,omitempty"`
	TLSRestore   string `json:"tlsRestore,omitempty"`
}

func newIngressSync(client sigclient.Client, ing *networkingv1.Ingress) ingressSync {
	return ingressSync{
		client:  client,
		ingress: &ingress{ing},
	}
}

type ingressSync struct {
	client sigclient.Client
	*ingress
}

func (ing *ingressSync) Sync() {
	var err error
	if ing.ingress.IsChild() {
		err = ing.syncChild()
	} else {
		err = ing.syncRoot()
	}
	if err != nil {
		slog.Error("sync child ingress failed", "ingress", ing.Name, "error", err)
	}
}

func (ing *ingressSync) SyncDelete() {
	if ing.ingress.IsChild() {
		ing.syncChildDelete()
	} else {
		ing.syncRootDelete()
	}
}

func (ing *ingressSync) syncRoot() error {
	childs, err := ing.getChildIngress(ing.Name, ing.Namespace)
	if err != nil {
		return err
	}
	if err := ing.syncPathCertificates(childs); err != nil {
		return err
	}
	childDomains := ing.GetChildDomains()
	for _, domain := range childDomains {
		parentName := ing.Name + "-" + domain.Name
		cloneIng := ing.Ingress.DeepCopy()
		cloneIng.Name = parentName
		if _, err := syncIngress(ing.client, cloneIng, domain, "", ing.Name); err != nil {
			return err
		}
		for _, child := range childs.Items {
			parentName := ing.Name + "-" + domain.Name
			cloneIng2 := child.DeepCopy()
			cloneIng2.Name = child.Name + "-" + domain.Name
			if _, err := syncIngress(ing.client, cloneIng2, domain, parentName, ing.Name); err != nil {
				return err
			}
		}
	}

	return nil
}

func (ing *ingressSync) syncPathCertificates(childs *networkingv1.IngressList) error {
	for i := range childs.Items {
		child := &childs.Items[i]
		if ing.Annotations[TLSRouteAnnotation] != "passthrough" && child.Annotations[TLSRestoreAnnotation] == "" {
			continue
		}
		_, err := controllerutil.CreateOrUpdate(context.TODO(), ing.client, child, func() error {
			if child.Annotations == nil {
				child.Annotations = map[string]string{}
			}
			if ing.Annotations[TLSRouteAnnotation] == "passthrough" {
				if child.Annotations[TLSRestoreAnnotation] == "" {
					saved, err := json.Marshal(struct {
						TLS         []networkingv1.IngressTLS `json:"tls"`
						Annotations map[string]string         `json:"annotations"`
					}{child.Spec.TLS, certificateAnnotations(child.Annotations)})
					if err != nil {
						return err
					}
					child.Annotations[TLSRestoreAnnotation] = string(saved)
				}
				child.Spec.TLS = nil
				clearCertificateAnnotations(child.Annotations)
			} else {
				var saved struct {
					TLS         []networkingv1.IngressTLS `json:"tls"`
					Annotations map[string]string         `json:"annotations"`
				}
				if err := json.Unmarshal([]byte(child.Annotations[TLSRestoreAnnotation]), &saved); err != nil {
					return err
				}
				child.Spec.TLS = saved.TLS
				clearCertificateAnnotations(child.Annotations)
				for key, value := range certificateAnnotations(saved.Annotations) {
					child.Annotations[key] = value
				}
				delete(child.Annotations, TLSRestoreAnnotation)
			}
			delete(child.Annotations, TLSRouteAnnotation)
			delete(child.Annotations, TLSServiceAnnotation)
			delete(child.Annotations, TLSPortAnnotation)
			return nil
		})
		if err != nil {
			return err
		}
	}
	return nil
}

func certificateAnnotations(annotations map[string]string) map[string]string {
	result := map[string]string{}
	for _, key := range []string{"cert-manager.io/cluster-issuer", "cert-manager.io/issuer", "cert-manager.io/renew-before", "w7.cc/dns-profile", "w7.cc/dns-grant"} {
		if value, ok := annotations[key]; ok {
			result[key] = value
		}
	}
	return result
}

func clearCertificateAnnotations(annotations map[string]string) {
	for key := range certificateAnnotations(annotations) {
		delete(annotations, key)
	}
}

func (ing *ingressSync) syncChild() error {
	originParentName := ing.ParentName()
	parentIng := &networkingv1.Ingress{}
	err := ing.client.Get(context.TODO(), sigclient.ObjectKey{Namespace: ing.Namespace, Name: originParentName}, parentIng)
	if err != nil {
		return err
	}
	parentWrapperIng := &ingress{parentIng}
	childDomains := parentWrapperIng.GetChildDomains()
	for _, domain := range childDomains {
		parentName := originParentName + "-" + domain.Name
		cloneIng := ing.Ingress.DeepCopy()
		cloneIng.Name = ing.Name + "-" + domain.Name
		if _, err := syncIngress(ing.client, cloneIng, domain, parentName, originParentName); err != nil {
			return err
		}
	}
	return nil
}

func (ing *ingressSync) syncChildDelete() error {
	childDomains := ing.GetChildDomains()
	for _, domain := range childDomains {
		deleteIngress(ing.client, ing.Name+"-"+domain.Name, ing.Namespace)
	}
	return nil
}

func (ing *ingressSync) syncRootDelete() error {
	req, err := labels.NewRequirement("w7.cc/ingress-rootname", selection.Equals, []string{ing.Name})
	if err != nil {
		return nil
	}
	selector := labels.NewSelector().Add(*req)
	listOptions := sigclient.ListOptions{LabelSelector: selector, Namespace: ing.Namespace}
	err = ing.client.DeleteAllOf(context.TODO(), &networkingv1.Ingress{}, &sigclient.DeleteAllOfOptions{ListOptions: listOptions})
	if err != nil {
		return err
	}
	return err
}

func (ing *ingressSync) getParentIng() (*ingress, error) {
	if !ing.ingress.IsChild() {
		return ing.getIngress(ing.ParentName(), ing.Namespace)
	}
	return ing.ingress, nil
}

func (ing *ingressSync) CurrentIsChild() bool {
	return ing.ingress.IsChild()
}

func (ing *ingressSync) getChildIngress(parentName, namespace string) (*networkingv1.IngressList, error) {
	return getChildIngress(parentName, ing.client, namespace)
}

func (ing *ingressSync) getIngress(name, namespace string) (*ingress, error) {
	rawing := &networkingv1.Ingress{}
	err := ing.client.Get(context.TODO(), sigclient.ObjectKey{Name: name, Namespace: namespace}, rawing)
	if err != nil {
		return nil, err
	}
	return &ingress{Ingress: rawing}, err
}

func deleteIngress(client sigclient.Client, name, namespace string) error {
	ing := &networkingv1.Ingress{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: namespace,
			Name:      name,
		},
	}
	return client.Delete(context.TODO(), ing, &sigclient.DeleteOptions{})
}
func getChildIngress(parentName string, client sigclient.Client, namespace string) (*networkingv1.IngressList, error) {
	ings := &networkingv1.IngressList{}
	req, err := labels.NewRequirement("parents", selection.Equals, []string{parentName})
	if err != nil {
		return nil, err
	}
	selector := labels.NewSelector().Add(*req)
	err = client.List(context.TODO(), ings, &sigclient.ListOptions{Namespace: namespace, LabelSelector: selector})
	return ings, err
}

func syncIngress(client sigclient.Client, ingress *networkingv1.Ingress, domain domain, parentName, fromName string) (*networkingv1.Ingress, error) {
	newIngress := ingress.DeepCopy()
	newIngress.SetResourceVersion("")
	newIngress.SetUID("")

	if newIngress.Annotations == nil {
		newIngress.Annotations = make(map[string]string)
	}
	_, err := controllerutil.CreateOrUpdate(context.TODO(), client, newIngress, func() error {
		if newIngress.Labels == nil {
			newIngress.Labels = map[string]string{}
		}
		if domain.TLSRoute == "passthrough" {
			newIngress.Spec.TLS = nil
			if parentName == "" {
				newIngress.Annotations[TLSRouteAnnotation] = "passthrough"
				newIngress.Annotations[TLSServiceAnnotation] = domain.TLSService
				newIngress.Annotations[TLSPortAnnotation] = strconv.FormatInt(int64(domain.TLSPort), 10)
				newIngress.Annotations[TLSRestoreAnnotation] = domain.TLSRestore
			} else {
				delete(newIngress.Annotations, TLSRouteAnnotation)
				delete(newIngress.Annotations, TLSServiceAnnotation)
				delete(newIngress.Annotations, TLSPortAnnotation)
				delete(newIngress.Annotations, TLSRestoreAnnotation)
			}
		} else {
			newIngress.Spec.TLS = []networkingv1.IngressTLS{{
				Hosts:      []string{domain.Host},
				SecretName: strings.ToLower(strings.ReplaceAll(strings.ReplaceAll(domain.Host, "*", "x"), ".", "-")) + "-tls-secret",
			}}
			if domain.TLSRestore != "" {
				var saved struct {
					TLS         []networkingv1.IngressTLS `json:"tls"`
					Annotations map[string]string         `json:"annotations"`
				}
				if err := json.Unmarshal([]byte(domain.TLSRestore), &saved); err != nil {
					return err
				}
				if len(saved.TLS) > 0 {
					newIngress.Spec.TLS = saved.TLS
				}
				for key, value := range certificateAnnotations(saved.Annotations) {
					newIngress.Annotations[key] = value
				}
			}
			delete(newIngress.Annotations, TLSRouteAnnotation)
			delete(newIngress.Annotations, TLSServiceAnnotation)
			delete(newIngress.Annotations, TLSPortAnnotation)
			delete(newIngress.Annotations, TLSRestoreAnnotation)
		}
		newIngress.Spec.Rules = ingress.Spec.Rules
		newIngress.Spec.Rules[0].Host = domain.Host
		// newIngress.Spec.Rules =
		// newIngress.Spec.Rules[0].IngressRuleValue
		if parentName == "" {
			delete(newIngress.Labels, "parents")
		} else {
			newIngress.Labels["parents"] = parentName
		}
		delete(newIngress.Annotations, "w7.cc/child-hosts")
		// newIngress.Labels["parents"] = rootName
		newIngress.Labels["w7.cc/ingress-rootname"] = fromName
		newIngress.Labels["w7.cc/hide"] = "true"
		if domain.AutoSsl && domain.TLSRoute != "passthrough" {
			if strings.HasPrefix(domain.Host, "*.") {
				grant, err := dnsprofile.DeriveChildGrant(context.TODO(), client, newIngress.Namespace,
					fromName+"-"+domain.Name, newIngress.Name, domain.Host, domain.DNSProfileID, domain.DNSGrant)
				if err != nil {
					return err
				}
				for key, value := range grant {
					newIngress.Annotations[key] = value
				}
			} else {
				newIngress.Annotations["cert-manager.io/cluster-issuer"] = "w7-letsencrypt-prod"
				delete(newIngress.Annotations, dnsprofile.ProfileAnnotation)
				delete(newIngress.Annotations, dnsprofile.GrantAnnotation)
			}
			newIngress.Annotations["cert-manager.io/renew-before"] = "30m"
		} else {
			delete(newIngress.Annotations, "cert-manager.io/cluster-issuer")
			delete(newIngress.Annotations, "cert-manager.io/issuer")
			delete(newIngress.Annotations, "cert-manager.io/renew-before")
			delete(newIngress.Annotations, dnsprofile.ProfileAnnotation)
			delete(newIngress.Annotations, dnsprofile.GrantAnnotation)
			if domain.TLSRoute != "passthrough" && domain.TLSRestore != "" {
				var saved struct {
					Annotations map[string]string `json:"annotations"`
				}
				if err := json.Unmarshal([]byte(domain.TLSRestore), &saved); err != nil {
					return err
				}
				for key, value := range certificateAnnotations(saved.Annotations) {
					newIngress.Annotations[key] = value
				}
			}
		}
		if domain.SslRedirect {
			newIngress.Annotations["w7.cc/ssl-redirect"] = "true"
		} else {
			delete(newIngress.Annotations, "w7.cc/ssl-redirect")
		}

		return nil
	})
	if err != nil {
		return nil, err
	}
	if parentName == "" {
		if err := SyncTLSRoute(context.TODO(), client, newIngress); err != nil {
			return nil, err
		}
	}
	return newIngress, err
}

func doSync(client sigclient.Client, ing *networkingv1.Ingress, delete bool) {
	sync := newIngressSync(client, ing)
	if delete {
		sync.SyncDelete()
	} else {
		sync.Sync()
	}
}

func OnAdd(client sigclient.Client, ingress *networkingv1.Ingress) {
	if !isMain(ingress) {
		return
	}
	doSync(client, ingress, false)
	if ingress.Labels["parents"] == "" {
		if err := SyncTLSRoute(context.TODO(), client, ingress); err != nil {
			slog.Error("sync TLSRoute failed", "ingress", ingress.Name, "error", err)
		}
	}
}

func OnUpdate(client sigclient.Client, old *networkingv1.Ingress, newObj *networkingv1.Ingress) {
	appgroup.OnUpdateIngress(client, old, newObj)
	olding := ingress{old}
	newing := ingress{newObj}
	if !isMain(newObj) {
		return
	}
	// path变更后 获取负载均衡的子域名
	if olding.Spec.Rules[0].IngressRuleValue.HTTP != nil && newing.Spec.Rules[0].IngressRuleValue.HTTP != nil {
		oldPath := olding.Spec.Rules[0].IngressRuleValue.HTTP.Paths[0].Path
		newPath := newing.Spec.Rules[0].IngressRuleValue.HTTP.Paths[0].Path
		oldPathMd5 := strings.ToLower(helper.StringToMD5(oldPath))
		if oldPath != newPath {
			parentName := newObj.Name
			// if newObj.Labels["parents"] != "" {
			// 	parentName = newObj.Labels["parents"]
			// }
			childs, err := getChildIngress(parentName, client, newObj.Namespace)
			if err != nil {
				slog.Error("get child ingress error", "error", err)
			}
			if err == nil {
				for _, child := range childs.Items {
					if child.Labels != nil && child.Labels["parentsPath"] == (oldPathMd5) {
						childPointer := &child
						_, err = controllerutil.CreateOrPatch(context.TODO(), client, childPointer, func() error {
							childPointer.Labels["parentsPath"] = strings.ToLower(helper.StringToMD5(newing.Spec.Rules[0].IngressRuleValue.HTTP.Paths[0].Path))
							childPointer.Spec.Rules[0].IngressRuleValue.HTTP.Paths[0].Path = newing.Spec.Rules[0].IngressRuleValue.HTTP.Paths[0].Path
							return nil
						})
						if err != nil {
							slog.Error("patch child ingress parentsPath error", "error", err)
						}
					}
				}
			}
		}
	}
	// 删除不存在的子域名
	childDomains := olding.GetChildDomains()
	for _, domain := range childDomains {
		if !newing.Has(domain) {
			deleteIngress(client, newObj.Name+"-"+domain.Name, newObj.Namespace) //删除不存在的子域名
		}
	}
	// 同步
	doSync(client, newObj, false)
	if newObj.Labels["parents"] == "" {
		if err := SyncTLSRoute(context.TODO(), client, newObj); err != nil {
			slog.Error("sync TLSRoute failed", "ingress", newObj.Name, "error", err)
		}
	}

}

func OnDelete(client sigclient.Client, newObj *networkingv1.Ingress) {
	appgroup.OnDeleteIngress(client, newObj)
	if !isMain(newObj) {
		return
	}
	doSync(client, newObj, true)
	if newObj.Labels["parents"] == "" {
		if err := DeleteTLSRoute(context.TODO(), client, newObj); err != nil {
			slog.Error("delete TLSRoute failed", "ingress", newObj.Name, "error", err)
		}
	}
}

// 是否非复制出来的域名
func isMain(obj *networkingv1.Ingress) bool {
	if obj.Labels == nil {
		return true
	}
	if obj.Labels["w7.cc/ingress-rootname"] != "" {
		return false
	}
	return true
}
