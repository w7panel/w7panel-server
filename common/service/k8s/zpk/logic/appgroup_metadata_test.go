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
	current.Annotations["w7panel.com/shells"] = "[{}]"
	desired.Annotations = map[string]string{"w7panel.com/domains": "new", "w7panel.com/image_version": "8.3", "example.org/custom": "value"}
	current.Labels = map[string]string{appv1.DenyDeleteLabel: "true", appv1.AddonTypeLabel: "docker", "role.w7.cc/admin": "true", "w7panel.com/default-domain": "true"}
	desired.Labels = map[string]string{appv1.AddonTypeLabel: "tradition"}
	replaceAppGroupMetadata(current, desired)
	if !maps.Equal(current.Labels, map[string]string{appv1.AddonTypeLabel: "tradition", "role.w7.cc/admin": "true", "w7panel.com/default-domain": "true"}) {
		t.Fatalf("stale labels: %v", current.Labels)
	}
	if current.GetDefaultDomain() != "" || len(current.GetDomains()) != 0 {
		t.Fatal("installation must not import obsolete domain annotations")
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

func TestUpgradeAppGroupMetadataKeepsObservedDomains(t *testing.T) {
	current, desired := &appv1.AppGroup{}, &appv1.AppGroup{}
	current.Status.Summary = &appv1.AppGroupSummary{DefaultDomain: "https://live.test", Domains: []string{"https://live.test"}}
	desired.Status.Summary = &appv1.AppGroupSummary{DefaultDomain: "https://new.test", Domains: []string{}}
	replaceAppGroupMetadata(current, desired)
	if current.GetDefaultDomain() != "https://live.test" || !slices.Equal(current.GetDomains(), []string{"https://live.test"}) {
		t.Fatal("upgrade replaced the live route")
	}
	current.Status.Summary.DefaultDomain = ""
	replaceAppGroupMetadata(current, desired)
	if current.GetDefaultDomain() != "https://new.test" || !slices.Equal(current.GetDomains(), []string{"https://live.test"}) {
		t.Fatal("setting a missing default must retain observed routes")
	}
	current.Status.Summary = nil
	replaceAppGroupMetadata(current, desired)
	if current.GetDefaultDomain() != "https://new.test" || len(current.GetDomains()) != 0 {
		t.Fatal("empty group did not receive its new preferred host")
	}
}

func TestUpgradeAppGroupMetadataUsesAddonTypeOnly(t *testing.T) {
	const legacy = "w7.cc/manifest-type"
	for _, tc := range []struct {
		name              string
		label, annotation bool
		addonType         string
	}{
		{"label only", true, false, "tradition"},
		{"annotation only", false, true, "tradition"},
		{"type changed", true, true, "tradition"},
		{"type omitted", true, true, ""},
		{"new keys only", false, false, "docker"},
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
			wantLabels, wantAnnotations := maps.Clone(current.Labels), maps.Clone(current.Annotations)
			maps.Copy(wantLabels, desired.Labels)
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

func TestAppGroupUpgradeRemovesObsoleteExtensions(t *testing.T) {
	current, desired := &appv1.AppGroup{}, &appv1.AppGroup{}
	current.Labels = map[string]string{"w7panel.com/core-app": "true", "addon.w7panel.com/deny-delete": "true"}
	current.Annotations = map[string]string{"addon.w7panel.com/obsolete": "x", "app.w7panel.com/inject-root-ca": "true", "example.org/user": "keep", "w7panel.com/template-reservations": "pending"}
	desired.Annotations = map[string]string{"addon.w7panel.com/new": "y"}
	replaceAppGroupMetadata(current, desired)
	if len(current.Labels) != 0 || !maps.Equal(current.Annotations, map[string]string{"example.org/user": "keep", "w7panel.com/template-reservations": "pending", "addon.w7panel.com/new": "y"}) {
		t.Fatal(current.ObjectMeta)
	}
}

func TestUpgradeAppGroupMetadataRefreshesCallback(t *testing.T) {
	current, desired := &appv1.AppGroup{}, &appv1.AppGroup{}
	current.Annotations = map[string]string{
		"w7.cc/ticket": "history", "w7panel.com/ticket": "old", "w7panel.com/notify-installed": "true",
		"addon.w7panel.com/ticket": "previous", "addon.w7panel.com/panel-install-url": "previous",
		"addon.w7panel.com/notify-installed": "true",
	}
	desired.Annotations = map[string]string{"addon.w7panel.com/ticket": "new"}
	replaceAppGroupMetadata(current, desired)
	if ticket, panel, sent := current.InstallCallback(); ticket != "new" || panel != "" || sent {
		t.Fatal("upgrade must replace the callback as a unit")
	}
	desired.Annotations = nil
	replaceAppGroupMetadata(current, desired)
	if ticket, _, _ := current.InstallCallback(); ticket != "" {
		t.Fatal("removing the current ticket must not re-enable a historical ticket")
	}
}
