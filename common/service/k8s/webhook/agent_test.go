package webhook

import (
	"context"
	"testing"

	admissionv1 "k8s.io/api/admission/v1"
	registration "k8s.io/api/admissionregistration/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"
)

func TestAgentTargetKeepsAppGroupPolicy(t *testing.T) {
	config := buildMutatingWebhookConfiguration(webhookTLSConfig{
		Port: agentWebhookPort, CABundle: []byte("ca"), InjectCAFrom: "default/agent-webhook",
	}, "agent-webhook", "default", getHookName()+"-jobs", appGroupMutationRules())
	rule := config.Webhooks[0]
	if *rule.FailurePolicy != registration.Fail || len(rule.MatchConditions) != 2 || rule.MatchConditions[1].Name != "allow-agent-bootstrap" ||
		*rule.ClientConfig.Service.Port != agentWebhookPort || *rule.ClientConfig.Service.Path != "/mutate" ||
		string(rule.ClientConfig.CABundle) != "ca" {
		t.Fatalf("unexpected Agent rule: %+v", rule)
	}
}

func TestMigrationAdmissionBlocksNonOwnerDuringRestore(t *testing.T) {
	ctx := context.Background()
	client := fake.NewSimpleClientset(&corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Namespace: "kube-system", Name: migrationState},
		Data:       map[string]string{"phase": "restore", "user": "upgrade"},
	})
	called := false
	handler := MigrationAdmission(client, admission.HandlerFunc(func(context.Context, admission.Request) admission.Response {
		called = true
		return admission.Allowed("normal")
	}))
	request := admission.Request{AdmissionRequest: admissionv1.AdmissionRequest{
		Resource: metav1.GroupVersionResource{Group: "w7panel.com", Resource: "appgroups"},
	}}
	request.UserInfo.Username = "another-user"
	if handler.Handle(ctx, request).Allowed || called {
		t.Fatal("another user bypassed the migration guard")
	}
	request.UserInfo.Username = "upgrade"
	if !handler.Handle(ctx, request).Allowed || called {
		t.Fatal("restore owner must be allowed without normal mutation")
	}
	if err := client.CoreV1().ConfigMaps("kube-system").Delete(ctx, migrationState, metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	if !handler.Handle(ctx, request).Allowed || !called {
		t.Fatal("normal mutation must resume after the migration")
	}
}
