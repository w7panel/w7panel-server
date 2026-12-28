package logic

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/w7panel/w7panel/common/service/k8s"
	groupapi "github.com/w7panel/w7panel/k8s/pkg/apis/appgroup/v1alpha1"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/rest"
)

func TestExternalDependencyEnv(t *testing.T) {
	const name = "w7-redis-abc"
	const host = name + ".team.svc.cluster.local"
	main := groupapi.AppGroupItemStatus{Namespace: "team", Kind: "Deployment", Name: name}
	side := groupapi.AppGroupItemStatus{Namespace: "team", Kind: "Deployment", Name: "worker"}
	for _, tc := range []struct {
		name               string
		namespace          string
		items              []groupapi.AppGroupItemStatus
		direct             bool
		workloadStatus     int
		modify             func(*appsv1.Deployment)
		values             string
		wantHost, wantPort string
		wantGets           int32
	}{
		{name: "direct label still wins", direct: true, wantHost: host, wantPort: "6379"},
		{name: "migrated Redis", namespace: "default", items: []groupapi.AppGroupItemStatus{{Kind: "Deployment", Namespace: "default", Name: name}}, wantGets: 1, wantHost: name + ".default.svc.cluster.local", wantPort: "6379"},
		{name: "main deployment among siblings", items: []groupapi.AppGroupItemStatus{side, main}, wantGets: 1, wantHost: host, wantPort: "6379"},
		{name: "single custom name with legacy namespace", items: []groupapi.AppGroupItemStatus{{Kind: "Deployment", Name: "cache"}}, wantGets: 1, wantHost: "cache.team.svc.cluster.local", wantPort: "6379"},
		{name: "explicit Helm endpoint", items: []groupapi.AppGroupItemStatus{main}, values: `,"HOST":"proxy","PORT":6380`, wantHost: "proxy", wantPort: "6380"},
		{name: "preserve explicit port", items: []groupapi.AppGroupItemStatus{main}, values: `,"PORT":"6381"`, wantGets: 1, wantHost: host, wantPort: "6381"},
		{name: "no runtime items"},
		{name: "wrong namespace or kind", items: []groupapi.AppGroupItemStatus{{Kind: "Deployment", Namespace: "other", Name: name}, {Kind: "Job", Name: name}}},
		{name: "ambiguous workloads", items: []groupapi.AppGroupItemStatus{side, {Kind: "Deployment", Name: "other"}}},
		{name: "deleted workload", items: []groupapi.AppGroupItemStatus{main}, workloadStatus: http.StatusNotFound, wantGets: 1},
		{name: "read forbidden", items: []groupapi.AppGroupItemStatus{main}, workloadStatus: http.StatusForbidden, wantGets: 1},
		{name: "terminating workload", items: []groupapi.AppGroupItemStatus{main}, modify: func(d *appsv1.Deployment) { now := metav1.Now(); d.DeletionTimestamp = &now }, wantGets: 1},
		{name: "other Helm release", items: []groupapi.AppGroupItemStatus{main}, modify: func(d *appsv1.Deployment) { d.Annotations = map[string]string{"meta.helm.sh/release-name": "other"} }, wantGets: 1},
		{name: "other module", items: []groupapi.AppGroupItemStatus{main}, modify: func(d *appsv1.Deployment) { d.Labels[groupapi.IdentifieLabel] = "other" }, wantGets: 1},
		{name: "no port uses original default", items: []groupapi.AppGroupItemStatus{main}, modify: func(d *appsv1.Deployment) { d.Spec.Template.Spec.Containers[0].Ports = nil }, wantGets: 1, wantHost: host, wantPort: "80"},
		{name: "reassigned workload", items: []groupapi.AppGroupItemStatus{main}, modify: func(d *appsv1.Deployment) { d.Labels[groupapi.GroupNameKey] = "team.other" }, wantGets: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			namespace := tc.namespace
			if namespace == "" {
				namespace = "team"
			}
			groupName := groupapi.ClusterName(namespace, name)
			deployments := "/apis/apps/v1/namespaces/" + namespace + "/deployments"
			var gets atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				if r.Method != http.MethodGet {
					t.Errorf("unexpected write: %s", r.Method)
				}
				if tc.direct && r.URL.Path != deployments {
					t.Errorf("direct lookup requested %s", r.URL.Path)
				}
				deploy := appsv1.Deployment{
					TypeMeta: metav1.TypeMeta{APIVersion: "apps/v1", Kind: "Deployment"},
					ObjectMeta: metav1.ObjectMeta{
						Name: name, Namespace: namespace,
						Labels:      map[string]string{groupapi.GroupNameKey: groupName, "w7.cc/identifie": "w7-redis"},
						Annotations: map[string]string{"meta.helm.sh/release-name": name, "meta.helm.sh/release-namespace": namespace},
					},
				}
				deploy.Spec.Template.Spec.Containers = []corev1.Container{{
					Ports: []corev1.ContainerPort{{ContainerPort: 6379}},
					Env:   []corev1.EnvVar{{Name: "REDIS_PASSWORD", Value: "from-deployment"}, {Name: "PRIVATE_ENV", Value: "private"}},
				}}
				switch r.URL.Path {
				case deployments:
					if r.URL.Query().Get("labelSelector") != "w7panel.com/identifie=w7-redis" {
						t.Errorf("wrong selector %s", r.URL.RawQuery)
					}
					list := appsv1.DeploymentList{TypeMeta: metav1.TypeMeta{APIVersion: "apps/v1", Kind: "DeploymentList"}}
					if tc.direct {
						deploy.Labels[groupapi.IdentifieLabel] = "w7-redis"
						list.Items = []appsv1.Deployment{deploy}
					}
					json.NewEncoder(w).Encode(list)
				case "/apis/w7panel.com/v1alpha1/appgroups":
					group := groupapi.AppGroup{ObjectMeta: metav1.ObjectMeta{
						Name:        groupName,
						Labels:      map[string]string{groupapi.NamespaceLabel: namespace, groupapi.IdentifieLabel: "w7-redis"},
						Annotations: deploy.Annotations,
					}}
					group.Status.Install.Phase = groupapi.StatusDeployed
					group.Status.Runtime.Items = tc.items
					json.NewEncoder(w).Encode(groupapi.AppGroupList{TypeMeta: metav1.TypeMeta{APIVersion: "w7panel.com/v1alpha1", Kind: "AppGroupList"}, Items: []groupapi.AppGroup{group}})
				case "/version":
					w.Write([]byte(`{"major":"1","minor":"32","gitVersion":"v1.32.0"}`))
				case "/api/v1/namespaces/" + namespace + "/secrets":
					if !strings.Contains(r.URL.Query().Get("labelSelector"), "name="+name) {
						t.Errorf("wrong Helm release %s", r.URL.RawQuery)
					}
					release := `{"name":"` + name + `","namespace":"` + namespace + `","version":1,"info":{"status":"deployed"},"chart":{"metadata":{"name":"cache"}},"config":{"REDIS_PASSWORD":"from-helm"` + tc.values + `}}`
					secret := corev1.Secret{Data: map[string][]byte{"release": []byte(base64.StdEncoding.EncodeToString([]byte(release)))}}
					json.NewEncoder(w).Encode(corev1.SecretList{TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "SecretList"}, Items: []corev1.Secret{secret}})
				case deployments + "/" + name, deployments + "/cache":
					gets.Add(1)
					if tc.workloadStatus != 0 {
						w.WriteHeader(tc.workloadStatus)
						return
					}
					deploy.Name = strings.TrimPrefix(r.URL.Path, deployments+"/")
					if tc.modify != nil {
						tc.modify(&deploy)
					}
					json.NewEncoder(w).Encode(deploy)
				default:
					t.Errorf("unexpected request %s", r.URL)
					http.NotFound(w, r)
				}
			}))
			defer server.Close()
			sdk, err := k8s.NewForRestConfig(&rest.Config{Host: server.URL}, namespace)
			require.NoError(t, err)
			result, err := NewDependEnv(sdk).LoadEnv("w7_redis", namespace)
			require.NoError(t, err)
			require.True(t, result.Installed)
			require.Equal(t, tc.wantHost, result.Envs["HOST"])
			require.Equal(t, tc.wantPort, result.Envs["PORT"])
			require.Equal(t, tc.wantGets, gets.Load())
			if tc.direct {
				require.Equal(t, "from-deployment", result.Envs["REDIS_PASSWORD"])
				require.Equal(t, host, result.Envs["REDIS_HOST"])
			} else {
				require.Equal(t, "from-helm", result.Envs["REDIS_PASSWORD"])
				require.NotContains(t, result.Envs, "PRIVATE_ENV")
			}
		})
	}
}

