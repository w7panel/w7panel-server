package webhook

import (
	"context"
	"testing"

	appgroupv1 "github.com/w7panel/w7panel/k8s/pkg/apis/appgroup/v1alpha1"
	microappv1 "github.com/w7panel/w7panel/k8s/pkg/apis/microapp/v1alpha1"
	admissionv1 "k8s.io/api/admission/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"
)

func TestLegacyMicroAppWebhookGroupsAndExistingTarget(t *testing.T) {
	chart := readChartWebhookRules(t)
	for _, rules := range [][]string{chart.CRDs[0].APIGroups, chart.ChildCRDs[0].APIGroups} {
		for _, group := range []string{"microapp.w7.cc", "w7panel.w7.com"} {
			found := false
			for _, actual := range rules {
				found = found || actual == group
			}
			if !found {
				t.Fatalf("missing legacy MicroApp webhook group %q", group)
			}
		}
	}

	scheme := runtime.NewScheme()
	if err := microappv1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	current := &microappv1.MicroApp{ObjectMeta: metav1.ObjectMeta{Name: "metrics", Namespace: "default"}}
	current.Spec.Title = "current"
	client := fake.NewClientBuilder().WithScheme(scheme).WithObjects(current).Build()
	mutator := NewResourceMutator(client, nil)
	for _, group := range []string{"microapp.w7.cc", "w7panel.w7.com"} {
		request := admission.Request{AdmissionRequest: admissionv1.AdmissionRequest{
			Kind:      metav1.GroupVersionKind{Group: group, Version: "v1alpha1", Kind: "MicroApp"},
			Namespace: "default",
			Object:    runtime.RawExtension{Raw: []byte(`{"apiVersion":"` + group + `/v1alpha1","kind":"MicroApp","metadata":{"name":"metrics","namespace":"default"},"spec":{"title":"legacy"}}`)},
		}}
		response := mutator.handleMicroApp(context.Background(), request)
		if !response.Allowed {
			t.Fatalf("group %s rejected: %v", group, response.Result)
		}
	}
	got := &microappv1.MicroApp{}
	if err := client.Get(context.Background(), types.NamespacedName{Namespace: "default", Name: "metrics"}, got); err != nil {
		t.Fatal(err)
	}
	if got.Spec.Title != "current" {
		t.Fatalf("current MicroApp overwritten: %q", got.Spec.Title)
	}
}

func TestIntermediateMicroAppIsMirrored(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := appgroupv1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := microappv1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	group := &appgroupv1.AppGroup{ObjectMeta: metav1.ObjectMeta{Name: "mysql", Namespace: "default", UID: "group-uid"}}
	client := fake.NewClientBuilder().WithScheme(scheme).WithObjects(group.ClusterCopy()).Build()
	mutator := NewResourceMutator(client, nil)
	request := admission.Request{AdmissionRequest: admissionv1.AdmissionRequest{
		Kind:      metav1.GroupVersionKind{Group: "w7panel.w7.com", Version: "v1alpha1", Kind: "MicroApp"},
		Namespace: "default",
		Object:    runtime.RawExtension{Raw: []byte(`{"apiVersion":"w7panel.w7.com/v1alpha1","kind":"MicroApp","metadata":{"name":"mysql-menu","namespace":"default","labels":{"w7panel.com/group-name":"mysql"}},"spec":{"title":"metrics"}}`)},
	}}
	response := mutator.handleMicroApp(context.Background(), request)
	if !response.Allowed {
		t.Fatalf("legacy MicroApp rejected: %v", response.Result)
	}
	got := &microappv1.MicroApp{}
	if err := client.Get(context.Background(), types.NamespacedName{Namespace: "default", Name: "mysql-menu"}, got); err != nil {
		t.Fatal(err)
	}
	if got.Spec.Title != "metrics" {
		t.Fatalf("mirrored MicroApp title = %q", got.Spec.Title)
	}
	if len(got.OwnerReferences) != 1 || got.OwnerReferences[0].UID != group.UID {
		t.Fatalf("mirrored MicroApp owner references = %+v", got.OwnerReferences)
	}
}
