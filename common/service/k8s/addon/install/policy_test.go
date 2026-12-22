package install

import (
	"strings"
	"testing"

	addon "github.com/w7panel/w7panel/k8s/pkg/apis/addon/v1alpha1"
	installationv1 "github.com/w7panel/w7panel/k8s/pkg/apis/bootstrapinstallation/v1alpha1"
	installapi "github.com/w7panel/w7panel/k8s/pkg/apis/zpkinstall/v1alpha1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
)

func validInstallation() *installationv1.BootstrapInstallation {
	return &installationv1.BootstrapInstallation{
		ObjectMeta: metav1.ObjectMeta{Name: "w7panel-default-higress", UID: types.UID("installation-uid")},
		Spec: installationv1.BootstrapInstallationSpec{
			Artifact: installationv1.ArtifactReference{Name: "higress", Type: installationv1.ArtifactTypeZPK, Identifie: "w7panel-higress", Source: "https://zpk.w7.cc/info/higress"},
			Target:   installationv1.ArtifactTarget{ReleaseName: "w7panel-higress", Namespace: "default"},
		},
	}
}

func TestValidateInstallation(t *testing.T) {
	base := validInstallation()
	tests := []struct {
		name    string
		mutate  func(*installationv1.BootstrapInstallation)
		wantErr string
	}{
		{name: "valid"},
		{name: "empty user reference", mutate: func(item *installationv1.BootstrapInstallation) {
			item.Spec.UserRef = &addon.UserReference{}
		}, wantErr: "userRef 必须包含 name 和 uid"},
		{name: "http rejected", mutate: func(item *installationv1.BootstrapInstallation) {
			item.Spec.Artifact.Source = "http://zpk.w7.cc/info/higress"
		}, wantErr: "仅支持 HTTPS"},
		{name: "credentials rejected", mutate: func(item *installationv1.BootstrapInstallation) {
			item.Spec.Artifact.Source = "https://user:password@zpk.w7.cc/info/higress"
		}, wantErr: "用户名或密码"},
		{name: "unsupported type", mutate: func(item *installationv1.BootstrapInstallation) { item.Spec.Artifact.Type = "Helm" }, wantErr: "仅 ZPK"},
		{name: "invalid helm value", mutate: func(item *installationv1.BootstrapInstallation) {
			item.Spec.InstallOptions.HelmValues = map[string]string{"service.type": "value,with,commas"}
		}, wantErr: "helmValues"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			item := base.DeepCopy()
			if test.mutate != nil {
				test.mutate(item)
			}
			err := validateInstallation(item)
			if test.wantErr == "" && err != nil {
				t.Fatalf("validateInstallation() error = %v", err)
			}
			if test.wantErr != "" && (err == nil || !strings.Contains(err.Error(), test.wantErr)) {
				t.Fatalf("validateInstallation() error = %v, want %q", err, test.wantErr)
			}
		})
	}
}

func TestInstallationSettingsMaxRetries(t *testing.T) {
	tests := []struct {
		name       string
		maxRetries *int32
		want       int32
	}{
		{name: "default", want: defaultMaxRetries},
		{name: "zero", maxRetries: ptr.To[int32](0), want: 0},
		{name: "custom", maxRetries: ptr.To[int32](5), want: 5},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			item := validInstallation()
			item.Spec.Strategy.MaxRetries = test.maxRetries
			if got := installationSettings(item).MaxRetries; got != test.want {
				t.Fatalf("MaxRetries = %d, want %d", got, test.want)
			}
		})
	}
}

func TestIsLatestVersion(t *testing.T) {
	for _, version := range []string{"latest", " LATEST "} {
		if !isLatestVersion(version) {
			t.Fatalf("isLatestVersion(%q) = false, want true", version)
		}
	}
	for _, version := range []string{"", "1.2.3"} {
		if isLatestVersion(version) {
			t.Fatalf("isLatestVersion(%q) = true, want false", version)
		}
	}
}

func TestNeedsArtifactVersionLookup(t *testing.T) {
	tests := []struct {
		name      string
		target    string
		installed string
		want      bool
	}{
		{name: "empty target queries latest", installed: "1.0.0", want: true},
		{name: "latest target queries latest", target: " latest ", installed: "1.0.0", want: true},
		{name: "different fixed version queries", target: "2.0.0", installed: "1.0.0", want: true},
		{name: "same fixed version skips", target: "2.0.0", installed: "v2.0.0", want: false},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := needsArtifactUpdate(test.target, test.installed); got != test.want {
				t.Fatalf("needsArtifactUpdate(%q, %q) = %v, want %v", test.target, test.installed, got, test.want)
			}
		})
	}
}