func TestDependencyDeploymentNamePrefersBoundRelease(t *testing.T) {
	group := &groupapi.AppGroup{ObjectMeta: metav1.ObjectMeta{Name: "cache", Namespace: "team", Annotations: map[string]string{
		"meta.helm.sh/release-name": "actual", "meta.helm.sh/release-namespace": "team",
	}}}
	group.Status.Runtime.Items = []groupapi.AppGroupItemStatus{
		{Kind: "Deployment", Name: "other"}, {Kind: "Deployment", Name: "actual"}, {Kind: "Deployment", Name: "worker"},
	}
	require.Equal(t, "actual", dependencyDeploymentName(group))
	group.Status.Runtime.Items = append(group.Status.Runtime.Items, groupapi.AppGroupItemStatus{Kind: "Deployment", Name: "cache"})
	require.Equal(t, "cache", dependencyDeploymentName(group))
}

func disabledDependEnvLoadHelmEnv(t *testing.T) {
	client := k8s.NewK8sClientInner()
	d := NewDependEnv(client)
	identifie := "gpu_hami"
	namespace := "default"
	result, err := d.LoadHelmEnv(identifie, namespace)
	if err != nil {
		t.Errorf("LoadHelmEnv failed: %v", err)
	}
	if result.Installed {
		t.Errorf("LoadHelmEnv result.Installed should be false")
	}
	if len(result.Envs) != 0 {
		t.Errorf("LoadHelmEnv result.Envs should be empty")
	}
}

