package controller

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/w7panel/w7panel/common/service/k8s/zpk/logic"
)

func TestGetConfigContinuesWhenAppGroupForbidden(t *testing.T) {
	var denied atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api":
			w.Write([]byte(`{"kind":"APIVersions","apiVersion":"v1","versions":["v1"]}`))
		case "/apis":
			w.Write([]byte(`{"kind":"APIGroupList","apiVersion":"v1","groups":[{"name":"w7panel.com","versions":[{"groupVersion":"w7panel.com/v1alpha1","version":"v1alpha1"}]}]}`))
		case "/apis/w7panel.com/v1alpha1":
			w.Write([]byte(`{"kind":"APIResourceList","apiVersion":"v1","groupVersion":"w7panel.com/v1alpha1","resources":[{"name":"appgroups","kind":"AppGroup","namespaced":false,"verbs":["get"]}]}`))
		case "/apis/w7panel.com/v1alpha1/appgroups/team.shop-abc":
			denied.Store(true)
			w.WriteHeader(http.StatusForbidden)
			w.Write([]byte(`{"kind":"Status","apiVersion":"v1","status":"Failure","reason":"Forbidden","code":403}`))
		case "/zpk/respo/info/shop":
			w.Write([]byte(`{"data":{"manifest":"{}"}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	config := filepath.Join(t.TempDir(), "config")
	require.NoError(t, os.WriteFile(config, []byte(fmt.Sprintf(`{"apiVersion":"v1","kind":"Config","clusters":[{"name":"test","cluster":{"server":%q}}],"contexts":[{"name":"test","context":{"cluster":"test"}}],"current-context":"test"}`, server.URL)), 0600))
	t.Setenv("KUBECONFIG", config)
	recorder := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(recorder)
	ctx.Set("k8s_token", server.URL)
	ctx.Request = httptest.NewRequest(http.MethodGet, "/zpk/config?namespace=team&groupName=team.shop-abc&repoUrl="+url.QueryEscape(server.URL+"/zpk/respo/info/shop"), nil)
	Zpk{}.GetConfig(ctx)
	require.True(t, denied.Load())
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	require.Contains(t, recorder.Body.String(), `"isUpgrade":false`)
	require.Contains(t, recorder.Body.String(), `"releaseName":"shop-abc"`)
}

func TestRepoRestrictionPayload(t *testing.T) {
	tests := []struct {
		name string
		code string
		want bool
	}{
		{name: "trial expired", code: "ZPK_TRIAL_EXPIRED", want: true},
		{name: "order refunding", code: "ZPK_ORDER_REFUNDING", want: true},
		{name: "unknown restriction", code: "ZPK_UNKNOWN"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := &logic.RemoteHTTPError{
				StatusCode: 403,
				Body:       []byte(`{"code":"` + tt.code + `","error":"restricted"}`),
			}
			payload, ok := repoRestrictionPayload(err)
			if ok != tt.want {
				t.Fatalf("repoRestrictionPayload() ok = %v, want %v", ok, tt.want)
			}
			if tt.want && payload["code"] != tt.code {
				t.Fatalf("repoRestrictionPayload() code = %v, want %s", payload["code"], tt.code)
			}
		})
	}
}
