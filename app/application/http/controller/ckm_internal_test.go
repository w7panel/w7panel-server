package controller

import (
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

func TestCKMIntegrationRequiresServiceAccountLabel(t *testing.T) {
	if ckmIntegrated(&corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Annotations: map[string]string{ckmIntegrationLabel: "true"}}}) {
		t.Fatal("annotation must not authorize CKM integration")
	}
	if !ckmIntegrated(&corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{ckmIntegrationLabel: "true"}}}) {
		t.Fatal("CKM integration label must authorize access")
	}
}

func TestCKMFounderUserCopiesOnlyPortableFields(t *testing.T) {
	user := &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "w7panel.com/v1alpha1", "kind": "User",
		"metadata": map[string]interface{}{"name": "owner", "uid": "host-uid", "resourceVersion": "42"},
		"spec":     map[string]interface{}{"role": "normal", "cloudOpenid": "owner-openid"},
		"status":   map[string]interface{}{"ready": true},
	}}
	copy := ckmFounderUser(user)
	if copy.GetUID() != "" || copy.GetResourceVersion() != "" || copy.Object["status"] != nil {
		t.Fatalf("host metadata leaked into child user: %#v", copy.Object)
	}
	if role, _, _ := unstructured.NestedString(copy.Object, "spec", "role"); role != "founder" {
		t.Fatalf("child user role = %q", role)
	}
	if cloud, _, _ := unstructured.NestedString(copy.Object, "spec", "cloudOpenid"); cloud != "owner-openid" {
		t.Fatalf("child user cloud identity = %q", cloud)
	}
	if role, _, _ := unstructured.NestedString(user.Object, "spec", "role"); role != "normal" {
		t.Fatal("source user was modified")
	}
}

func TestCKMAudienceMustMatch(t *testing.T) {
	if ckmHasAudience(nil) || ckmHasAudience([]string{"kubernetes.default.svc"}) || !ckmHasAudience([]string{"w7panel-ckm"}) {
		t.Fatal("CKM token audience check failed")
	}
}
