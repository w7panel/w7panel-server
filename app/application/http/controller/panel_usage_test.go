package controller

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/w7panel/w7panel/common/service/panelauth"
)

func TestUsageScopeSurvivesCredentialRotation(t *testing.T) {
	ctx, _ := gin.CreateTestContext(httptest.NewRecorder())
	ctx.Request = httptest.NewRequest(http.MethodGet, "/panel-api/v1/namespaces/default/appgroups/example/usage", nil)
	ctx.Request.Header.Set("Authorization", "Bearer panel-session-a")
	ctx.Set("panel_principal", panelauth.Principal{Username: "demo", TokenUse: panelauth.TokenUsePanel})
	ctx.Set("permission_name", "founder")
	first := usageScope(ctx, "short-lived-1")
	require.Equal(t, first, usageScope(ctx, "short-lived-2"), "同一次面板登录不能因为轮换临时凭据而重置带宽")
	require.NotContains(t, first, "panel-session-a")
	require.NotContains(t, first, "short-lived-1")

	ctx.Set("permission_name", "viewer")
	require.NotEqual(t, first, usageScope(ctx, "short-lived-1"))
	ctx.Set("permission_name", "founder")
	ctx.Request.Header.Set("X-W7Panel-Token", "panel-session-b")
	require.NotEqual(t, first, usageScope(ctx, "short-lived-1"), "按认证中间件的优先级读取面板凭据")
	ctx.Request.Header.Set("X-W7Panel-Token", "panel-session-a")
	require.Equal(t, first, usageScope(ctx, "short-lived-3"))

	legacy, _ := gin.CreateTestContext(httptest.NewRecorder())
	legacy.Request = ctx.Request
	require.NotEqual(t, usageScope(legacy, "k8s-a"), usageScope(legacy, "k8s-b"), "未通过面板认证时不信任请求头")
	require.NotEqual(t, first, usageScope(legacy, "panel-session-a"))
}
