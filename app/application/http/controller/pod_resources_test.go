package controller

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestPodResourceEndpointRejectsInvalidRequests(t *testing.T) {
	for _, tt := range []struct {
		credentials bool
		kind, body  string
		status      int
	}{
		{false, "deployments", "{}", http.StatusForbidden},
		{true, "jobs", "{}", http.StatusBadRequest},
		{true, "statefulsets", "{", http.StatusBadRequest},
	} {
		w := httptest.NewRecorder()
		ctx, _ := gin.CreateTestContext(w)
		ctx.Request = httptest.NewRequest(http.MethodPatch, "/", strings.NewReader(tt.body))
		ctx.Params = gin.Params{{Key: "kind", Value: tt.kind}}
		if tt.credentials {
			ctx.Set("k8s_token", "test")
		}
		PanelService{}.AdjustPodResources(ctx)
		require.Equal(t, tt.status, w.Code)
	}
}
