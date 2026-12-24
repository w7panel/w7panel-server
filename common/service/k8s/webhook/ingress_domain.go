package webhook

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/w7panel/w7panel/common/service/k8s/appgroup"
	api "github.com/w7panel/w7panel/k8s/pkg/apis/appgroup/v1alpha1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/util/sets"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

type domainBinding struct {
	service, host string
}

func childHosts(ing *networkingv1.Ingress) (sets.Set[string], error) {
	hosts := sets.New[string]()
	if ing == nil || ing.Annotations["w7.cc/child-hosts"] == "" {
		return hosts, nil
	}
	var children []struct{ Host string }
	if err := json.Unmarshal([]byte(ing.Annotations["w7.cc/child-hosts"]), &children); err != nil {
		return nil, fmt.Errorf("子域名配置无效")
	}
	for _, child := range children {
		hosts.Insert(child.Host)
	}
	return hosts, nil
}

// ingressSync clones the first rule for each alias. Keep the services and
// aliases separate so a many-path Ingress doesn't allocate their cross product.
func ingressBindings(ing *networkingv1.Ingress) (sets.Set[domainBinding], sets.Set[string]) {
	bindings, first := sets.New[domainBinding](), sets.New[string]()
	if ing == nil {
		return bindings, first
	}
	if backend := ing.Spec.DefaultBackend; backend != nil && backend.Service != nil {
		bindings.Insert(domainBinding{backend.Service.Name, ""})
	}
	for index, rule := range ing.Spec.Rules {
		if rule.HTTP == nil {
			continue
		}
		for _, path := range rule.HTTP.Paths {
			if svc := path.Backend.Service; svc != nil {
				bindings.Insert(domainBinding{svc.Name, rule.Host})
				if index == 0 {
					first.Insert(svc.Name)
				}
			}
		}
	}
	return bindings, first
}

// Do not infer ownership from the Ingress: a reverse proxy can have backends
// in different groups. Cache only for this admission request.
type domainPolicy struct {
	reader   client.Reader
	services map[string]string
	groups   map[client.ObjectKey]string
}

func (p *domainPolicy) template(ctx context.Context, namespace, service string) (string, error) {
	if template, ok := p.services[service]; ok {
		return template, nil
	}
	svc := &corev1.Service{}
	key := client.ObjectKey{Namespace: namespace, Name: service}
	if err := p.reader.Get(ctx, key, svc); err != nil {
		// Kubernetes allows an Ingress to precede its Service.
		if apierrors.IsNotFound(err) {
			p.services[service] = ""
			return "", nil
		}
		return "", fmt.Errorf("读取 Service %s 失败: %w", key, err)
	}
	owner, name := appgroup.ServiceGroup(svc)
	groupKey := client.ObjectKey{Namespace: owner, Name: name}
	template, cached := p.groups[groupKey]
	if name != "" && !cached {
		group := &api.AppGroup{}
		err := p.reader.Get(ctx, client.ObjectKey{Name: name}, group)
		if err != nil && !apierrors.IsNotFound(err) {
			return "", fmt.Errorf("读取 AppGroup %s 失败: %w", name, err)
		}
		if err == nil && group.Labels[api.NamespaceLabel] == owner && group.Spec.Network != nil {
			template = group.Spec.Network.DomainTemplate
		}
		p.groups[groupKey] = template
	}
	p.services[service] = template
	return template, nil
}

func validateIngressDomains(ctx context.Context, reader client.Reader, current, previous *networkingv1.Ingress) error {
	policy := domainPolicy{reader: reader, services: map[string]string{}, groups: map[client.ObjectKey]string{}}
	bindings, services := ingressBindings(current)
	oldBindings, oldServices := ingressBindings(previous)
	// A change of certificate, weight or policy must not invalidate a legacy binding.
	for binding := range bindings.Difference(oldBindings) {
		template, err := policy.template(ctx, current.Namespace, binding.service)
		if err != nil {
			return err
		}
		if err := appgroup.ValidateDomainHost(template, binding.host); err != nil {
			return fmt.Errorf("Service %s: %w", binding.service, err)
		}
	}

	parent := current.Labels["parents"]
	if parent != "" {
		// Child paths inherit aliases from the parent, including on backend changes.
		if previous != nil && previous.Labels["parents"] == parent {
			services = services.Difference(oldServices)
		}
		if len(services) == 0 {
			return nil
		}
		root := &networkingv1.Ingress{}
		if err := reader.Get(ctx, client.ObjectKey{Namespace: current.Namespace, Name: parent}, root); err != nil {
			return client.IgnoreNotFound(err)
		}
		current, previous = root, nil
	}
	aliases, err := childHosts(current)
	if err != nil || len(aliases) == 0 {
		return err
	}
	oldAliases, _ := childHosts(previous)
	added := aliases.Difference(oldAliases)
	newServices := services.Difference(oldServices)
	if parent == "" && len(added) > 0 && current.Name != "" {
		paths := &networkingv1.IngressList{}
		if err := reader.List(ctx, paths, client.InNamespace(current.Namespace), client.MatchingLabels{"parents": current.Name}); err != nil {
			return fmt.Errorf("读取子目录失败: %w", err)
		}
		for i := range paths.Items {
			_, targets := ingressBindings(&paths.Items[i])
			for service := range targets {
				services.Insert(service)
			}
		}
	}
	for service := range services {
		hosts := added
		if newServices.Has(service) {
			hosts = aliases
		}
		if len(hosts) == 0 {
			continue
		}
		template, err := policy.template(ctx, current.Namespace, service)
		if err != nil {
			return err
		}
		if template != "" {
			for host := range hosts {
				if err := appgroup.ValidateDomainHost(template, host); err != nil {
					return fmt.Errorf("Service %s: %w", service, err)
				}
			}
		}
	}
	return nil
}