func TestOperationIDUsesInstallationUID(t *testing.T) {
	item := validInstallation()
	first := operationID(item)
	item.Spec.Artifact.Version = "2.0.0"
	if second := operationID(item); second != first {
		t.Fatal("operation ID must remain stable when the spec changes")
	}
	item.UID = types.UID("another-installation-uid")
	if second := operationID(item); second == first {
		t.Fatal("operation ID must change with the installation UID")
	}
}

func TestExecutionIDChangesAcrossAttempts(t *testing.T) {
	seen := map[string]bool{}
	for range 100 {
		id := executionID()
		if len(id) != 12 || seen[id] {
			t.Fatalf("invalid or reused execution ID: %q", id)
		}
		seen[id] = true
	}
}

func TestTargetNamespace(t *testing.T) {
	item := validInstallation()
	item.Spec.Target.Namespace = ""
	if got := targetNamespace(item); got != "default" {
		t.Fatalf("default namespace = %q", got)
	}
	if err := validateInstallation(item); err != nil {
		t.Fatalf("omitted bootstrap namespace rejected: %v", err)
	}
	item.Spec.Target.Namespace = "existing"
	if got := targetNamespace(item); got != "existing" {
		t.Fatalf("legacy target namespace = %q", got)
	}
	item.Namespace = "tenant"
	if got := targetNamespace(item); got != "tenant" {
		t.Fatalf("record namespace not authoritative: %q", got)
	}
}

func TestInstallAppGroupResources(t *testing.T) {
	task := &installapi.Install{ObjectMeta: metav1.ObjectMeta{Name: "suite", Namespace: "team"}, Spec: installapi.ZpkInstallSpec{ReleaseName: "suite", RepoURL: "https://example.test/suite", UpdatePolicy: "Manual"}}
	before := installConfigurationDigest(bootstrapFor(task))
	task.Spec.Scheduling = &installapi.InstallScheduling{}
	task.Spec.Scheduling.ResourceLimits.Resources = corev1.ResourceList{"cpu": resource.MustParse("1500m"), "memory": resource.MustParse("2Gi")}
	item := bootstrapFor(task)
	if before == installConfigurationDigest(item) {
		t.Fatal("quota-only change did not affect install digest")
	}
	if err := validateInstallation(item); err != nil {
		t.Fatal(err)
	}
	installer := &zpkArtifactInstaller{}
	_, execution, err := installer.installRequest(t.Context(), item)
	if err != nil || execution.AppGroupResources.Cpu().MilliValue() != 1500 || execution.AppGroupResources.Memory().String() != "2Gi" {
		t.Fatalf("quota = %v, err=%v", execution.AppGroupResources, err)
	}
	delete(execution.AppGroupResources, "cpu")
	item.Spec.Request.Scheduling.ResourceLimits.Resources["memory"] = resource.MustParse("-1Gi")
	if len(item.Spec.Request.Scheduling.ResourceLimits.Resources) != 2 || task.Spec.Scheduling.ResourceLimits.Resources.Memory().String() != "2Gi" {
		t.Fatal("quota aliases source")
	}
	if err := validateInstallation(item); err == nil {
		t.Fatal("negative quota accepted")
	}
	_, execution, err = installer.installRequest(t.Context(), validInstallation())
	if err != nil || execution.AppGroupResources != nil {
		t.Fatal("bootstrap supplied group quota", err)
	}
}

func TestBootstrapInstallAppGroupResources(t *testing.T) {
	item := validInstallation()
	before := installConfigurationDigest(item)
	item.Spec.Scheduling = &installapi.InstallScheduling{}
	item.Spec.Scheduling.ResourceLimits.Resources = corev1.ResourceList{
		"cpu": resource.MustParse("1500m"), "memory": resource.MustParse("0"),
	}
	if before == installConfigurationDigest(item) {
		t.Fatal("quota-only change did not affect bootstrap digest")
	}
	if err := validateInstallation(item); err != nil {
		t.Fatal(err)
	}
	cloned := item.DeepCopy()
	_, execution, err := (&zpkArtifactInstaller{}).installRequest(t.Context(), cloned)
	if err != nil {
		t.Fatal(err)
	}
	clear, ok := execution.AppGroupResources["memory"]
	if !ok || !clear.IsZero() || execution.AppGroupResources.Cpu().MilliValue() != 1500 {
		t.Fatalf("quota update or explicit clear lost: %v", execution.AppGroupResources)
	}
	delete(execution.AppGroupResources, "cpu")
	if cloned.Spec.Scheduling.ResourceLimits.Resources.Cpu().MilliValue() != 1500 {
		t.Fatal("execution mutated declaration")
	}
	cloned.Spec.Scheduling.ResourceLimits.Resources["cpu"] = resource.MustParse("-1")
	if validateInstallation(cloned) == nil || validateInstallation(item) != nil {
		t.Fatal("negative quota accepted or deep copy mutated original")
	}
}
