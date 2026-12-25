package appgroup

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/w7panel/w7panel/common/service/k8s"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
)

func TestCreateSvcAnnotationDoesNotCreateService(t *testing.T) {
	transport := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.Method != http.MethodDelete {
			t.Fatalf("unexpected request: %s %s", r.Method, r.URL.Path)
		}
		return &http.Response{StatusCode: http.StatusNotFound, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"kind":"Status","reason":"NotFound","code":404}`)), Request: r}, nil
	})
	client, err := kubernetes.NewForConfig(&rest.Config{Host: "https://cluster.test", Transport: transport, ContentConfig: rest.ContentConfig{ContentType: "application/json"}})
	require.NoError(t, err)
	manager := &WorkloadManager{sdk: &k8s.Sdk{ClientSet: client, Ctx: context.Background()}}
	workload := NewWorkloadWrapper(&appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: "demo", Namespace: "default", Annotations: map[string]string{"w7.cc/create-svc": "true"}},
		Spec: appsv1.DeploymentSpec{Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{Containers: []corev1.Container{{
			Ports: []corev1.ContainerPort{{ContainerPort: 80}},
		}}}}},
	})
	require.NoError(t, manager.fixSvc(workload, false))
}

func TestWorkloadServiceSyncRespectsGroup(t *testing.T) {
	var writes []string
	transport := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		name := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
		var labels map[string]string
		switch name {
		case "web-headless":
			labels = map[string]string{groupNameKey: "team.shop"}
		case "web-lb":
			labels = map[string]string{groupNameKey: "other"}
		case "legacy-lb":
			labels = map[string]string{"group": "team.shop"}
		}
		if r.Method != http.MethodGet {
			writes = append(writes, r.Method+" "+name)
			if r.Method == http.MethodDelete && name == "web-headless" {
				var options metav1.DeleteOptions
				require.NoError(t, json.NewDecoder(r.Body).Decode(&options))
				require.NotNil(t, options.Preconditions)
				require.NotNil(t, options.Preconditions.UID)
				require.EqualValues(t, "live", *options.Preconditions.UID)
			}
		}
		data, err := json.Marshal(&corev1.Service{ObjectMeta: metav1.ObjectMeta{
			Namespace: "team", Name: name, UID: "live", Labels: labels,
		}})
		require.NoError(t, err)
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(string(data))), Request: r}, nil
	})
	client, err := kubernetes.NewForConfig(&rest.Config{Host: "https://cluster.test", Transport: transport, ContentConfig: rest.ContentConfig{ContentType: "application/json"}})
	require.NoError(t, err)
	manager := &WorkloadManager{sdk: &k8s.Sdk{ClientSet: client, Ctx: t.Context()}}
	deployment := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: "team", Labels: map[string]string{groupNameKey: "team.shop"}, Annotations: map[string]string{"w7.cc.app/ports": `{"80":8080}`}},
		Spec:       appsv1.DeploymentSpec{Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{Containers: []corev1.Container{{Ports: []corev1.ContainerPort{{ContainerPort: 80}}}}}}},
	}
	for _, name := range []string{"unlabeled", "legacy", "web"} {
		deployment.Name = name
		workload := NewWorkloadWrapper(deployment)
		require.NoError(t, manager.fixSvc(workload, false))
		require.Empty(t, writes)
		require.NoError(t, manager.fixSvc(workload, true))
	}
	require.Equal(t, []string{"DELETE web-headless"}, writes)
}

func TestWorkloadDenyDeleteIsIndependentOfAppGroup(t *testing.T) {
	for key, want := range map[string]bool{"addon.w7panel.com/deny-delete": false, "w7.cc/deny-delete": false, "w7panel.com/deny-delete": true, "app.w7panel.com/deny-delete": false} {
		workload := NewWorkloadWrapper(&appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{Name: "demo", Annotations: map[string]string{key: "true"}},
		})
		require.Equal(t, want, workload.ToItemStatus().DenyDelete, key)
	}
}
