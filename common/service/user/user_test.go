package user

import (
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

func TestFromUnstructuredReadsCloudFields(t *testing.T) {
	obj := &unstructured.Unstructured{Object: map[string]interface{}{
		"metadata": map[string]interface{}{"name": "cloud-user"},
		"spec": map[string]interface{}{
			"cloudId":       "10001",
			"cloudOpenid":   "openid-10001",
			"cloudNickname": "cloud user",
		},
	}}

	u, err := FromUnstructured(obj)
	if err != nil {
		t.Fatalf("FromUnstructured() error = %v", err)
	}
	if u.Spec.CloudUID() != "10001" {
		t.Fatalf("CloudId = %q, want 10001", u.Spec.CloudUID())
	}
	if u.Spec.CloudOpenID() != "openid-10001" {
		t.Fatalf("CloudOpenid = %q, want openid-10001", u.Spec.CloudOpenID())
	}
	if u.Spec.Base.Login.Nickname != "cloud user" {
		t.Fatalf("CloudNickname = %q, want cloud user", u.Spec.Base.Login.Nickname)
	}
}

func TestFromUnstructuredReadsLegacyConsoleFields(t *testing.T) {
	obj := &unstructured.Unstructured{Object: map[string]interface{}{
		"metadata": map[string]interface{}{"name": "legacy-user"},
		"spec": map[string]interface{}{
			"consoleId":       "10002",
			"consoleOpenid":   "openid-10002",
			"consoleNickname": "legacy user",
		},
	}}

	u, err := FromUnstructured(obj)
	if err != nil {
		t.Fatalf("FromUnstructured() error = %v", err)
	}
	if u.Spec.CloudUID() != "10002" {
		t.Fatalf("CloudId = %q, want 10002", u.Spec.CloudUID())
	}
	if u.Spec.CloudOpenID() != "openid-10002" {
		t.Fatalf("CloudOpenid = %q, want openid-10002", u.Spec.CloudOpenID())
	}
	if u.Spec.Base.Login.Nickname != "legacy user" {
		t.Fatalf("CloudNickname = %q, want legacy user", u.Spec.Base.Login.Nickname)
	}
}

func TestToUnstructuredWritesOnlyCloudFields(t *testing.T) {
	obj, err := ToUnstructured("cloud-user", Spec{
		Base: Base{Login: BaseLogin{Nickname: "new user"}},
		Cloud: &W7Config{UID: "10003", OpenID: "openid-10003",
			ClusterId: "cluster-10003",
		},
	})
	if err != nil {
		t.Fatalf("ToUnstructured() error = %v", err)
	}

	if got, _, _ := unstructured.NestedString(obj.Object, "spec", "cloud", "uid"); got != "10003" {
		t.Fatalf("spec.cloudId = %q, want 10003", got)
	}
	if got, _, _ := unstructured.NestedString(obj.Object, "spec", "cloud", "clusterId"); got != "cluster-10003" {
		t.Fatalf("spec.cloud.clusterId = %q, want cluster-10003", got)
	}
	if _, ok, _ := unstructured.NestedString(obj.Object, "spec", "consoleId"); ok {
		t.Fatal("legacy spec.consoleId should not be written")
	}
	if _, ok, _ := unstructured.NestedString(obj.Object, "spec", "consoleOpenid"); ok {
		t.Fatal("legacy spec.consoleOpenid should not be written")
	}
	if _, ok, _ := unstructured.NestedString(obj.Object, "spec", "consoleNickname"); ok {
		t.Fatal("legacy spec.consoleNickname should not be written")
	}
}

func TestSetLoginTimePreservesCloudConfig(t *testing.T) {
	obj := &unstructured.Unstructured{Object: map[string]interface{}{
		"metadata": map[string]interface{}{"name": "cloud-user"},
		"spec": map[string]interface{}{
			"cloud": map[string]interface{}{
				"thirdpartyCDToken": "refreshed-token",
				"cdTokenExpireTime": int64(1234567890),
			},
		},
	}}

	if err := setLoginTime(obj, "2026-09-09 16:00:00"); err != nil {
		t.Fatalf("setLoginTime() error = %v", err)
	}
	if got, _, _ := unstructured.NestedString(obj.Object, "spec", "loginTime"); got != "2026-09-09 16:00:00" {
		t.Fatalf("spec.loginTime = %q", got)
	}
	if got, _, _ := unstructured.NestedString(obj.Object, "spec", "cloud", "thirdpartyCDToken"); got != "refreshed-token" {
		t.Fatalf("spec.cloud.thirdpartyCDToken = %q, want refreshed-token", got)
	}
}
