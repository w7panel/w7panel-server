package appgroup

import (
	"fmt"
	"reflect"
	"strings"

	"github.com/w7panel/w7panel/common/helper"
	appv1 "github.com/w7panel/w7panel/k8s/pkg/apis/appgroup/v1alpha1"
	networkingv1 "k8s.io/api/networking/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/util/validation"
	networkingv1lister "k8s.io/client-go/listers/networking/v1"
)

func validDomainHost(host string) bool {
	if len(host) > validation.DNS1123SubdomainMaxLength {
		return false
	}
	for label := range strings.SplitSeq(host, ".") {
		if len(validation.IsDNS1123Label(label)) > 0 {
			return false
		}
	}
	return true
}

func validateDomainTemplate(template string) error {
	if template == "" {
		return nil
	}
	if strings.Count(template, "*") != 1 || !validDomainHost(strings.Replace(template, "*", "x", 1)) {
		return fmt.Errorf("spec.network.domainTemplate 必须是恰好包含一个 * 的域名模板，如 abc.*.w7.com")
	}
	return nil
}

// ValidateDomainHost treats * as a single editable fragment, never a DNS wildcard.
func ValidateDomainHost(template, host string) error {
	if template == "" {
		return nil
	}
	if err := validateDomainTemplate(template); err != nil {
		return err
	}
	prefix, suffix, _ := strings.Cut(template, "*")
	rest, hasPrefix := strings.CutPrefix(host, prefix)
	fragment, hasSuffix := strings.CutSuffix(rest, suffix)
	if !hasPrefix || !hasSuffix || len(validation.IsDNS1123Label(fragment)) > 0 || !validDomainHost(host) {
		return fmt.Errorf("域名 %q 不符合应用组域名模板 %q，* 只能填写一个域名片段", host, template)
	}
	return nil
}

func syncAppGroupDomains(evt *K8sResourceEvent, group *appgroupWrapper, ingressLister networkingv1lister.IngressLister) error {
	if group == nil || !group.IsExists() {
		return nil
	}
	if ingressLister == nil {
		return nil
	}
	domains, err := appGroupDomainsFromStatus(group.AppGroup.Status.Runtime.Items, group.AppGroup.Namespace, ingressLister)
	if err != nil {
		return err
	}
	if reflect.DeepEqual(group.AppGroup.GetDomains(), domains) {
		return nil
	}
	group.AppGroup.SetDomain(domains)
	group.changed = true
	return nil
}

func appGroupDomainsFromStatus(items []appv1.AppGroupItemStatus, namespace string, ingressLister networkingv1lister.IngressLister) ([]string, error) {
	domains := []string{}
	seen := map[string]struct{}{}
	for _, item := range items {
		if item.Kind != "Ingress" || item.Name == "" {
			continue
		}
		ingress, err := ingressLister.Ingresses(itemNamespace(item.Namespace, namespace)).Get(item.Name)
		if err != nil {
			if apierrors.IsNotFound(err) {
				continue
			}
			return nil, err
		}
		for _, domain := range ingressDomains(ingress) {
			key := domainDedupeKey(domain)
			if _, ok := seen[key]; ok {
				continue
			}
			seen[key] = struct{}{}
			domains = append(domains, domain)
		}
	}
	return domains, nil
}

func ingressDomains(ingress *networkingv1.Ingress) []string {
	if ingress == nil {
		return []string{}
	}
	scheme := "http://"
	if ingress.Annotations != nil && (ingress.Annotations["cert-manager.io/cluster-issuer"] == "w7-letsencrypt-prod" || strings.HasPrefix(ingress.Annotations["cert-manager.io/cluster-issuer"], "w7-dns-")) {
		scheme = "https://"
	}
	domains := []string{}
	for _, rule := range ingress.Spec.Rules {
		if rule.Host == "" || rule.HTTP == nil {
			continue
		}
		for _, path := range rule.HTTP.Paths {
			domains = append(domains, scheme+rule.Host+normalizeIngressPath(path.Path))
		}
	}
	return domains
}

func normalizeIngressPath(path string) string {
	if path == "" || path == "/" {
		return ""
	}
	if strings.HasPrefix(path, "/") {
		return path
	}
	return "/" + path
}

func domainDedupeKey(domain string) string {
	domain = strings.TrimPrefix(domain, "http://")
	domain = strings.TrimPrefix(domain, "https://")
	return strings.ToLower(domain)
}

// syncParentDomains applies the current child AppGroup's domain change to its
// parent, keeping root-group consumers in sync without rescanning siblings.
func (d *WorkloadManager) syncParentDomains(group *appv1.AppGroup, deleting bool) (bool, error) {
	if group == nil || group.Labels == nil {
		return false, nil
	}
	parentName := strings.ToLower(strings.TrimSpace(group.Labels[appv1.ParentLabel]))
	if parentName == "" {
		return false, nil
	}
	parent, err := d.groupApi.GetByGroupName(group.Namespace, parentName)
	if err != nil {
		if apierrors.IsNotFound(err) {
			return false, nil
		}
		return false, err
	}
	merged := parent.GetDomains()
	if deleting {
		merged = helper.RemoveStrings(merged, group.GetDomains()...)
	} else {
		merged = helper.MergeStrings(merged, group.GetDomains()...)
	}
	if helper.EqualStrings(parent.GetDomains(), merged) {
		return false, nil
	}
	parent.SetDomain(merged)
	_, err = d.groupApi.UpdateAppGroup(parent.Namespace, parent)
	return err == nil, err
}
