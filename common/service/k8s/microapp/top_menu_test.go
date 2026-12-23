package microapp

import (
	k3ktypes "github.com/w7panel/w7panel/common/service/k8s/user/k3k/types"
	zpktypes "github.com/w7panel/w7panel/common/service/k8s/zpk/types"
	microappv1 "github.com/w7panel/w7panel/k8s/pkg/apis/microapp/v1alpha1"
	userv1 "github.com/w7panel/w7panel/k8s/pkg/apis/user/v1alpha1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"reflect"
	"testing"
)

func topMenuFixture(name, group, order string) microappv1.MicroApp {
	labels := map[string]string{}
	if group != "" {
		labels[resourceGroupLabel] = group
	}
	if order != "" {
		labels["w7panel.com/order"] = order
	}
	return microappv1.MicroApp{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "default", Labels: labels},
		Spec: microappv1.MicroAppSpec{
			Bindings: []microappv1.Bindings{
				{Name: "founder", Support: "thirdparty_cd", Menu: []microappv1.Menu{{Do: "#/settings", Title: "设置"}}},
				{Name: "normal", Support: "thirdparty_cd", Menu: []microappv1.Menu{{Do: "#/home", Title: "首页"}}},
			},
			ConfigV2: microappv1.MicroAppConfig2{Props: microappv1.Props{RoleConfig: microappv1.RoleConfig{"founder": {}, "normal": {}}}},
		},
	}
}

func TestTopMenuOnlyIncludesRootApplication(t *testing.T) {
	root := topMenuFixture("release", "release", "0")
	child := topMenuFixture("release-child", "release", "1")
	// Even a child with zero order must not be mistaken for its parent.
	childZero := topMenuFixture("release-other", "release", "0")
	otherRoot := topMenuFixture("other-release", "other-release", "0")
	items := []microappv1.MicroApp{child, root, childZero, otherRoot}
	before := make([]microappv1.MicroApp, len(items))
	for i := range items {
		before[i] = *items[i].DeepCopy()
	}
	for _, role := range []string{"founder", "normal"} {
		got := filterTopMicroApps(items, role)
		names := []string{}
		for _, item := range got {
			names = append(names, item.Name)
		}
		if !reflect.DeepEqual(names, []string{"release", "other-release"}) {
			t.Fatalf("%s: top entries = %v", role, names)
		}
	}
	if !reflect.DeepEqual(items, before) {
		t.Fatal("top-menu filtering modified application menus")
	}
	// If the parent is not visible, do not promote a child as its replacement.
	delete(items[1].Spec.ConfigV2.Props.RoleConfig, "normal")
	if got := filterTopMicroApps(items, "normal"); len(got) != 1 || got[0].Name != "other-release" {
		t.Fatalf("invisible root promoted child: %+v", got)
	}
}

func TestTopMenuRootMetadataCompatibility(t *testing.T) {
	for _, tc := range []struct {
		name, group, order, from string
		want                     bool
	}{
		{"legacy", "", "", "", false},
		{"legacy-zero", "", "0", "", false},
		{"legacy-child", "", "2", "", false},
		{"dynamic-market", "", "9999", "", false},
		{"root", "root", "", "", true},
		{"child", "root", "", "", false},
		{"root-root", "root", "0", "root", true},
		{"root-child-root", "root", "0", "root", false},
		{"release-root", "release-root", "0", "", true},
		{"wrong-root", "root", "0", "", false},
	} {
		t.Run(tc.name+tc.from, func(t *testing.T) {
			item := topMenuFixture(tc.name, tc.group, tc.order)
			if tc.from != "" {
				item.Labels["microapp.w7.cc/from"] = tc.from
			}
			if got := isPrimaryMicroApp(item); got != tc.want {
				t.Fatalf("primary application = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestTopMenuRetainsRoleAndPluginFilters(t *testing.T) {
	root := topMenuFixture("root", "root", "0")
	plugin := *root.DeepCopy()
	plugin.Annotations = map[string]string{zpktypes.ResourceManifestType: "gateway-plugin"}
	singleRole := *root.DeepCopy()
	singleRole.Spec.Bindings = singleRole.Spec.Bindings[:1]
	missingRole := *root.DeepCopy()
	delete(missingRole.Spec.ConfigV2.Props.RoleConfig, "normal")
	for _, item := range []microappv1.MicroApp{plugin, singleRole, missingRole} {
		if got := filterTopMicroApps([]microappv1.MicroApp{item}, "normal"); len(got) != 0 {
			t.Fatal("existing top-menu filters no longer apply")
		}
	}
}

func TestSystemGroupUsesExplicitMicroAppGroup(t *testing.T) {
	replace := MicroAppReplace{K3kUser: k3ktypes.NewK3kUser(&userv1.User{})}
	for _, group := range []string{"shop.v2", ""} {
		item := topMenuFixture("console-root", group, "")
		result := replace.Replace(t.Context(), map[string]string{"group": "${system.group}"}, "normal", &item)
		if result["group"] != group {
			t.Fatalf("system.group = %q, want %q", result["group"], group)
		}
	}
}
