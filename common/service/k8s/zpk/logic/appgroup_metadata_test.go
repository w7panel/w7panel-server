package logic

import (
	"maps"
	"slices"
	"testing"

	appv1 "github.com/w7panel/w7panel/k8s/pkg/apis/appgroup/v1alpha1"
)

func TestUpgradeAppGroupMetadata(t *testing.T) {
	current, desired := &appv1.AppGroup{}, &appv1.AppGroup{}
	current.Annotations = map[string]string{"w7.cc/domains": "old", "w7panel.com/domains": "current", "w7panel.com/default-domain": "default", "w7.cc/icon": "legacy", "w7.cc/ports": "[]", "w7.cc/ticket": "previous"}
	current.Annotations["w7panel.com/image_version"] = "8.2"
	current.Annotations["w7panel.com/install-id"] = "previous"
	desired.Annotations = map[string]string{"w7panel.com/domains": "new", "w7panel.com/image_version": "8.3", "example.org/custom": "value"}
	current.Labels = map[string]string{appv1.DenyDeleteLabel: "true", appv1.AddonTypeLabel: "docker", "role.w7.cc/admin": "true"}
	desired.Labels = map[string]string{appv1.AddonTypeLabel: "tradition"}
	replaceAppGroupMetadata(current, desired)
	if !maps.Equal(current.Labels, map[string]string{appv1.AddonTypeLabel: "tradition", "role.w7.cc/admin": "true"}) {
		t.Fatalf("stale labels: %v", current.Labels)
	}
	got := current.Annotations
	want := map[string]string{
		"w7.cc/domains": "old", "w7.cc/icon": "legacy", "w7.cc/ports": "[]", "w7.cc/ticket": "previous",
		"w7panel.com/domains": "current", "w7panel.com/default-domain": "default",
		"w7panel.com/image_version": "8.3", "example.org/custom": "value",
	}
	if !maps.Equal(got, want) {
		t.Fatalf("metadata: %v", got)
	}
}

func TestUpgradeAppGroupMetadataLegacyType(t *testing.T) {
	const legacy = "w7.cc/manifest-type"
	for _, tc := range []struct {
		name              string
		label, annotation bool
		addonType, want   string
	}{
		{"label only", true, false, "docker", "docker"},
		{"annotation only", false, true, "docker", "docker"},
		{"type changed", true, true, "tradition", "tradition"},
		{"type omitted", true, true, "", "docker"},
		{"new keys only", false, false, "docker", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			current, desired := &appv1.AppGroup{}, &appv1.AppGroup{}
			current.Labels = map[string]string{"w7.cc/core-app": "true"}
			if tc.label {
				current.Labels[legacy] = "docker"
			}
			if tc.annotation {
				current.Annotations = map[string]string{legacy: "docker"}
			}
			if tc.addonType != "" {
				desired.Labels = map[string]string{appv1.AddonTypeLabel: tc.addonType}
			}
			wantLabels, wantAnnotations := map[string]string{"w7.cc/core-app": "true"}, map[string]string{}
			maps.Copy(wantLabels, desired.Labels)
			if tc.label {
				wantLabels[legacy] = tc.want
			}
			if tc.annotation {
				wantAnnotations[legacy] = tc.want
			}
			replaceAppGroupMetadata(current, desired)
			if !maps.Equal(current.Labels, wantLabels) || !maps.Equal(current.Annotations, wantAnnotations) {
				t.Fatalf("labels=%v annotations=%v", current.Labels, current.Annotations)
			}
			if desired.Labels[legacy] != "" || desired.Annotations[legacy] != "" {
				t.Fatal("legacy type leaked into the new installation metadata")
			}
		})
	}
}

func TestUpgradeAppGroupMetadataPreservesCategoryAndFinalizers(t *testing.T) {
	current, desired := &appv1.AppGroup{}, &appv1.AppGroup{}
	current.Labels = map[string]string{appv1.ResourceTypeLabel: "batch"}
	current.Finalizers = []string{"example.org/hold", appv1.Finalizer}
	desired.Labels = map[string]string{appv1.ResourceTypeLabel: "apps"}
	desired.Finalizers = []string{"w7panel.com/finalizer"}
	replaceAppGroupMetadata(current, desired)
	replaceAppGroupMetadata(current, desired)
	if current.Labels[appv1.ResourceTypeLabel] != "batch" || !slices.Equal(current.Finalizers, []string{"example.org/hold", appv1.Finalizer}) {
		t.Fatalf("labels=%v finalizers=%v", current.Labels, current.Finalizers)
	}
}
