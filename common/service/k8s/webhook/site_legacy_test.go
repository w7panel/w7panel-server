package webhook

import (
	"context"
	"slices"
	"testing"

	sitev1 "github.com/w7panel/w7panel/k8s/pkg/apis/site/v1alpha1"
	admissionv1 "k8s.io/api/admission/v1"
	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"
)

func TestLegacySiteWebhookRules(t *testing.T) {
	chart := readChartWebhookRules(t)
	for _, rules := range [][]admissionregistrationv1.RuleWithOperations{chart.CRDs, chart.ChildCRDs} {
		found := false
		for _, rule := range rules {
			found = found || slices.Contains(rule.APIGroups, "w7panel.w7.com") && slices.Contains(rule.Resources, "sites")
		}
		if !found {
			t.Fatal("missing legacy Site webhook rule")
		}
	}
}

func TestLegacySiteIsMirroredWithoutStatus(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := sitev1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	client := fake.NewClientBuilder().WithScheme(scheme).Build()
	mutator := NewResourceMutator(client, nil)
	request := admission.Request{AdmissionRequest: admissionv1.AdmissionRequest{
		Kind:   metav1.GroupVersionKind{Group: "w7panel.w7.com", Version: "v1alpha1", Kind: "Site"},
		Object: runtime.RawExtension{Raw: []byte(`{"apiVersion":"w7panel.w7.com/v1alpha1","kind":"Site","metadata":{"name":"example"},"spec":{"host":"example.com","siteIdentifier":"site-id"},"status":{"phase":"Completed","appSecret":"legacy-secret"}}`)},
	}}
	response := mutator.handleSite(context.Background(), request)
	if !response.Allowed {
		t.Fatalf("legacy Site rejected: %v", response.Result)
	}

	got := &sitev1.Site{}
	if err := client.Get(context.Background(), types.NamespacedName{Name: "example"}, got); err != nil {
		t.Fatal(err)
	}
	if got.Spec.Host != "example.com" || got.Spec.SiteIdentifier != "site-id" {
		t.Fatalf("mirrored Site spec = %+v", got.Spec)
	}
	if got.Status.Phase != "" || got.Status.AppSecret != "" {
		t.Fatal("legacy Site status was copied")
	}
}

func TestLegacySiteDoesNotOverwriteCurrentOrMirrorDryRun(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := sitev1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	current := &sitev1.Site{ObjectMeta: metav1.ObjectMeta{Name: "example"}, Spec: sitev1.SiteSpec{Host: "current.example.com", SiteIdentifier: "current"}}
	client := fake.NewClientBuilder().WithScheme(scheme).WithObjects(current).Build()
	mutator := NewResourceMutator(client, nil)
	raw := runtime.RawExtension{Raw: []byte(`{"apiVersion":"w7panel.w7.com/v1alpha1","kind":"Site","metadata":{"name":"example"},"spec":{"host":"legacy.example.com","siteIdentifier":"legacy"}}`)}
	request := admission.Request{AdmissionRequest: admissionv1.AdmissionRequest{Kind: metav1.GroupVersionKind{Group: "w7panel.w7.com", Version: "v1alpha1", Kind: "Site"}, Object: raw}}
	if response := mutator.handleSite(context.Background(), request); !response.Allowed {
		t.Fatalf("legacy Site rejected: %v", response.Result)
	}
	got := &sitev1.Site{}
	if err := client.Get(context.Background(), types.NamespacedName{Name: "example"}, got); err != nil {
		t.Fatal(err)
	}
	if got.Spec.Host != "current.example.com" {
		t.Fatalf("current Site overwritten: %q", got.Spec.Host)
	}

	dryRun := true
	request.DryRun = &dryRun
	request.Object.Raw = []byte(`{"apiVersion":"w7panel.w7.com/v1alpha1","kind":"Site","metadata":{"name":"dry-run"},"spec":{"host":"dry.example.com","siteIdentifier":"dry"}}`)
	if response := mutator.handleSite(context.Background(), request); !response.Allowed {
		t.Fatalf("dry-run Site rejected: %v", response.Result)
	}
	if err := client.Get(context.Background(), types.NamespacedName{Name: "dry-run"}, &sitev1.Site{}); err == nil {
		t.Fatal("dry-run Site was mirrored")
	}
}
