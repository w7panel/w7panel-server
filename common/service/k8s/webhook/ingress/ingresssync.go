package ingress

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"strconv"
	"strings"

	"github.com/w7panel/w7panel/common/helper"
	"github.com/w7panel/w7panel/common/service/k8s/appgroup"
	"github.com/w7panel/w7panel/common/service/k8s/dnsprofile"

	networkingv1 "k8s.io/api/networking/v1"
	"k8s.io/apimachinery/pkg/api/equality"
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

func (ing *ingress) GetChildDomains() ([]domain, error) {
	config := ing.GetChildDomainConfig()
	if config == "" {
		return nil, nil
	}
	var result []domain
	if err := json.Unmarshal([]byte(config), &result); err != nil {
		return nil, fmt.Errorf("invalid child hosts on %s: %w", ing.Name, err)
	}
	for _, alias := range result {
		if alias.Name == "" || alias.Host == "" {
			return nil, fmt.Errorf("incomplete child host on %s", ing.Name)
		}
	}
	return result, nil
}

type domain struct {
	Name         string `json:"name"`
	Host         string `json:"host"`
	AutoSsl      bool   `json:"autoSsl"`     //自动申请证书
	SslRedirect  bool   `json:"sslRedirect"` //https强制跳转
	DNSProfileID string `json:"dnsProfileId,omitempty"`
	DNSGrant     string `json:"dnsGrant,omitempty"`
	TLSRoute     string `json:"tlsRoute,omitempty"`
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
	var err error
	if ing.IsChild() {
		err = ing.syncChildDelete()
	} else {
		err = ing.syncRootDelete()
	}
	if err != nil {
		slog.Error("delete bound ingress failed", "ingress", ing.Name, "error", err)
	}
}

func (ing *ingressSync) syncRoot() error {
	children, err := getChildIngress(ing.client, ing.Namespace, ing.Name)
	if err != nil {
		return err
	}
	if err := ing.syncPathCertificates(children); err != nil {
		return err
	}
	routes := []*networkingv1.Ingress{ing.Ingress}
	var paths []string
	for i := range children.Items {
		child := &children.Items[i]
		if _, canary := child.Labels["parentsPath"]; !canary {
			paths = append(paths, child.Name)
		}
		routes = append(routes, child)
	}
	// 绑定域名时，已有子目录下的灰度规则也需要生成副本。
	if len(paths) > 0 && ing.GetChildDomainConfig() != "" {
		nested, err := getChildIngress(ing.client, ing.Namespace, paths...)
		if err != nil {
			return err
		}
		for i := range nested.Items {
			if _, canary := nested.Items[i].Labels["parentsPath"]; canary {
				routes = append(routes, &nested.Items[i])
			}
		}
	}
	return ing.syncRoutes(ing.ingress, routes)
}

// 域名绑定以根 Ingress 为准。子目录和灰度规则可能带有创建时复制的旧绑定。
func (ing *ingressSync) rootIngress() (*ingress, error) {
	parent, err := ing.getIngress(ing.ParentName(), ing.Namespace)
	if err != nil {
		return nil, err
	}
	if parent.IsChild() {
		return ing.getIngress(parent.ParentName(), ing.Namespace)
	}
	return parent, nil
}

func (ing *ingressSync) syncChild() error {
	root, err := ing.rootIngress()
	if err != nil {
		return err
	}
	routes := []*networkingv1.Ingress{ing.Ingress}
	if _, canary := ing.Labels["parentsPath"]; !canary {
		children, err := getChildIngress(ing.client, ing.Namespace, ing.Name)
		if err != nil {
			return err
		}
		for i := range children.Items {
			if _, ok := children.Items[i].Labels["parentsPath"]; ok {
				routes = append(routes, &children.Items[i])
			}
		}
	}
	return ing.syncRoutes(root, routes)
}

