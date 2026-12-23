package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"testing"
)

func TestClusterScopeRoundTrip(t *testing.T) {
	for _, ns := range []string{"default", "buyer"} {
		group := &AppGroup{ObjectMeta: metav1.ObjectMeta{Name: "mysql", Namespace: ns}}
		stored := group.ClusterCopy()
		expected := "mysql"
		if ns != "default" {
			expected = ns + ".mysql"
		}
		if stored.Name != expected || stored.Namespace != "" || stored.Labels[NamespaceLabel] != ns {
			t.Fatal(stored.ObjectMeta)
		}
		logical := stored.LogicalCopy()
		if logical.Name != "mysql" || logical.Namespace != ns || stored.Namespace != "" {
			t.Fatal(logical.ObjectMeta)
		}
	}
}

func TestGroupNameAndOwnership(t *testing.T) {
	group := (&AppGroup{ObjectMeta: metav1.ObjectMeta{Name: "team.demo", Namespace: "team"}}).ClusterCopy()
	if ClusterName("default", "team.demo") != "team.demo" || group.CheckNamespace("default") == nil || group.Name != "team.team.demo" || group.LogicalCopy().Name != "team.demo" {
		t.Fatal(group.ObjectMeta)
	}
}

func TestRestoreNamesAndNamespaces(t *testing.T) {
	list := AppGroupList{Items: []AppGroup{
		{ObjectMeta: metav1.ObjectMeta{Name: "mysql", Labels: map[string]string{NamespaceLabel: "default"}}},
		{ObjectMeta: metav1.ObjectMeta{Name: "team.mysql", Labels: map[string]string{NamespaceLabel: "team"}}},
	}}
	list.RestoreNamesAndNamespaces()
	for i, ns := range []string{"default", "team"} {
		if group := list.Items[i]; group.Name != "mysql" || group.Namespace != ns {
			t.Fatalf("unexpected group: %s/%s", group.Namespace, group.Name)
		}
	}
}

func TestGroupIdentityUsesStoredName(t *testing.T) {
	for _, name := range []string{"shop", "team.shop", "team.team.shop", "unrelated-name"} {
		group := &AppGroup{ObjectMeta: metav1.ObjectMeta{Name: name, Labels: map[string]string{NamespaceLabel: "team"}}}
		group.Annotations = map[string]string{"meta.helm.sh/release-name": "actual", "meta.helm.sh/release-namespace": "team"}
		logical := group.LogicalCopy()
		if logical.HelmReleaseName() != "actual" || group.HelmReleaseName() != "actual" {
			t.Fatalf("lost Helm release for %q", name)
		}
		if group.GroupName() != name || logical.GroupName() != name || logical.DeepCopy().ClusterCopy().Name != name {
			t.Fatalf("lost stored name %q", name)
		}
	}
}
