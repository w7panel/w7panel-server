package webhook

import "testing"

func TestChildAgentWebhookSkipsHostWorkloads(t *testing.T) {
	for _, rule := range readChartWebhookRules(t).Child {
		for _, resource := range rule.Resources {
			switch resource {
			case "deployments", "daemonsets", "statefulsets", "services", "configmaps":
				t.Fatalf("child webhook must not watch host resource %q", resource)
			}
		}
	}
}
