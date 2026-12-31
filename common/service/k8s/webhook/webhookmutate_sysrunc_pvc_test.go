package webhook

import (
	"fmt"
	"github.com/google/cel-go/cel"
	"github.com/stretchr/testify/require"
	"testing"
)

func TestSysruncPVCBypassUsesAuthenticatedIdentity(t *testing.T) {
	env, err := cel.NewEnv(cel.Variable("request", cel.DynType))
	require.NoError(t, err)
	rule := readChartWebhookRules(t).SysruncPVCCondition
	ast, issues := env.Compile(fmt.Sprintf(rule.Expression, `["system:serviceaccount:default:w7panel-sysrunc-installer"]`))
	require.NoError(t, issues.Err())
	program, err := env.Program(ast)
	require.NoError(t, err)
	for _, ns := range []string{"default", "other", "sysrunc-main-accept"} {
		for _, tc := range []struct {
			user, resource, operation string
			match                     bool
		}{
			{"system:serviceaccount:default:w7panel-sysrunc-installer", "persistentvolumeclaims", "UPDATE", false},
			{"system:serviceaccount:default:w7panel-sysrunc-installer", "persistentvolumeclaims", "CREATE", true},
			{"system:serviceaccount:default:w7panel-sysrunc-installer", "pods", "UPDATE", true},
			{"system:serviceaccount:other:w7panel-sysrunc-installer", "persistentvolumeclaims", "UPDATE", true},
			{"system:serviceaccount:default:ordinary", "persistentvolumeclaims", "UPDATE", true},
			{"admin", "persistentvolumeclaims", "UPDATE", true},
		} {
			out, _, err := program.Eval(map[string]any{"request": map[string]any{
				"namespace": ns, "operation": tc.operation, "resource": map[string]any{"group": "", "resource": tc.resource}, "userInfo": map[string]any{"username": tc.user},
			}})
			require.NoError(t, err)
			require.Equal(t, tc.match, out.Value(), "%s %+v", ns, tc)
		}
	}
}
