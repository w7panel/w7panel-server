package appgroup

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	api "github.com/w7panel/w7panel/k8s/pkg/apis/appgroup/v1alpha1"
	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	networkingv1lister "k8s.io/client-go/listers/networking/v1"
	"k8s.io/client-go/tools/cache"
)

func TestDomainTemplate(t *testing.T) {
	group := &api.AppGroup{}
	require.NoError(t, ValidateGroup(group))
	group.Spec.Network = &api.NetworkSpec{}
	for _, template := range []string{"", "*.sss.w7.com", "abc.*.w7.com", "app-*.w7.com", "a*b.example"} {
		group.Spec.Network.DomainTemplate = template
		require.NoError(t, ValidateGroup(group), template)
	}
	for _, template := range []string{"**.w7.com", "a.*.*", "w7.com", "*.w7.com/", "http://*.example", "*..com", "a.*-.com", strings.Repeat("a", 63) + "*.com"} {
		group.Spec.Network.DomainTemplate = template
		require.ErrorContains(t, ValidateGroup(group), "domainTemplate", template)
	}
	for _, tc := range []struct {
		template, host string
		ok             bool
	}{
		{"", "*.w7.com", true}, {"*.sss.w7.com", "demo.sss.w7.com", true},
		{"abc.*.w7.com", "abc.demo-2.w7.com", true}, {"app-*.w7.com", "app-demo.w7.com", true},
		{"abc.*.w7.com", "abc.a.b.w7.com", false}, {"abc.*.w7.com", "abc..w7.com", false},
		{"abc.*.w7.com", "xyz.abc.d.w7.com", false}, {"*.w7.com", "x.w7.com.evil", false},
		{"*.w7.com", "*.w7.com", false}, {"*.w7.com", "-abc.w7.com", false},
		{"app-*.w7.com", "app-" + strings.Repeat("x", 60) + ".w7.com", false},
		{"*.*.com", "test.w7.com", false}, {"*.w7.com", "", false},
	} {
		require.Equal(t, tc.ok, ValidateDomainHost(tc.template, tc.host) == nil, "%s %s", tc.template, tc.host)
	}
}

func TestSyncAppGroupDomainsFromIngressStatusItems(t *testing.T) {
	indexer := cache.NewIndexer(cache.MetaNamespaceKeyFunc, cache.Indexers{cache.NamespaceIndex: cache.MetaNamespaceIndexFunc})
	assert.NoError(t, indexer.Add(&networkingv1.Ingress{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "ing-primary",
			Namespace: "default",
			Annotations: map[string]string{
				"cert-manager.io/cluster-issuer": "w7-letsencrypt-prod",
			},
		},
		Spec: networkingv1.IngressSpec{
			Rules: []networkingv1.IngressRule{{
				Host: "demo.example.com",
				IngressRuleValue: networkingv1.IngressRuleValue{
					HTTP: &networkingv1.HTTPIngressRuleValue{
						Paths: []networkingv1.HTTPIngressPath{
							{Path: "/"},
							{Path: "/admin"},
						},
					},
				},
			}},
		},
	}))
	assert.NoError(t, indexer.Add(&networkingv1.Ingress{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "ing-duplicate",
			Namespace: "default",
		},
		Spec: networkingv1.IngressSpec{
			Rules: []networkingv1.IngressRule{{
				Host: "demo.example.com",
				IngressRuleValue: networkingv1.IngressRuleValue{
					HTTP: &networkingv1.HTTPIngressRuleValue{
						Paths: []networkingv1.HTTPIngressPath{
							{Path: "admin"},
							{Path: "/api"},
						},
					},
				},
			}},
		},
	}))

	tracker := NewAppGroupItemResourceTracked()
	tracker.RegisterIngress(networkingv1lister.NewIngressLister(indexer))
	group := &api.AppGroup{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "demo",
			Namespace: "default",
			Annotations: map[string]string{
				"w7.cc/domains": `["http://stale.example.com"]`,
			},
		},
		Status: api.AppGroupStatus{
			Network: &api.NetworkStatus{DefaultDomain: "https://demo.example.com"},
			Runtime: api.RuntimeStatus{Items: []api.AppGroupItemStatus{
				{ApiVersion: "networking.k8s.io/v1", Kind: "Ingress", Name: "ing-primary", Ready: true},
				{ApiVersion: "networking.k8s.io/v1", Kind: "Ingress", Name: "ing-duplicate", Ready: true},
			}},
		},
	}
	wrapper := NewAppGroupWrapper(group, true)

	err := tracker.syncAllAppGroupResourceTrackedDerivedState(wrapper)

	assert.NoError(t, err)
	assert.True(t, wrapper.IsChange())
	assert.Equal(t, []string{
		"https://demo.example.com",
		"https://demo.example.com/admin",
		"http://demo.example.com/api",
	}, group.GetDomains())
	assert.Equal(t, "https://demo.example.com", group.GetDefaultDomain())
	assert.NotContains(t, group.Annotations, "w7panel.com/domains")
}

func TestSyncAppGroupDomainsAcceptsEventObject(t *testing.T) {
	indexer := cache.NewIndexer(cache.MetaNamespaceKeyFunc, cache.Indexers{cache.NamespaceIndex: cache.MetaNamespaceIndexFunc})
	tracker := NewAppGroupItemResourceTracked()
	tracker.RegisterIngress(networkingv1lister.NewIngressLister(indexer))
	ingress := &networkingv1.Ingress{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "ing-current",
			Namespace: "default",
		},
		Spec: networkingv1.IngressSpec{
			Rules: []networkingv1.IngressRule{{
				Host: "current.example.com",
				IngressRuleValue: networkingv1.IngressRuleValue{
					HTTP: &networkingv1.HTTPIngressRuleValue{
						Paths: []networkingv1.HTTPIngressPath{{Path: "/"}},
					},
				},
			}},
		},
	}
	assert.NoError(t, indexer.Add(ingress))
	group := &api.AppGroup{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "demo",
			Namespace: "default",
		},
		Status: api.AppGroupStatus{
			Runtime: api.RuntimeStatus{Items: []api.AppGroupItemStatus{
				{ApiVersion: "networking.k8s.io/v1", Kind: "Ingress", Name: "ing-current", Ready: true},
			}},
		},
	}
	evt := NewK8sResourceEvent(metav1.TypeMeta{
		Kind:       "Ingress",
		APIVersion: "networking.k8s.io/v1",
	}, ingress.ObjectMeta, "update", false)

	err := tracker.syncAppGroupResourceTrackedDerivedState(evt, NewAppGroupWrapper(group, true))

	assert.NoError(t, err)
	assert.Equal(t, []string{"http://current.example.com"}, group.GetDomains())
}
