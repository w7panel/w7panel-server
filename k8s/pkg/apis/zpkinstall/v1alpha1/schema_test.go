package v1alpha1

import (
	"context"
	apiext "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions"
	extv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	validation "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/validation"
	structural "k8s.io/apiextensions-apiserver/pkg/apiserver/schema"
	schemacel "k8s.io/apiextensions-apiserver/pkg/apiserver/schema/cel"
	"k8s.io/apimachinery/pkg/util/validation/field"
	"os"
	"sigs.k8s.io/yaml"
	"testing"
)

func TestZpkInstallCRDSchema(t *testing.T) {
	data, err := os.ReadFile("../../../../../kodata/crds/addon.w7panel.com_installs.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var crd extv1.CustomResourceDefinition
	if err = yaml.Unmarshal(data, &crd); err != nil {
		t.Fatal(err)
	}
	var internal apiext.CustomResourceDefinition
	if err = extv1.Convert_v1_CustomResourceDefinition_To_apiextensions_CustomResourceDefinition(&crd, &internal, nil); err != nil {
		t.Fatal(err)
	}
	// The API server defaults this field before validating the CRD.
	internal.Spec.Conversion = &apiext.CustomResourceConversion{Strategy: apiext.NoneConverter}
	internal.Status.StoredVersions = []string{"v1alpha1"}
	if errs := validation.ValidateCustomResourceDefinition(context.Background(), &internal); len(errs) > 0 {
		t.Fatal(errs)
	}
	root, err := structural.NewStructural(internal.Spec.Validation.OpenAPIV3Schema)
	if err != nil {
		t.Fatal(err)
	}
	validator := schemacel.NewValidator(root, true, 10000000)
	original := map[string]interface{}{"apiVersion": "addon.w7panel.com/v1alpha1", "kind": "Install", "metadata": map[string]interface{}{"name": "app"}, "spec": map[string]interface{}{"repoUrl": "https://example.com/one", "releaseName": "app", "installOptions": []interface{}{}}}
	if errs, _ := validator.Validate(context.Background(), field.NewPath(""), root, original, nil, 10000000); len(errs) != 0 {
		t.Fatalf("create rejected: %v", errs)
	}
	if errs, _ := validator.Validate(context.Background(), field.NewPath(""), root, original, original, 10000000); len(errs) != 0 {
		t.Fatalf("unchanged spec rejected: %v", errs)
	}
	changed := map[string]interface{}{"apiVersion": "addon.w7panel.com/v1alpha1", "kind": "Install", "metadata": map[string]interface{}{"name": "app"}, "spec": map[string]interface{}{"repoUrl": "https://example.com/two", "releaseName": "app", "installOptions": []interface{}{}}}
	if errs, _ := validator.Validate(context.Background(), field.NewPath(""), root, changed, original, 10000000); len(errs) == 0 {
		t.Fatal("spec change accepted")
	}
	enabledChange := map[string]interface{}{"apiVersion": "addon.w7panel.com/v1alpha1", "kind": "Install", "metadata": map[string]interface{}{"name": "app"}, "spec": map[string]interface{}{"repoUrl": "https://example.com/one", "releaseName": "app", "installOptions": []interface{}{}, "enabled": false, "version": "2.0.0"}}
	if errs, _ := validator.Validate(context.Background(), field.NewPath(""), root, enabledChange, original, 10000000); len(errs) != 0 {
		t.Fatalf("lifecycle spec updates rejected: %v", errs)
	}
	spec := crd.Spec.Versions[0].Schema.OpenAPIV3Schema.Properties["spec"]
	resources := spec.Properties["scheduling"].Properties["resourceLimits"].Properties["resources"]
	if resources.Type != "object" || resources.AdditionalProperties == nil || resources.AdditionalProperties.Schema == nil || !resources.AdditionalProperties.Schema.XIntOrString {
		t.Fatal("scheduling.resourceLimits.resources must accept Kubernetes quantities")
	}
	enabledChange["spec"].(map[string]any)["scheduling"] = map[string]any{"resourceLimits": map[string]any{
		"resources": map[string]any{"cpu": "1500m", "memory": "2Gi", "nvidia.com/gpu": int64(0)},
	}}
	if errs, _ := validator.Validate(context.Background(), field.NewPath(""), root, enabledChange, original, 10000000); len(errs) != 0 {
		t.Fatalf("quota update rejected: %v", errs)
	}
	for _, obsolete := range []string{"panelTokenRef", "appGroupResources"} {
		if _, exists := spec.Properties[obsolete]; exists {
			t.Fatalf("obsolete field %s remains in Install schema", obsolete)
		}
	}
	for field, kind := range map[string]string{"dnsProfileId": "string", "autoResolve": "boolean", "reinstall": "boolean"} {
		if spec.Properties[field].Type != kind {
			t.Fatalf("missing interactive installation field %s", field)
		}
	}
	if len(spec.XValidations) < 3 {
		t.Fatal("identity and target immutability validations are missing")
	}
	if retries := spec.Properties["maxRetries"]; retries.Type != "integer" || retries.Format != "int32" || retries.Minimum == nil || *retries.Minimum != 0 {
		t.Fatalf("maxRetries schema is missing or invalid: %#v", retries)
	}
	status := crd.Spec.Versions[0].Schema.OpenAPIV3Schema.Properties["status"]
	if retries := status.Properties["retryCount"]; retries.Type != "integer" || retries.Format != "int32" || retries.Minimum == nil || *retries.Minimum != 0 {
		t.Fatalf("retryCount schema is missing or invalid: %#v", retries)
	}
	option := spec.Properties["installOptions"].Items.Schema
	for _, field := range []string{"K8sToken", "RealToken", "IsChild", "serviceAccountName", "buildImageSuccessUrl", "installId"} {
		if _, ok := option.Properties[field]; ok {
			t.Fatalf("internal field exposed: %s", field)
		}
	}
}
