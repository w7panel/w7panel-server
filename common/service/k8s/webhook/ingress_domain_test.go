package webhook

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
	api "github.com/w7panel/w7panel/k8s/pkg/apis/appgroup/v1alpha1"
	admissionv1 "k8s.io/api/admission/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"
)

func TestIngressDomainTemplate(t *testing.T) {
	scheme := runtime.NewScheme()
	require.NoError(t, clientgoscheme.AddToScheme(scheme))
	require.NoError(t, api.AddToScheme(scheme))
	group := &api.AppGroup{ObjectMeta: metav1.ObjectMeta{Name: "shop", Labels: map[string]string{api.NamespaceLabel: "default"}}, Spec: api.AppGroupSpec{Network: &api.NetworkSpec{DomainTemplate: "abc.*.w7.com"}}}
	svc := func(ns, name string, labels map[string]string) *corev1.Service {
		return &corev1.Service{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name, Labels: labels}}
	}
	backend := func(name string) networkingv1.HTTPIngressPath {
		return networkingv1.HTTPIngressPath{Path: "/", Backend: networkingv1.IngressBackend{Service: &networkingv1.IngressServiceBackend{Name: name, Port: networkingv1.ServiceBackendPort{Number: 80}}}}
	}
	rule := func(name, host string) *networkingv1.Ingress {
		ing := testIngress("root", "default", host)
		ing.Spec.Rules[0].HTTP = &networkingv1.HTTPIngressRuleValue{Paths: []networkingv1.HTTPIngressPath{backend(name)}}
		return ing
	}
	bound := map[string]string{api.GroupNameKey: "shop"}
	path := rule("api", "abc.demo.w7.com")
	path.Name = "path"
	path.Labels = map[string]string{"parents": "root"}
	shared := svc("shared", "api", bound)
	shared.Annotations = map[string]string{"meta.helm.sh/release-namespace": "default", "meta.helm.sh/release-name": "release"}
	reader := fake.NewClientBuilder().WithScheme(scheme).WithObjects(group, path, shared,
		svc("default", "api", bound), svc("default", "web", bound), svc("team", "api", bound),
		svc("default", "legacy", map[string]string{"group": "shop"}),
		svc("default", "free", map[string]string{"group": "shop", api.GroupNameKey: "other"})).Build()
	check := func(now, old *networkingv1.Ingress, ok bool) {
		t.Helper()
		err := validateIngressDomains(t.Context(), reader, now, old)
		if ok {
			require.NoError(t, err)
		} else {
			require.ErrorContains(t, err, "abc.*.w7.com")
		}
	}
	const bad = "other.example.com"
	const good = "abc.demo.w7.com"
	for _, name := range []string{"web", "api", "legacy"} {
		check(rule(name, good), nil, true)
		check(rule(name, bad), nil, false)
	}
	check(rule("free", bad), nil, true)
	check(rule("web", bad), rule("api", bad), false)
	check(rule("api", bad), rule("api", good), false)
	old := rule("api", bad)
	now := old.DeepCopy()
	now.Spec.TLS = []networkingv1.IngressTLS{{Hosts: []string{bad}}}
	check(now, old, true)
	now.Namespace = "team"
	check(now, nil, true)
	now.Namespace = "shared"
	check(now, nil, false)
	now = rule("free", bad)
	now.Spec.Rules[0].HTTP.Paths = append(now.Spec.Rules[0].HTTP.Paths, backend("web"))
	check(now, nil, false)
	now = rule("free", good)
	now.Annotations = map[string]string{"w7.cc/child-hosts": `[{"name":"a","host":"other.example.com"}]`}
	check(now, nil, false) // alias also targets the bound child path
	check(now, now.DeepCopy(), true)
	require.NoError(t, reader.Create(t.Context(), now))
	check(path, nil, false) // an added path must honor the parent's existing aliases
	check(path, path.DeepCopy(), true)
	now = rule("api", good)
	now.Annotations = map[string]string{"w7.cc/child-hosts": `[{"name":"a","host":"other.example.com"}]`}
	check(now, nil, false)
	check(now, now.DeepCopy(), true)
	now.Annotations = nil
	now.Spec.Rules = append(now.Spec.Rules, rule("web", bad).Spec.Rules[0])
	raw, err := json.Marshal(now)
	require.NoError(t, err)
	m := NewResourceMutator(reader, nil)
	resp := m.handleIngress(t.Context(), admission.Request{AdmissionRequest: admissionv1.AdmissionRequest{Operation: admissionv1.Create, Object: runtime.RawExtension{Raw: raw}}})
	require.False(t, resp.Allowed)
	require.Contains(t, resp.Result.Message, "abc.*.w7.com")
}
