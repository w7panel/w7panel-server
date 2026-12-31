package webhook

import (
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/google/cel-go/cel"
	"github.com/stretchr/testify/require"
	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	"sigs.k8s.io/yaml"
)

type chartWebhookRules struct {
	SysruncPVCCondition admissionregistrationv1.MatchCondition
	Panel               []admissionregistrationv1.RuleWithOperations
	PanelConditions     []admissionregistrationv1.MatchCondition
	Child               []admissionregistrationv1.RuleWithOperations
	CRDs                []admissionregistrationv1.RuleWithOperations
	ChildCRDs           []admissionregistrationv1.RuleWithOperations
	JobCondition        admissionregistrationv1.MatchCondition
	AgentBootstrap      admissionregistrationv1.MatchCondition
}

func readChartWebhookRules(t *testing.T) chartWebhookRules {
	t.Helper()
	raw, err := os.ReadFile("../../../../kodata/charts/k8s-offline/webhook-rules.yaml")
	require.NoError(t, err)
	var rules chartWebhookRules
	require.NoError(t, yaml.Unmarshal(raw, &rules))
	return rules
}

func TestGroupedWebhookDoesNotExcludeConfigMaps(t *testing.T) {
	expr := readChartWebhookRules(t).JobCondition.Expression
	if !strings.Contains(expr, `"w7panel.com/group-name" in object.metadata.annotations`) ||
		!strings.Contains(expr, `"w7panel.com/group-name" in oldObject.metadata.annotations`) || !strings.Contains(expr, `request.kind.kind == "Scale"`) ||
		!strings.Contains(expr, `"meta.helm.sh/release-name" in object.metadata.annotations`) ||
		!strings.Contains(expr, `"meta.helm.sh/release-name" in oldObject.metadata.annotations`) ||
		!strings.Contains(expr, `object.metadata.annotations["w7panel.com/skip-appgroup-scheduling"] != "true"`) ||
		!strings.Contains(expr, `oldObject.metadata.annotations["w7panel.com/skip-appgroup-scheduling"] != "true"`) ||
		strings.Contains(expr, "request.subResource") {
		t.Fatalf("grouped webhook was restricted by an unrelated ConfigMap filter: %s", expr)
	}
}

func TestGroupedWebhookMatchesTemplate(t *testing.T) {
	env, err := cel.NewEnv(cel.Variable("object", cel.DynType), cel.Variable("oldObject", cel.DynType), cel.Variable("request", cel.DynType))
	require.NoError(t, err)
	ast, issues := env.Compile(readChartWebhookRules(t).JobCondition.Expression)
	require.NoError(t, issues.Err())
	program, err := env.Program(ast)
	require.NoError(t, err)
	// 删标更新也要经过强制准入。不能因为 Job、Pod 或 Service 带展示标签就扩大拦截范围。
	for _, kind := range []string{"Deployment", "StatefulSet", "DaemonSet", "Job", "Pod", "Service"} {
		labeled := map[string]any{"metadata": map[string]any{"labels": map[string]any{"w7panel.com/group-name": "q"}}}
		for _, op := range []string{"CREATE", "UPDATE"} {
			var current, old any = labeled, nil
			if op == "UPDATE" {
				old, current = labeled, map[string]any{"metadata": map[string]any{}}
			}
			out, _, err := program.Eval(map[string]any{"object": current, "oldObject": old,
				"request": map[string]any{"operation": op, "kind": map[string]any{"kind": kind}, "resource": map[string]any{"group": "apps"}}})
			require.NoError(t, err)
			require.Equal(t, kind == "Deployment" || kind == "StatefulSet" || kind == "DaemonSet", out.Value(), "%s %s", op, kind)
		}
	}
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

func TestChartAgentBootstrapOnlyExcludesItsDaemonSet(t *testing.T) {
	env, err := cel.NewEnv(cel.Variable("object", cel.DynType), cel.Variable("request", cel.DynType))
	require.NoError(t, err)
	rule := readChartWebhookRules(t).AgentBootstrap
	ast, issues := env.Compile(fmt.Sprintf(rule.Expression, "system", "w7panel-agent"))
	require.NoError(t, issues.Err())
	program, err := env.Program(ast)
	require.NoError(t, err)
	for _, test := range []struct {
		namespace string
		user      string
		owner     string
		matches   bool
	}{
		{"system", "system:kube-controller-manager", "w7panel-agent", false},
		{"system", "system:serviceaccount:kube-system:daemon-set-controller", "w7panel-agent", false},
		{"default", "system:kube-controller-manager", "w7panel-agent", true},
		{"system", "regular-user", "w7panel-agent", true},
		{"system", "system:kube-controller-manager", "other-daemonset", true},
	} {
		request := map[string]any{
			"operation": "CREATE",
			"namespace": test.namespace,
			"resource":  map[string]any{"group": "", "resource": "pods"},
			"userInfo":  map[string]any{"username": test.user},
		}
		object := map[string]any{"metadata": map[string]any{"ownerReferences": []any{
			map[string]any{"apiVersion": "apps/v1", "kind": "DaemonSet", "name": test.owner, "controller": true},
		}}}
		out, _, err := program.Eval(map[string]any{"request": request, "object": object})
		require.NoError(t, err)
		require.Equal(t, test.matches, out.Value(), "%+v", test)
	}
}
