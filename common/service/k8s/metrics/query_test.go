package metrics

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/w7panel/w7panel/common/service/k8s"
	"k8s.io/client-go/rest"
)

func TestMetricsServiceName(t *testing.T) {
	tests := []struct {
		name    string
		version string
		want    string
	}{
		{name: "legacy", version: "1.0.22", want: legacyMetricsService},
		{name: "baseline", version: "1.0.23", want: metricsService},
		{name: "newer", version: "v1.1.0", want: metricsService},
		{name: "empty version", version: "", want: legacyMetricsService},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := MetricsServiceName(tt.version); got != tt.want {
				t.Fatalf("MetricsServiceName(%q) = %q, want %q", tt.version, got, tt.want)
			}
		})
	}
}

func TestLegacyMetricsQueryReplacement(t *testing.T) {
	query := `rate(node_cpu_usage_seconds_total{job="default/w7panel-metrics-node-resource"}) + node_disk_reads_completed_total{job="default/w7panel-metrics-node-exporter"}`
	want := `rate(node_cpu_usage_seconds_total{job="default/w7panel-metrics-k8s-offline-metrics-node-resource"}) + node_disk_reads_completed_total{job="default/w7panel-metrics-k8s-offline-metrics-node-exporter"}`
	if got := rewriteLegacyQuery(query); got != want {
		t.Fatalf("rewriteLegacyQuery() = %q, want %q", got, want)
	}
}

func TestQueryCadvisorService(t *testing.T) {
	for _, tc := range []struct{ version, service, job string }{
		{"v1.0.25", metricsService, "default/w7panel-metrics-node-cadvisor"},
		{"1.0.22", legacyMetricsService, "default/w7panel-metrics-k8s-offline-metrics-node-cadvisor"},
	} {
		t.Run(tc.version, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "GET" || r.Header.Get("Authorization") != "Bearer test-user" {
					t.Errorf("unexpected request credentials")
				}
				w.Header().Set("Content-Type", "application/json")
				switch r.URL.Path {
				case "/apis/w7panel.com/v1alpha1/appgroups/w7panel-metrics":
					fmt.Fprintf(w, `{"kind":"AppGroup","apiVersion":"w7panel.com/v1alpha1","metadata":{"name":"w7panel-metrics","labels":{"w7panel.com/namespace":"default"}},"status":{"install":{"version":%q}}}`, tc.version)
				case "/api/v1/namespaces/default/services/http:" + tc.service + ":8429/proxy/prometheus/api/v1/query":
					if r.URL.Query().Get("query") != `{job="`+tc.job+`"}[150s]` {
						t.Errorf("unexpected job: %s", r.URL.RawQuery)
					}
					fmt.Fprint(w, `{"status":"success"}`)
				default:
					t.Errorf("unexpected path %s", r.URL.Path)
					http.NotFound(w, r)
				}
			}))
			defer server.Close()
			sdk, err := k8s.NewForRestConfig(&rest.Config{Host: server.URL, BearerToken: "test-user", QPS: -1}, "default")
			require.NoError(t, err)
			data, err := Query(t.Context(), sdk, map[string]string{"query": `{job="default/w7panel-metrics-node-cadvisor"}[150s]`})
			require.NoError(t, err)
			require.JSONEq(t, `{"status":"success"}`, string(data))
		})
	}
}
