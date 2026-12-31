package collector

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	restfake "k8s.io/client-go/rest/fake"
)

func TestCollectorSharedSummary(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		calls := 0
		client := &restfake.RESTClient{Client: restfake.CreateHTTPClient(func(r *http.Request) (*http.Response, error) {
			calls++
			<-release
			const data = `{"pods":[{"podRef":{"namespace":"team","name":"app","uid":"one"},"cpu":{"usageNanoCores":3000000},"volume":[{"pvcRef":{"namespace":"team","name":"data"},"usedBytes":0}]}]}`
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(data))}, nil
		})}
		reader := NewSummaryReader(client, "session", "", nil)
		first, cancel := context.WithCancel(t.Context())
		defer cancel()
		done := make(chan error, 1)
		go func() {
			_, err := reader.ReadSummary(first, "node")
			done <- err
		}()
		synctest.Wait()
		results := make(chan Summary, 1)
		go func() {
			stats, err := reader.ReadSummary(t.Context(), "node")
			if err != nil {
				t.Error(err)
			}
			results <- stats
		}()
		synctest.Wait()
		cancel()
		require.ErrorIs(t, <-done, context.Canceled)
		close(release)
		pod := (<-results)[PodRef{Namespace: "team", Name: "app", UID: "one"}]
		require.Equal(t, 1, calls)
		cpu, ok := pod.Compute(corev1.ResourceCPU)
		require.True(t, ok)
		require.EqualValues(t, 3, cpu.MilliValue())
		require.Len(t, pod.Volumes, 1)
		require.NotNil(t, pod.Volumes[0].UsedBytes)
		require.Zero(t, *pod.Volumes[0].UsedBytes)
	})
}
