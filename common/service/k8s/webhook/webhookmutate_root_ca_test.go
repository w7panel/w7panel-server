package webhook

import (
	"strings"
	"testing"

	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
)

func TestPodMutationIsNotLimitedToDefaultNamespace(t *testing.T) {
	for _, condition := range readChartWebhookRules(t).PanelConditions {
		if strings.Contains(condition.Expression, `request.namespace == "default"`) {
			t.Fatalf("Pod mutation is still limited by condition %q", condition.Name)
		}
	}
}

func TestChildOperationsIncludePodMutationForRootCA(t *testing.T) {
	assertPodMutationRule(t, readChartWebhookRules(t).Child)
}

func TestDefaultOperationsIncludePodMutationForRootCA(t *testing.T) {
	assertPodMutationRule(t, readChartWebhookRules(t).Panel)
}

func assertPodMutationRule(t *testing.T, rules []admissionregistrationv1.RuleWithOperations) {
	t.Helper()
	for _, rule := range rules {
		if containsString(rule.APIGroups, "") && containsString(rule.APIVersions, "v1") &&
			containsString(rule.Resources, "pods") && containsOperation(rule.Operations, admissionregistrationv1.Create) &&
			containsOperation(rule.Operations, admissionregistrationv1.Update) {
			return
		}
	}
	t.Fatal("Pod CREATE/UPDATE mutation rule is required for root CA injection")
}

func containsString(values []string, expected string) bool {
	for _, value := range values {
		if value == expected {
			return true
		}
	}
	return false
}

func containsOperation(values []admissionregistrationv1.OperationType, expected admissionregistrationv1.OperationType) bool {
	for _, value := range values {
		if value == expected {
			return true
		}
	}
	return false
}