func (ing *ingressSync) syncRoutes(root *ingress, routes []*networkingv1.Ingress) error {
	domains, err := root.GetChildDomains()
	if err != nil {
		return err
	}
	parents := make(map[string]*networkingv1.Ingress, len(routes))
	failed := map[string]bool{}
	var errs []error
	for _, route := range routes {
		if !isMain(route) {
			continue
		}
		parents[route.Name] = route
		parent := route.Labels["parents"]
		if _, canary := route.Labels["parentsPath"]; canary && parents[parent] != nil {
			if err := syncCanaryPath(ing.client, parents[parent], route); err != nil {
				errs = append(errs, fmt.Errorf("sync canary %s: %w", route.Name, err))
				continue
			}
		}
		for _, alias := range domains {
			target := *route
			target.Name += "-" + alias.Name
			parentName := ""
			if parent != "" {
				parentName = parent + "-" + alias.Name
				if failed[parentName] {
					failed[target.Name] = true
					continue
				}
			}
			if _, err := syncIngress(ing.client, &target, alias, parentName, root.Name); err != nil {
				failed[target.Name] = true
				errs = append(errs, fmt.Errorf("sync %s: %w", target.Name, err))
			}
		}
	}
	return errors.Join(errs...)
}

// 灰度使用自己的后端及分流条件，只跟随所属路径的匹配方式。
func syncCanaryPath(client sigclient.Client, parent, child *networkingv1.Ingress) error {
	if len(parent.Spec.Rules) == 0 || len(child.Spec.Rules) == 0 {
		return nil
	}
	rule, canary := parent.Spec.Rules[0].HTTP, child.Spec.Rules[0].HTTP
	if rule == nil || canary == nil || len(rule.Paths) != 1 || len(canary.Paths) != 1 {
		return nil
	}
	before := child.DeepCopy()
	path := rule.Paths[0]
	child.Spec.Rules[0].Host = parent.Spec.Rules[0].Host
	child.Labels["parentsPath"] = strings.ToLower(helper.StringToMD5(path.Path))
	canary.Paths[0].Path = path.Path
	canary.Paths[0].PathType = path.PathType
	syncAnnotations(child, parent, matchAnnotation.MatchString)
	if equality.Semantic.DeepEqual(before, child) {
		return nil
	}
	return client.Patch(context.TODO(), child, sigclient.MergeFromWithOptions(before, sigclient.MergeFromWithOptimisticLock{}))
}

