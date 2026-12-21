package webhook

import (
	"github.com/google/cel-go/cel"
	"github.com/stretchr/testify/require"
	"strings"
	"testing"

	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestGroupedWebhookDoesNotExcludeConfigMaps(t *testing.T) {
	withTestSvcName(t, "w7panel")
	config := buildMutatingWebhookConfiguration(webhookTLSConfig{CABundle: []byte("ca")}, "w7panel", "default", getHookName()+"-jobs", appGroupMutationRules())
	hook := config.Webhooks[0]
	if hook.FailurePolicy == nil || *hook.FailurePolicy != admissionregistrationv1.Fail {
		t.Fatal("grouped resources need a fail-closed webhook")
	}
	if len(hook.MatchConditions) != 1 {
		t.Fatalf("unexpected conditions: %+v", hook.MatchConditions)
	}
	expr := hook.MatchConditions[0].Expression
	if !strings.Contains(expr, `"w7panel.com/group-name" in object.metadata.annotations`) ||
		!strings.Contains(expr, `"w7panel.com/group-name" in oldObject.metadata.annotations`) || !strings.Contains(expr, `request.kind.kind == "Scale"`) ||
		!strings.Contains(expr, `"meta.helm.sh/release-name" in object.metadata.annotations`) ||
		!strings.Contains(expr, `"meta.helm.sh/release-name" in oldObject.metadata.annotations`) ||
		!strings.Contains(expr, `object.metadata.annotations["w7panel.com/skip-appgroup-scheduling"] != "true"`) ||
		!strings.Contains(expr, `oldObject.metadata.annotations["w7panel.com/skip-appgroup-scheduling"] != "true"`) ||
		strings.Contains(expr, "request.subResource") {
		t.Fatalf("grouped webhook was restricted by an unrelated ConfigMap filter: %+v", hook.MatchConditions)
	}
}

func TestBuildMutatingWebhookConfigurationUsesExplicitCABundle(t *testing.T) {
	withTestSvcName(t, "w7panel")

	config := buildMutatingWebhookConfiguration(
		webhookTLSConfig{CABundle: []byte("ca")},
		"w7panel",
		"default",
		"w7panel-webhook",
		nil,
	)

	if got := config.Annotations[certManagerInjectCAFromAnnotation]; got != "" {
		t.Fatalf("unexpected cert-manager annotation %q", got)
	}
	if got := string(config.Webhooks[0].ClientConfig.CABundle); got != "ca" {
		t.Fatalf("CABundle = %q, want ca", got)
	}
}

func TestBuildMutatingWebhookConfigurationUsesCertManagerInjection(t *testing.T) {
	withTestSvcName(t, "w7panel")

	config := buildMutatingWebhookConfiguration(
		webhookTLSConfig{InjectCAFrom: "default/w7panel-webhook-tls"},
		"w7panel",
		"default",
		"w7panel-webhook",
		nil,
	)

	if got := config.Annotations[certManagerInjectCAFromAnnotation]; got != "default/w7panel-webhook-tls" {
		t.Fatalf("cert-manager annotation = %q, want default/w7panel-webhook-tls", got)
	}
	if len(config.Webhooks[0].ClientConfig.CABundle) != 0 {
		t.Fatal("expected cert-manager mode to leave CABundle empty before injection")
	}
}

func TestPreserveInjectedCABundle(t *testing.T) {
	next := &admissionregistrationv1.MutatingWebhookConfiguration{
		ObjectMeta: metav1.ObjectMeta{
			Annotations: map[string]string{certManagerInjectCAFromAnnotation: "default/w7panel-webhook-tls"},
		},
		Webhooks: []admissionregistrationv1.MutatingWebhook{
			{Name: "w7panel.default.svc"},
		},
	}
	existing := &admissionregistrationv1.MutatingWebhookConfiguration{
		Webhooks: []admissionregistrationv1.MutatingWebhook{
			{
				Name: "w7panel.default.svc",
				ClientConfig: admissionregistrationv1.WebhookClientConfig{
					CABundle: []byte("injected-ca"),
				},
			},
		},
	}

	preserveInjectedCABundle(next, existing)

	if got := string(next.Webhooks[0].ClientConfig.CABundle); got != "injected-ca" {
		t.Fatalf("CABundle = %q, want injected-ca", got)
	}
}

func withTestSvcName(t *testing.T, name string) {
	t.Helper()

	old := svcName
	svcName = name
	t.Cleanup(func() {
		svcName = old
	})
}

func TestGroupedWebhookMatchesTemplate(t *testing.T) {
	withTestSvcName(t, "w7panel")
	config := buildMutatingWebhookConfiguration(webhookTLSConfig{}, "w7panel", "default", getHookName()+"-jobs", appGroupMutationRules())
	env, err := cel.NewEnv(cel.Variable("object", cel.DynType), cel.Variable("oldObject", cel.DynType), cel.Variable("request", cel.DynType))
	require.NoError(t, err)
	ast, issues := env.Compile(config.Webhooks[0].MatchConditions[0].Expression)
	require.NoError(t, issues.Err())
	program, err := env.Program(ast)
	require.NoError(t, err)
	for _, controller := range []bool{true, false} {
		out, _, err := program.Eval(map[string]any{
			"object":    map[string]any{"metadata": map[string]any{"ownerReferences": []any{map[string]any{"kind": "CronJob", "controller": controller}}}},
			"oldObject": nil,
			"request":   map[string]any{"operation": "CREATE", "kind": map[string]any{"kind": "Job"}, "resource": map[string]any{"group": "batch"}},
		})
		require.NoError(t, err)
		require.Equal(t, controller, out.Value())
	}
	for _, skip := range []bool{false, true} {
		metadata := map[string]any{"ownerReferences": []any{map[string]any{"kind": "DaemonSet", "controller": true}}}
		if skip {
			metadata["annotations"] = map[string]any{"w7panel.com/skip-appgroup-scheduling": "true"}
		}
		out, _, err := program.Eval(map[string]any{"object": map[string]any{"metadata": metadata}, "oldObject": nil,
			"request": map[string]any{"operation": "CREATE", "kind": map[string]any{"kind": "Pod"}, "resource": map[string]any{"group": ""}}})
		require.NoError(t, err)
		require.Equal(t, !skip, out.Value())
	}
	for _, kind := range []string{"Deployment", "StatefulSet", "DaemonSet", "Job", "CronJob"} {
		object := func(key string) map[string]any {
			template := map[string]any{"metadata": map[string]any{"annotations": map[string]any{key: "suite"}}}
			spec := map[string]any{"template": template}
			if kind == "CronJob" {
				spec = map[string]any{"jobTemplate": map[string]any{"spec": spec}}
			}
			return map[string]any{"metadata": map[string]any{}, "spec": spec}
		}
		for _, tc := range []struct {
			key  string
			old  any
			want bool
		}{
			{"w7panel.com/group-name", nil, true}, {"meta.helm.sh/release-name", nil, true}, {"other", nil, false}, {"other", object("w7panel.com/group-name"), true},
		} {
			op := "CREATE"
			if tc.old != nil {
				op = "UPDATE"
			}
			out, _, err := program.Eval(map[string]any{"object": object(tc.key), "oldObject": tc.old, "request": map[string]any{
				"operation": op, "kind": map[string]any{"kind": kind}, "resource": map[string]any{"group": "apps"},
			}})
			require.NoError(t, err, kind)
			require.Equal(t, tc.want, out.Value(), kind)
		}
	}
}
