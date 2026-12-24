package microapp

import (
	"context"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"testing"

	zpktypes "github.com/w7panel/w7panel/common/service/k8s/zpk/types"
	microappv1 "github.com/w7panel/w7panel/k8s/pkg/apis/microapp/v1alpha1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestPanelRoleBindingCount(t *testing.T) {
	tests := []struct {
		name     string
		bindings []microappv1.Bindings
		want     int
	}{
		{
			name: "functional binding does not promote single-role app",
			bindings: []microappv1.Bindings{
				{Name: "founder", Support: "thirdparty_cd"},
				{Name: "zpk-market", Support: "thirdparty_cd"},
				{Name: "test", Support: "thirdparty_cd"},
			},
			want: 1,
		},
		{
			name: "all supported panel roles count",
			bindings: []microappv1.Bindings{
				{Name: "founder", Support: "thirdparty_cd"},
				{Name: "super", Support: "thirdparty_cd"},
				{Name: "normal", Support: "thirdparty_cd"},
				{Name: "zpk-market1", Support: "thirdparty_cd"},
			},
			want: 3,
		},
		{
			name: "other support type does not count",
			bindings: []microappv1.Bindings{
				{Name: "founder", Support: "internal"},
				{Name: "normal", Support: "thirdparty_cd"},
			},
			want: 1,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			item := microappv1.MicroApp{Spec: microappv1.MicroAppSpec{Bindings: tt.bindings}}
			if got := panelRoleBindingCount(item); got != tt.want {
				t.Fatalf("panelRoleBindingCount() = %d, want %d", got, tt.want)
			}
		})
	}
}

func TestIsPluginMicroApp(t *testing.T) {
	tests := []struct {
		name string
		item microappv1.MicroApp
		want bool
	}{
		{
			name: "legacy panel plugin marker",
			item: microappv1.MicroApp{ObjectMeta: metav1.ObjectMeta{
				Annotations: map[string]string{"w7panel.com/manifest-type": "gateway-plugin"},
			}},
			want: false,
		},
		{
			name: "pre-migration plugin marker",
			item: microappv1.MicroApp{ObjectMeta: metav1.ObjectMeta{
				Annotations: map[string]string{"w7.cc/manifest-type": "gateway-plugin"},
			}},
			want: false,
		},
		{
			name: "addon marker overrides legacy plugin marker",
			item: microappv1.MicroApp{ObjectMeta: metav1.ObjectMeta{
				Annotations: map[string]string{"w7panel.com/manifest-type": "gateway-plugin", "addon.w7panel.com/manifest-type": "native"},
			}},
			want: false,
		},
		{
			name: "plugin microapp",
			item: microappv1.MicroApp{ObjectMeta: metav1.ObjectMeta{
				Name:        "rate-limit",
				Annotations: map[string]string{zpktypes.ResourceManifestType: "gateway-plugin"},
			}},
			want: true,
		},
		{
			name: "normal microapp",
			item: microappv1.MicroApp{ObjectMeta: metav1.ObjectMeta{
				Name:        "store",
				Annotations: map[string]string{zpktypes.ResourceManifestType: "native"},
			}},
			want: false,
		},
		{
			name: "microapp without manifest type",
			item: microappv1.MicroApp{ObjectMeta: metav1.ObjectMeta{
				Name: "legacy-app",
			}},
			want: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := isPluginMicroApp(tt.item); got != tt.want {
				t.Fatalf("isPluginMicroApp() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestListTopRoleUsesAuthenticatedPanelRole(t *testing.T) {
	if got := listTopRole("not-a-jwt", " founder "); got != "founder" {
		t.Fatalf("listTopRole() = %q, want founder", got)
	}
}

func TestListTopRoleFallsBackToLegacyToken(t *testing.T) {
	if got := listTopRole("not-a-jwt", ""); got != "normal" {
		t.Fatalf("listTopRole() = %q, want normal", got)
	}
}

func TestGetMicroAppUsesExactNamespace(t *testing.T) {
	scheme := runtime.NewScheme()
	_ = microappv1.AddToScheme(scheme)
	root := &microappv1.MicroApp{ObjectMeta: metav1.ObjectMeta{Name: "demo", Namespace: "default"}}
	user := &microappv1.MicroApp{ObjectMeta: metav1.ObjectMeta{Name: "demo", Namespace: "user-ns"}}
	api := fake.NewClientBuilder().WithScheme(scheme).WithObjects(root, user).Build()
	app, err := getMicroApp(context.Background(), api, "user-ns", "demo")
	if err != nil || app.Namespace != "user-ns" {
		t.Fatalf("app=%+v err=%v", app, err)
	}
	_, err = getMicroApp(context.Background(), api, "other-user", "demo")
	if !apierrors.IsNotFound(err) {
		t.Fatalf("must not fall back to default: %v", err)
	}
}

func TestTopMenuNamesMatchInfoLookup(t *testing.T) {
	for _, tc := range []struct{ namespace, name, want string }{
		{"default", "shop", "shop-root"},
		{"team", "shop", "shop"},
		{"team", "shop-root", "shop-root"},
	} {
		item := &microappv1.MicroApp{ObjectMeta: metav1.ObjectMeta{Namespace: tc.namespace, Name: tc.name}}
		filterMicroapp(item, "founder")
		if item.Name != tc.want {
			t.Errorf("top entry %s/%s: got %q, want %q", tc.namespace, tc.name, item.Name, tc.want)
		}
	}
}
