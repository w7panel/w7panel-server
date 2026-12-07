package types

import (
	"encoding/json"
	cloudservice "github.com/w7corp/sdk-open-cloud-go/service"
	"github.com/w7panel/w7panel/common/service/config"
	"testing"

	userv1alpha1 "github.com/w7panel/w7panel/k8s/pkg/apis/user/v1alpha1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestToArrayKeepsUserMenuAndRole(t *testing.T) {
	user := NewK3kUser(&userv1alpha1.User{
		ObjectMeta: metav1.ObjectMeta{Name: "demo"},
		Spec: userv1alpha1.UserSpec{
			Role:      "normal",
			MenuRules: []string{"zpk"},
		},
	})

	if user.ToArray()[W7_ROLE] != "normal" {
		t.Fatal("user role was overridden")
	}
	var menuRules []string
	if err := json.Unmarshal([]byte(user.ToArray()[W7_MENU]), &menuRules); err != nil {
		t.Fatalf("unmarshal menu rules: %v", err)
	}
	if !containsMenu(menuRules, "zpk") {
		t.Fatalf("menu rules = %v, want zpk retained", menuRules)
	}
}

func containsMenu(menuRules []string, menu string) bool {
	for _, rule := range menuRules {
		if rule == menu {
			return true
		}
	}
	return false
}

func TestUserNamespaceUsesMetadataAndKeepsLegacyFallback(t *testing.T) {
	for _, tc := range []struct{ name, namespace, format, want string }{
		{"console-123", "k3k-console-123", "2", "k3k-console-123"},
		{"cloud-123", "cloud-123", "2", "cloud-123"},
		{"legacy", "", "", "k3k-legacy"},
	} {
		u := NewK3kUser(&userv1alpha1.User{ObjectMeta: metav1.ObjectMeta{Name: tc.name, Annotations: map[string]string{userv1alpha1.UserFormatAnnotation: tc.format, userv1alpha1.UserNamespaceAnnotation: tc.namespace}}})
		if got := u.GetK3kNamespace(); got != tc.want {
			t.Fatalf("%s namespace=%s want %s", tc.name, got, tc.want)
		}
		if u.ToArray()[K3K_NAMESPACE] != tc.want {
			t.Fatal("userinfo namespace diverges")
		}
	}
}

func TestPartialCloudProfileDoesNotOverwriteBoundIdentity(t *testing.T) {
	u := NewK3kUser(&userv1alpha1.User{Spec: userv1alpha1.UserSpec{Cloud: &userv1alpha1.W7Config{UID: "123", OpenID: "open-123"}}})
	u.ReplaceW7Config(&config.W7Config{UserInfo: &cloudservice.ResultUserinfo{Nickname: "legacy-nickname"}})
	if u.Spec.CloudUID() != "123" || u.Spec.CloudOpenID() != "open-123" {
		t.Fatal("partial profile overwrote identity")
	}
}
