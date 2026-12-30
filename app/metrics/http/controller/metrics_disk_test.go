package controller

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/w7panel/w7panel/common/service/k8s"
	"github.com/we7coreteam/w7-rangine-go/v2/src/http/response"
	"k8s.io/client-go/rest"
)

func TestUsageDiskPVC(t *testing.T) {
	// 与面板 main.go 的成功响应保持一致。
	original := response.GetSuccessResponseHandler()
	t.Cleanup(func() { response.SetSuccessResponseHandler(original) })
	response.SetSuccessResponseHandler(func(ctx *gin.Context, data any, code int) { ctx.JSON(code, data) })
	var forbidden atomic.Bool
	var pages atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.Header.Get("Authorization") != "Bearer viewer" {
			t.Errorf("unexpected method or credentials: %s %s", r.Method, r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api":
			fmt.Fprint(w, `{"kind":"APIVersions","versions":["v1"]}`)
		case "/apis":
			fmt.Fprint(w, `{"kind":"APIGroupList","groups":[]}`)
		case "/api/v1":
			fmt.Fprint(w, `{"kind":"APIResourceList","groupVersion":"v1","resources":[{"name":"persistentvolumeclaims","kind":"PersistentVolumeClaim","namespaced":true},{"name":"nodes","kind":"Node"}]}`)
		case "/api/v1/persistentvolumeclaims":
			pages.Add(1)
			if forbidden.Load() {
				w.WriteHeader(403)
				fmt.Fprint(w, `{"kind":"Status","apiVersion":"v1","status":"Failure","reason":"Forbidden","code":403}`)
				return
			}
			if r.URL.Query().Get("continue") == "" {
				fmt.Fprint(w, `{"kind":"PersistentVolumeClaimList","apiVersion":"v1","metadata":{"continue":"second"},"items":[
					{"metadata":{"name":"data","namespace":"one"},"spec":{"resources":{"requests":{"storage":"9Gi"}}},"status":{"phase":"Bound","capacity":{"storage":"1Gi"}}},
					{"metadata":{"name":"waiting","namespace":"one"},"status":{"phase":"Pending","capacity":{"storage":"8Gi"}}}]}`)
				return
			}
			fmt.Fprint(w, `{"kind":"PersistentVolumeClaimList","apiVersion":"v1","items":[
				{"metadata":{"name":"data","namespace":"two"},"status":{"phase":"Bound","capacity":{"storage":"512Mi"}}},
				{"metadata":{"name":"gone","namespace":"two","deletionTimestamp":"2026-01-01T00:00:00Z"},"status":{"phase":"Bound","capacity":{"storage":"16Gi"}}}]}`)
		case "/api/v1/nodes":
			fmt.Fprint(w, `{"kind":"NodeList","apiVersion":"v1","items":[{"metadata":{"name":"a"}},{"metadata":{"name":"b"}}]}`)
		case "/api/v1/nodes/a/proxy/stats/summary":
			fmt.Fprint(w, `{"node":{"fs":{"capacityBytes":99999}},"pods":[
				{"podRef":{"namespace":"one","uid":"p1"},"volume":[{"pvcRef":{"name":"data","namespace":"one"},"time":"2026-02-01T00:00:01Z","usedBytes":500},{"name":"host","usedBytes":888}]},
				{"podRef":{"namespace":"two","uid":"p2"},"volume":[{"pvcRef":{"name":"data","namespace":"two"},"usedBytes":0}]}]}`)
		case "/api/v1/nodes/b/proxy/stats/summary":
			fmt.Fprint(w, `{"pods":[{"podRef":{"namespace":"one","uid":"p3"},"volume":[
				{"pvcRef":{"name":"data","namespace":"one"},"time":"2026-02-01T00:00:10Z","usedBytes":300},
				{"pvcRef":{"name":"data","namespace":"two"},"usedBytes":888},
				{"pvcRef":{"name":"waiting","namespace":"one"},"usedBytes":999}]}]}`)
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	previous := resolveMetricsSDK
	t.Cleanup(func() { resolveMetricsSDK = previous })
	resolveMetricsSDK = func(token string, local bool) (*k8s.Sdk, error) {
		require.Equal(t, "viewer", token)
		return k8s.NewForRestConfig(&rest.Config{Host: server.URL, BearerToken: token, QPS: -1}, "default")
	}
	query := func(scope, token string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		ctx, _ := gin.CreateTestContext(w)
		ctx.Request = httptest.NewRequest("GET", "/panel-api/v1/metrics/usage/disk?scope="+scope, nil)
		ctx.Set("k8s_token", token)
		Metrics{}.UsageDisk(ctx)
		return w
	}
	require.Equal(t, 403, query("pvc", "").Code)
	require.Equal(t, 400, query("other", "viewer").Code)
	for _, child := range []string{"true", "false"} {
		t.Setenv("IS_CHILD", child)
		w := query("pvc", "viewer")
		require.Equal(t, 200, w.Code, w.Body.String())
		require.Equal(t, "no-store", w.Header().Get("Cache-Control"))
		require.JSONEq(t, `{"disk":{"total":1610612736,"usage":300,"claimCount":2,"measuredCount":2}}`, w.Body.String())
	}
	require.EqualValues(t, 4, pages.Load())
	forbidden.Store(true)
	require.Equal(t, 403, query("pvc", "viewer").Code)
}