func disabledDependEnvLoadLastVersionEnvMaybeNames(t *testing.T) {
	client := k8s.NewK8sClientInner()
	d := NewDependEnv(client)
	name := "w7-pros-28694-jyvtanqm9x"
	namespace := "default"
	result, err := d.LoadLastVersionEnv(name, namespace)
	if err != nil {
		t.Errorf("LoadLastVersionEnv failed: %v", err)
	}
	if !result.Installed {
		t.Errorf("LoadLastVersionEnv result.Installed should be true for maybe names case")
	}
}

func disabledDependEnvLoadLastVersionEnvNotFound(t *testing.T) {
	client := k8s.NewK8sClientInner()
	d := NewDependEnv(client)
	name := "non-existent"
	namespace := "default"
	_, err := d.LoadLastVersionEnv(name, namespace)
	if err == nil {
		t.Errorf("LoadLastVersionEnv should return error for non-existent resource")
	}
}

func disabledDependEnvLoadLastVersionEnvDeployment(t *testing.T) {
	client := k8s.NewK8sClientInner()
	d := NewDependEnv(client)
	name := "test-deployment"
	namespace := "default"
	result, err := d.LoadLastVersionEnv(name, namespace)
	if err != nil {
		t.Errorf("LoadLastVersionEnv failed: %v", err)
	}
	if !result.Installed {
		t.Errorf("LoadLastVersionEnv result.Installed should be true for deployment")
	}
}

func disabledDependEnvLoadLastVersionEnvHelm(t *testing.T) {
	client := k8s.NewK8sClientInner()
	d := NewDependEnv(client)
	name := "test-helm"
	namespace := "default"
	result, err := d.LoadLastVersionEnv(name, namespace)
	if err != nil {
		t.Errorf("LoadLastVersionEnv failed: %v", err)
	}
	if result.Installed {
		t.Errorf("LoadLastVersionEnv result.Installed should be false for helm")
	}
}
