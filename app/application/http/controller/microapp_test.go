package controller

import (
	"net/http/httptest"
	"testing"

	microappv1 "github.com/w7panel/w7panel/k8s/pkg/apis/microapp/v1alpha1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestMicroAppGroupName(t *testing.T) {
	tests := []struct {
		name string
		item *microappv1.MicroApp
		want string
	}{
		{
			name: "group label",
			item: &microappv1.MicroApp{ObjectMeta: metav1.ObjectMeta{
				Name:   "child-microapp",
				Labels: map[string]string{"w7panel.com/group-name": "parent-appgroup"},
			}},
			want: "parent-appgroup",
		},
		{
			name: "missing group label",
			item: &microappv1.MicroApp{ObjectMeta: metav1.ObjectMeta{
				Name: "legacy-microapp",
			}},
			want: "",
		},
		{
			name: "nil item",
			want: "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := microAppGroupName(tt.item); got != tt.want {
				t.Fatalf("microAppGroupName() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestNormalMicroAppsRequireGroupLabel(t *testing.T) {
	list := &microappv1.MicroAppList{Items: []microappv1.MicroApp{
		{ObjectMeta: metav1.ObjectMeta{Name: "shop.v2"}},
		{ObjectMeta: metav1.ObjectMeta{Name: "admin-ui", Labels: map[string]string{"w7panel.com/group-name": "shop.v2"}}},
	}}
	items := normalMicroApps(httptest.NewRequest("GET", "https://panel.test/", nil), list)
	if len(items) != 1 || items[0].URL != "https://panel.test/appgroup/shop.v2/micro" {
		t.Fatalf("unexpected menu entries: %+v", items)
	}
}
