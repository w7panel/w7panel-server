package controller

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
)

func TestCKMHandoffRejectsInvalidRequests(t *testing.T) {
	t.Setenv("IS_CHILD", "true")
	t.Setenv("CKM_PANEL_HANDOFF_KEY", strings.Repeat("k", 43))
	t.Setenv("CKM_NAME", "demo")
	t.Setenv("K3K_NAMESPACE", "k3k-alice")
	expires := strconv.FormatInt(time.Now().Add(30*time.Second).Unix(), 10)
	valid := `{"namespace":"k3k-alice","name":"demo","issuer":"https://issuer.example","subject":"alice","username":"alice","expiresAt":` + expires + `}`
	cases := []struct {
		name, key, body string
	}{
		{"wrong key", strings.Repeat("x", 43), valid},
		{"wrong target", strings.Repeat("k", 43), strings.Replace(valid, `"name":"demo"`, `"name":"other"`, 1)},
		{"expired", strings.Repeat("k", 43), strings.Replace(valid, `"expiresAt":`+expires, `"expiresAt":1`, 1)},
		{"missing subject", strings.Repeat("k", 43), strings.Replace(valid, `"subject":"alice"`, `"subject":""`, 1)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			ctx, _ := gin.CreateTestContext(w)
			ctx.Request = httptest.NewRequest(http.MethodPost, "/panel-api/v1/auth/ckm-handoff/internal", strings.NewReader(tc.body))
			ctx.Request.Header.Set("Content-Type", "application/json")
			ctx.Request.Header.Set("X-W7Panel-CKM-Login-Key", tc.key)
			CKMHandoff{}.Login(ctx)
			if w.Code != http.StatusUnauthorized {
				t.Fatalf("status = %d; body = %s", w.Code, w.Body.String())
			}
		})
	}
}
