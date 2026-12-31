package v1alpha1

import (
	"os"
	"regexp"
	"testing"

	"github.com/stretchr/testify/require"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/yaml"
)

func TestSchedulingUsesOnlyAppGroup(t *testing.T) {
	scheme := runtime.NewScheme()
	require.NoError(t, AddToScheme(scheme))
	require.True(t, scheme.Recognizes(SchemeGroupVersion.WithKind("AppGroup")))
	require.False(t, scheme.Recognizes(SchemeGroupVersion.WithKind("Workload")))
	require.False(t, scheme.Recognizes(SchemeGroupVersion.WithKind("WorkloadList")))
	_, err := os.Stat("../../../../../kodata/crds/w7panel.com_workloads.yaml")
	require.ErrorIs(t, err, os.ErrNotExist)
}

func TestAppGroupStatusOptionalForVeleroRestore(t *testing.T) {
	data, err := os.ReadFile("../../../../../kodata/crds/w7panel.com_appgroups.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var crd apiextensionsv1.CustomResourceDefinition
	if err := yaml.Unmarshal(data, &crd); err != nil {
		t.Fatal(err)
	}
	schema := crd.Spec.Versions[0].Schema.OpenAPIV3Schema
	for _, required := range schema.Required {
		if required == "status" {
			t.Fatal("AppGroup status must be optional so Velero can create a restored object")
		}
	}
	if _, ok := schema.Properties["status"]; !ok {
		t.Fatal("AppGroup status schema must remain defined")
	}
}

func TestInstallHasOptionalJob(t *testing.T) {
	data, err := os.ReadFile("../../../../../kodata/crds/w7panel.com_appgroups.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var crd apiextensionsv1.CustomResourceDefinition
	if err := yaml.Unmarshal(data, &crd); err != nil {
		t.Fatal(err)
	}
	status := crd.Spec.Versions[0].Schema.OpenAPIV3Schema.Properties["status"]
	install := status.Properties["install"]
	if install.Properties["id"].Type != "string" {
		t.Fatal("missing install.id")
	}
	job := install.Properties["job"]
	if job.Type != "object" || len(job.Properties) != 2 || job.Properties["name"].Type != "string" || job.Properties["namespace"].Type != "string" || len(job.Required) != 2 {
		t.Fatal("install.job must reference exactly one Job by namespace and name")
	}
	if _, exists := install.Properties["items"]; exists {
		t.Fatal("unexpected install.items")
	}
	for _, key := range install.Required {
		if key == "job" {
			t.Fatal("direct installs do not have a Job")
		}
	}
}

func TestNetworkStatusDeepCopy(t *testing.T) {
	group := &AppGroup{Status: AppGroupStatus{Network: &NetworkStatus{Domains: []string{"http://old.test"}, DefaultDomain: "http://old.test"}}}
	copy := group.DeepCopy()
	copy.Status.Network.Domains[0] = "http://new.test"
	copy.Status.Network.DefaultDomain = "http://new.test"
	if group.GetDomains()[0] != "http://old.test" || group.GetDefaultDomain() != "http://old.test" {
		t.Fatal("network status shared with informer cache")
	}
}

func TestRuntimeDoesNotCompleteInstallation(t *testing.T) {
	group := AppGroup{Spec: AppGroupSpec{Install: &InstallSpec{Version: "2"}}}
	group.Status.Runtime.Items = []AppGroupItemStatus{{Kind: "Deployment", Ready: true}}
	for _, job := range []*InstallJobRef{nil, {Name: "installer", Namespace: "default"}} {
		for _, phase := range []string{StatusDeploying, StatusUnknown, StatusFailed} {
			group.Status.Install = InstallStatus{Phase: phase, Version: "1", Job: job}
			group.ComputeStatus()
			if !group.Status.Runtime.Ready || group.Status.Install.Phase != phase || group.Status.Install.Version != "1" {
				t.Fatalf("runtime changed install status: %+v", group.Status)
			}
			group.SetInstallPhase(StatusDeployed)
			if group.Status.Install.Version != "2" {
				t.Fatal("success must promote version")
			}
		}
	}
}

func TestAppGroupNetwork(t *testing.T) {
	data, err := os.ReadFile("../../../../../kodata/crds/w7panel.com_appgroups.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var crd apiextensionsv1.CustomResourceDefinition
	if err := yaml.Unmarshal(data, &crd); err != nil {
		t.Fatal(err)
	}
	spec := crd.Spec.Versions[0].Schema.OpenAPIV3Schema.Properties["spec"]
	network := crd.Spec.Versions[0].Schema.OpenAPIV3Schema.Properties["status"].Properties["network"]
	domains := network.Properties["domains"]
	if network.Type != "object" || network.Properties["defaultDomain"].Type != "string" || domains.Type != "array" || domains.Items == nil || domains.Items.Schema == nil || domains.Items.Schema.Type != "string" {
		t.Fatal("missing status.network domain schema")
	}
	field := spec.Properties["network"].Properties["domainTemplate"]
	pattern := regexp.MustCompile(field.Pattern)
	if field.Type != "string" || !pattern.MatchString("") || !pattern.MatchString("abc.*.w7.com") ||
		pattern.MatchString("*.*.example.com") || pattern.MatchString("example.com") {
		t.Fatalf("unexpected domainTemplate schema: %+v", field)
	}
	g := &AppGroup{Spec: AppGroupSpec{Network: &NetworkSpec{DomainTemplate: "abc.*.w7.com"}}}
	copy := g.DeepCopy()
	copy.Spec.Network.DomainTemplate = ""
	if g.Spec.Network.DomainTemplate != "abc.*.w7.com" {
		t.Fatal("network shared between copies")
	}
}

func TestPodResourceOverrideSchemaAndDeepCopy(t *testing.T) {
	data, err := os.ReadFile("../../../../../kodata/crds/w7panel.com_appgroups.yaml")
	require.NoError(t, err)
	var crd apiextensionsv1.CustomResourceDefinition
	require.NoError(t, yaml.Unmarshal(data, &crd))
	spec := crd.Spec.Versions[0].Schema.OpenAPIV3Schema.Properties["spec"]
	overrides := spec.Properties["scheduling"].Properties["resourceOverrides"]
	require.Equal(t, "object", overrides.Type)
	require.NotNil(t, overrides.AdditionalProperties)
	for _, field := range []string{"limits", "requests", "annotations"} {
		values := overrides.AdditionalProperties.Schema.Properties[field]
		require.NotNil(t, values.AdditionalProperties)
		require.Equal(t, "string", values.AdditionalProperties.Schema.Type)
		require.Nil(t, values.AdditionalProperties.Schema.MinLength)
	}
	const target = "team/Deployment/web"
	s := SchedulingSpec{ResourceOverrides: map[string]PodResourceOverride{
		target: {Limits: map[string]string{"cpu": ""}, Requests: map[string]string{"cpu": "1"}, Annotations: map[string]string{"kubernetes.io/egress-bandwidth": "1M"}},
	}}
	clone := s.DeepCopy()
	edit := clone.ResourceOverrides[target]
	edit.Limits["cpu"] = "2"
	edit.Requests["cpu"] = "2"
	edit.Annotations["kubernetes.io/egress-bandwidth"] = "2M"
	delete(clone.ResourceOverrides, target)
	require.Equal(t, map[string]string{"cpu": ""}, s.ResourceOverrides[target].Limits)
	require.Equal(t, "1", s.ResourceOverrides[target].Requests["cpu"])
	require.Equal(t, "1M", s.ResourceOverrides[target].Annotations["kubernetes.io/egress-bandwidth"])
}