func (ing *ingressSync) syncPathCertificates(childs *networkingv1.IngressList) error {
	for i := range childs.Items {
		child := &childs.Items[i]
		if ing.Annotations[TLSRouteAnnotation] != "passthrough" && child.Annotations["w7panel.com/tls-restore"] == "" {
			continue
		}
		_, err := controllerutil.CreateOrUpdate(context.TODO(), ing.client, child, func() error {
			if child.Annotations == nil {
				child.Annotations = map[string]string{}
			}
			if ing.Annotations[TLSRouteAnnotation] == "passthrough" {
				child.Spec.TLS = nil
				clearCertificateAnnotations(child.Annotations)
			}
			delete(child.Annotations, "w7panel.com/tls-restore")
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

func clearCertificateAnnotations(annotations map[string]string) {
	for _, key := range certificateAnnotations {
		delete(annotations, key)
	}
}

func (ing *ingressSync) syncChildDelete() error {
	root, err := ing.rootIngress()
	if err != nil {
		return sigclient.IgnoreNotFound(err)
	}
	domains, err := root.GetChildDomains()
	if err != nil {
		return err
	}
	return deleteBoundRoutes(ing.client, root, ing.Name, domains)
}

func removeUnboundDomains(client sigclient.Client, old, current *ingress) error {
	previous, err := old.GetChildDomains()
	if err != nil {
		return err
	}
	next, err := current.GetChildDomains()
	if err != nil {
		return err
	}
	active := map[string]bool{}
	for _, alias := range next {
		active[alias.Name] = true
	}
	var removed []domain
	for _, alias := range previous {
		if !active[alias.Name] {
			removed = append(removed, alias)
		}
	}
	return deleteBoundRoutes(client, current, current.Name, removed)
}

// 只删除指定来源的托管副本及其下级，保留其他域名及同名非托管资源。
func deleteBoundRoutes(client sigclient.Client, root *ingress, source string, removed []domain) error {
	if len(removed) == 0 {
		return nil
	}
	ctx := context.TODO()
	var copies networkingv1.IngressList
	if err := client.List(ctx, &copies, sigclient.InNamespace(root.Namespace), sigclient.MatchingLabels{"w7.cc/ingress-rootname": root.Name}); err != nil {
		return err
	}
	targets := make(map[string]bool)
	for _, alias := range removed {
		targets[source+"-"+alias.Name] = true
	}
	// 根规则 → 子目录 → 灰度，父级即使已经删除也能清理下级。
	for depth := 0; depth < 2; depth++ {
		for i := range copies.Items {
			item := &copies.Items[i]
			if targets[item.Labels["parents"]] {
				targets[item.Name] = true
			}
		}
	}
	var errs []error
	for i := range copies.Items {
		item := &copies.Items[i]
		if targets[item.Name] {
			err := client.Delete(ctx, item, sigclient.Preconditions{UID: &item.UID, ResourceVersion: &item.ResourceVersion})
			if err := sigclient.IgnoreNotFound(err); err != nil {
				errs = append(errs, err)
			}
		}
	}
	return errors.Join(errs...)
}

func (ing *ingressSync) syncRootDelete() error {
	return ing.client.DeleteAllOf(context.TODO(), &networkingv1.Ingress{}, sigclient.InNamespace(ing.Namespace),
		sigclient.MatchingLabels{"w7.cc/ingress-rootname": ing.Name})
}

func (ing *ingressSync) getIngress(name, namespace string) (*ingress, error) {
	rawing := &networkingv1.Ingress{}
	err := ing.client.Get(context.TODO(), sigclient.ObjectKey{Name: name, Namespace: namespace}, rawing)
	if err != nil {
		return nil, err
	}
	return &ingress{Ingress: rawing}, err
}

func getChildIngress(client sigclient.Client, namespace string, parents ...string) (*networkingv1.IngressList, error) {
	ings := &networkingv1.IngressList{}
	req, err := labels.NewRequirement("parents", selection.In, parents)
	if err != nil {
		return nil, err
	}
	err = client.List(context.TODO(), ings, sigclient.InNamespace(namespace), sigclient.MatchingLabelsSelector{Selector: labels.NewSelector().Add(*req)})
	return ings, err
}

var matchAnnotation = regexp.MustCompile(`^(disabled\.)?higress\.io/(use-regex|match-method|(prefix|exact|regex)-match-(header|query)-.+)$`)

// 只同步路由表单管理的注解。证书、DNS 授权、HTTPS 跳转和外部控制器注解独立维护。
func isRouteAnnotation(key string) bool {
	switch strings.TrimPrefix(key, "disabled.") {
	case "kubernetes.io/ingress.class", "destination", "higress.io/destination", "higress.io/resource-definer",
		"w7.cc/filecache", "w7.cc/registrycache",
		"higress.io/enable-rewrite", "higress.io/rewrite-target", "higress.io/upstream-vhost",
		"higress.io/enable-header-control", "higress.io/request-header-control-add", "higress.io/request-header-control-update",
		"higress.io/request-header-control-remove", "higress.io/response-header-control-add", "higress.io/response-header-control-update", "higress.io/response-header-control-remove",
		"higress.io/enable-cors", "higress.io/cors-allow-origin", "higress.io/cors-allow-methods", "higress.io/cors-allow-headers",
		"higress.io/cors-expose-headers", "higress.io/cors-allow-credentials", "higress.io/cors-max-age",
		"higress.io/enable-proxy-next-upstream", "higress.io/proxy-next-upstream", "higress.io/proxy-next-upstream-tries", "higress.io/proxy-next-upstream-timeout",
		"higress.io/permanent-redirect", "higress.io/temporal-redirect", "higress.io/route-limit-rpm", "higress.io/route-limit-rps", "higress.io/route-limit-burst-multiplier",
		"nginx.ingress.kubernetes.io/whitelist-source-range", "nginx.ingress.kubernetes.io/default-backend", "nginx.ingress.kubernetes.io/custom-http-errors",
		"higress.io/canary", "higress.io/canary-type", "higress.io/canary-weight", "higress.io/canary-by-cookie", "higress.io/canary-by-header", "higress.io/canary-by-header-value":
		return true
	}
	return matchAnnotation.MatchString(key)
}

func syncAnnotations(dst, src *networkingv1.Ingress, managed func(string) bool) {
	for key := range dst.Annotations {
		if managed(key) {
			delete(dst.Annotations, key)
		}
	}
	for key, value := range src.Annotations {
		if managed(key) {
			if dst.Annotations == nil {
				dst.Annotations = make(map[string]string)
			}
			dst.Annotations[key] = value
		}
	}
}

func syncIngress(client sigclient.Client, ingress *networkingv1.Ingress, domain domain, parentName, fromName string) (*networkingv1.Ingress, error) {
	if len(ingress.Spec.Rules) == 0 {
		return nil, fmt.Errorf("ingress %s has no host rule", ingress.Name)
	}
	newIngress := &networkingv1.Ingress{
		ObjectMeta: metav1.ObjectMeta{Name: ingress.Name, Namespace: ingress.Namespace},
	}
	_, err := controllerutil.CreateOrUpdate(context.TODO(), client, newIngress, func() error {
		if newIngress.ResourceVersion == "" {
			ingress.DeepCopyInto(newIngress)
			newIngress.SetResourceVersion("")
			newIngress.SetUID("")
		} else {
			owner := newIngress.Labels["w7.cc/ingress-rootname"]
			// 旧版子目录灰度副本把路径名记作根名。
			_, canary := ingress.Labels["parentsPath"]
			legacyCanary := canary && owner != "" && owner == ingress.Labels["parents"] &&
				newIngress.Labels["parents"] == parentName && newIngress.Labels["w7.cc/hide"] == "true"
			if owner != fromName && !legacyCanary {
				return fmt.Errorf("Ingress %s 不属于域名 %s", newIngress.Name, fromName)
			}
			ingress.Spec.DeepCopyInto(&newIngress.Spec)
			syncAnnotations(newIngress, ingress, isRouteAnnotation)
		}
		if newIngress.Annotations == nil {
			newIngress.Annotations = make(map[string]string)
		}
		if newIngress.Labels == nil {
			newIngress.Labels = map[string]string{}
		}
		delete(newIngress.Annotations, TLSRouteAnnotation)
		delete(newIngress.Annotations, TLSServiceAnnotation)
		delete(newIngress.Annotations, TLSPortAnnotation)
		delete(newIngress.Annotations, tlsRestoreAnnotation)
		if domain.TLSRoute == "passthrough" {
			newIngress.Spec.TLS = nil
			if parentName == "" {
				newIngress.Annotations[TLSRouteAnnotation] = "passthrough"
			}
		} else {
			newIngress.Spec.TLS = []networkingv1.IngressTLS{{
				Hosts:      []string{domain.Host},
				SecretName: strings.ToLower(strings.ReplaceAll(strings.ReplaceAll(domain.Host, "*", "x"), ".", "-")) + "-tls-secret",
			}}
		}
		newIngress.Spec.Rules[0].Host = domain.Host
		for _, key := range []string{"destination", "higress.io/destination", "higress.io/resource-definer", "w7.cc/zhida", "parentsPath"} {
			if value, ok := ingress.Labels[key]; ok {
				newIngress.Labels[key] = value
			} else {
				delete(newIngress.Labels, key)
			}
		}
		if parentName == "" {
			delete(newIngress.Labels, "parents")
		} else {
			newIngress.Labels["parents"] = parentName
		}
		delete(newIngress.Annotations, "w7.cc/child-hosts")
		newIngress.Labels["w7.cc/ingress-rootname"] = fromName
		newIngress.Labels["w7.cc/hide"] = "true"
		clearCertificateAnnotations(newIngress.Annotations)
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
			}
			newIngress.Annotations["cert-manager.io/renew-before"] = "30m"
		}
		redirect := strconv.FormatBool(domain.SslRedirect)
		newIngress.Annotations["addon.w7panel.com/ssl-redirect"] = redirect
		newIngress.Annotations["higress.io/ssl-redirect"] = redirect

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
	if !newing.IsChild() && olding.GetChildDomainConfig() != newing.GetChildDomainConfig() {
		if err := removeUnboundDomains(client, &olding, &newing); err != nil {
			slog.Error("delete unbound ingress failed", "ingress", newObj.Name, "error", err)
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
