package v1alpha1

import (
	"strings"
	"testing"
)

func TestDesiredDependencyLabels(t *testing.T) {
	labels, err := DesiredDependencyLabels([]AppGroupDependency{{Name: "tradition-release"}})
	if err != nil {
		t.Fatal(err)
	}
	if labels["w7panel.com/depends.appgroup.tradition-release"] != "true" {
		t.Fatalf("unexpected dependency labels: %#v", labels)
	}
}

func TestDependencyLabelKeyBoundaries(t *testing.T) {
	limit := "team." + strings.Repeat("x", 41)
	for _, name := range []string{"mysql-xxx", limit} {
		key, err := DependencyLabelKey(name)
		if err != nil || key != "w7panel.com/depends.appgroup."+name {
			t.Fatalf("dependency %q: %q, %v", name, key, err)
		}
	}
	for _, invalid := range []string{"", "bad/name", "team..shop", limit + "x"} {
		if _, err := DependencyLabelKey(invalid); err == nil {
			t.Errorf("invalid dependency accepted: %s", invalid)
		}
	}
}
