package config

import (
	"crypto/x509"
	"crypto/x509/pkix"
	"strings"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

func TestW7ConfigAlwaysReportsFreeEdition(t *testing.T) {
	config := &W7Config{License: &x509.Certificate{
		Subject:  pkix.Name{Province: []string{"company"}},
		NotAfter: time.Now().Add(time.Hour),
	}}
	data := config.ToArray()
	if data["license_type"] != "free" {
		t.Fatalf("license_type = %v, want free", data["license_type"])
	}
	for _, key := range []string{"license_id", "license_end_time", "license_is_expired"} {
		if _, ok := data[key]; ok {
			t.Errorf("ToArray() still exposes %q", key)
		}
	}
}

func TestUserConfigToW7ConfigReadsCloudMap(t *testing.T) {
	config, err := userConfigToW7Config("console-75780", map[string]interface{}{
		"clusterId": "test-cluster-id",
	})
	if err != nil {
		t.Fatalf("userConfigToW7Config() error = %v", err)
	}
	if config.ClusterId != "test-cluster-id" {
		t.Fatalf("ClusterId = %v, want test-cluster-id", config.ClusterId)
	}
}

func TestNestedUserCloudConfigUsesCloudField(t *testing.T) {
	obj := &unstructured.Unstructured{
		Object: map[string]interface{}{
			"spec": map[string]interface{}{
				"cloud": map[string]interface{}{
					"clusterId": "test-cluster-id",
				},
			},
		},
	}

	config, ok, err := nestedUserCloudConfig(obj)
	if err != nil {
		t.Fatalf("nestedUserCloudConfig() error = %v", err)
	}
	if !ok {
		t.Fatal("nestedUserCloudConfig() ok = false, want true")
	}
	if config["clusterId"] != "test-cluster-id" {
		t.Fatalf("clusterId = %v, want test-cluster-id", config["clusterId"])
	}
}

func TestNestedUserCloudConfigDoesNotReadLegacyW7Config(t *testing.T) {
	obj := &unstructured.Unstructured{
		Object: map[string]interface{}{
			"spec": map[string]interface{}{
				"w7Config": map[string]interface{}{
					"clusterId": "legacy-cluster-id",
				},
			},
		},
	}

	_, ok, err := nestedUserCloudConfig(obj)
	if err != nil {
		t.Fatalf("nestedUserCloudConfig() error = %v", err)
	}
	if ok {
		t.Fatal("nestedUserCloudConfig() read legacy w7Config, want only cloud")
	}
}

func TestSetNestedUserCloudConfigWritesOnlyCloudField(t *testing.T) {
	obj := &unstructured.Unstructured{Object: map[string]interface{}{}}

	err := setNestedUserCloudConfig(obj, map[string]interface{}{
		"clusterId": "test-cluster-id",
	})
	if err != nil {
		t.Fatalf("setNestedUserCloudConfig() error = %v", err)
	}

	cloud, ok, err := unstructured.NestedMap(obj.Object, "spec", "cloud")
	if err != nil {
		t.Fatalf("NestedMap(spec.cloud) error = %v", err)
	}
	if !ok {
		t.Fatal("spec.cloud not found")
	}
	if cloud["clusterId"] != "test-cluster-id" {
		t.Fatalf("clusterId = %v, want test-cluster-id", cloud["clusterId"])
	}
	if _, ok, _ := unstructured.NestedMap(obj.Object, "spec", "w7Config"); ok {
		t.Fatal("legacy spec.w7Config should not be written")
	}
}

func TestUserConfigToW7ConfigMissingCloudError(t *testing.T) {
	_, err := userConfigToW7Config("admin", nil)
	if err == nil {
		t.Fatal("expected error for missing cloud config")
	}
	if !strings.Contains(err.Error(), "cloud config") {
		t.Fatalf("error = %q, want cloud config", err.Error())
	}
}

func TestMergeMissingUserCloudConfigPreservesExistingValues(t *testing.T) {
	existing := map[string]interface{}{
		"clusterId": "new-cluster",
		"userInfo":  map[string]interface{}{"openId": "new-openid"},
	}
	incoming := map[string]interface{}{
		"clusterId":   "old-cluster",
		"userInfo":    map[string]interface{}{"openId": "old-openid"},
		"accessToken": "old-token",
	}

	merged, changed := mergeMissingUserCloudConfig(existing, incoming)
	if !changed {
		t.Fatal("mergeMissingUserCloudConfig() changed = false, want true")
	}
	if merged["clusterId"] != "new-cluster" {
		t.Fatalf("clusterId = %v, want new-cluster", merged["clusterId"])
	}
	if merged["userInfo"].(map[string]interface{})["openId"] != "new-openid" {
		t.Fatalf("userInfo.openId = %v, want new-openid", merged["userInfo"].(map[string]interface{})["openId"])
	}
	if merged["accessToken"] != "old-token" {
		t.Fatalf("accessToken = %v, want old-token", merged["accessToken"])
	}
}

func TestCloudConfigRefreshPreservesIdentityAndExtensions(t *testing.T) {
	obj := &unstructured.Unstructured{Object: map[string]interface{}{"spec": map[string]interface{}{"cloud": map[string]interface{}{
		"uid": "123", "openid": "open-123", "refreshToken": "refresh", "custom": "keep", "accessToken": "old",
	}}}}
	if err := setNestedUserCloudConfig(obj, map[string]interface{}{"accessToken": "new"}); err != nil {
		t.Fatal(err)
	}
	for key, want := range map[string]string{"uid": "123", "openid": "open-123", "refreshToken": "refresh", "custom": "keep", "accessToken": "new"} {
		got, _, _ := unstructured.NestedString(obj.Object, "spec", "cloud", key)
		if got != want {
			t.Fatalf("%s=%s", key, got)
		}
	}
	if nestedCloudId(obj) != "123" {
		t.Fatal("new cloud uid not read")
	}
}
