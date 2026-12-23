package logic

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/w7panel/w7panel/common/service/k8s"
	"github.com/w7panel/w7panel/common/service/k8s/appgroup"
	"github.com/w7panel/w7panel/common/service/k8s/zpk/logic/types"
	addon "github.com/w7panel/w7panel/k8s/pkg/apis/addon/v1alpha1"
	groupapi "github.com/w7panel/w7panel/k8s/pkg/apis/appgroup/v1alpha1"
	installapi "github.com/w7panel/w7panel/k8s/pkg/apis/zpkinstall/v1alpha1"
	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func TestExecuteInstallSharedPreparation(t *testing.T) {
	var denyAppGroup atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if denyAppGroup.Load() && strings.Contains(r.URL.Path, "/appgroups/") {
			w.WriteHeader(http.StatusForbidden)
			w.Write([]byte(`{"kind":"Status","apiVersion":"v1","status":"Failure","reason":"Forbidden","code":403}`))
			return
		}
		switch r.URL.Path {
		case "/api":
			w.Write([]byte(`{"kind":"APIVersions","apiVersion":"v1","versions":["v1"]}`))
		case "/apis":
			w.Write([]byte(`{"kind":"APIGroupList","apiVersion":"v1","groups":[{"name":"w7panel.com","versions":[{"groupVersion":"w7panel.com/v1alpha1","version":"v1alpha1"}],"preferredVersion":{"groupVersion":"w7panel.com/v1alpha1","version":"v1alpha1"}}]}`))
		case "/apis/w7panel.com/v1alpha1":
			w.Write([]byte(`{"kind":"APIResourceList","apiVersion":"v1","groupVersion":"w7panel.com/v1alpha1","resources":[{"name":"appgroups","kind":"AppGroup","namespaced":false,"verbs":["get"]}]}`))
		case "/api/v1":
			w.Write([]byte(`{"kind":"APIResourceList","apiVersion":"v1","groupVersion":"v1","resources":[{"name":"namespaces","kind":"Namespace","namespaced":false,"verbs":["get","create"]}]}`))
		case "/api/v1/namespaces":
			if r.Method != "POST" {
				t.Errorf("unexpected method: %s", r.Method)
			}
			w.WriteHeader(201)
			w.Write([]byte(`{"apiVersion":"v1","kind":"Namespace","metadata":{"name":"target"}}`))
		default:
			w.WriteHeader(404)
			w.Write([]byte(`{"kind":"Status","apiVersion":"v1","status":"Failure","reason":"NotFound","code":404}`))
		}
	}))
	defer server.Close()
	sdk, err := k8s.NewForRestConfig(&rest.Config{Host: server.URL}, "target")
	if err != nil {
		t.Fatal(err)
	}
	for _, helm := range []bool{false, true} {
		t.Run(map[bool]string{false: "zpk", true: "helm"}[helm], func(t *testing.T) {
			manifest := HelmManifestApp(&HelmMemory{Identifie: "shared-app", ChartName: "app", Version: "1.0.0"})
			wantName, wantNamespace := "my-app", "target"
			if !helm {
				manifest.Application.Type = "app"
			} else {
				manifest.Application.Once = true
				manifest.Platform.Container.Env = []types.Env{{Name: "HELM_NAMESPACE", Value: "helm-ns"}}
				wantName, wantNamespace = "shared-app", "target"
			}
			NewManifestSingleton().Put("shared-test", &manifest)
			called := false
			request := InstallRequest{Namespace: "target", RepoUrl: "memory://shared-test", ReleaseName: "My_APP", IngressHost: "HTTPS://EXAMPLE.COM/",
				IsTrandition: true, ZipUrl: "https://example.com/code.zip", InstallOptions: []types.InstallOption{{Identifie: "shared-app", Replicas: 1}}}
			result, err := ExecuteInstall(request, InstallExecution{SDK: sdk, InstallID: "fixed", install: func(p types.Package, name, ns string) error {
				called = true
				if name != wantName || ns != wantNamespace || p.Root.InstallId != "fixed" || p.Root.IngressHost != "example.com" || p.Root.ZipUrl != request.ZipUrl {
					t.Fatalf("unexpected package: name=%s ns=%s", name, ns)
				}
				require.Equal(t, "target."+wantName, p.Root.GetLabels()[groupapi.GroupNameKey])
				props := p.Root.GetMicroAppProps()
				require.Equal(t, "target."+wantName, props["groupName"])
				require.Equal(t, "/ui/microapp/target."+wantName+"/index.html", props["frontendUrl"])
				require.NotContains(t, props, "releaseName")
				require.Equal(t, wantName, p.Root.GetAnnotations()["meta.helm.sh/release-name"])
				if p.Root.BuildImageSuccessUrl != "" || p.Root.K8sToken != nil {
					t.Fatal("CRD inherited HTTP context")
				}
				return nil
			}})
			if err != nil || !called || result.ReleaseName != wantName || result.Namespace != wantNamespace || result.InstallID != "fixed" {
				t.Fatalf("%+v %v", result, err)
			}
		})
	}
	denyAppGroup.Store(true)
	called := false
	_, err = ExecuteInstall(InstallRequest{Namespace: "target", RepoUrl: "memory://shared-test", ReleaseName: "My_APP"},
		InstallExecution{SDK: sdk, install: func(types.Package, string, string) error { called = true; return nil }})
	if !apierrors.IsForbidden(err) || called {
		t.Fatalf("AppGroup lookup error did not stop install: %v, called=%v", err, called)
	}
}

func TestExecuteInstallRejectsMissingSDK(t *testing.T) {
	if _, err := ExecuteInstall(InstallRequest{}, InstallExecution{}); err == nil {
		t.Fatal("missing SDK accepted")
	}
}

func TestInstallRequestWireCompatibility(t *testing.T) {
	var request InstallRequest
	if err := json.Unmarshal([]byte(`{"namespace":"ns","repoUrl":"https://repo","releaseName":"app","installOptions":[],"ingressSeletorName":"selector","ingressClass":"higress","ingressForceHttps":true,"thirdpartyCDToken":"secret","isTrandition":true,"reinstall":true}`), &request); err != nil {
		t.Fatal(err)
	}
	if request.IngressSeletorName != "selector" || request.IngressClassName != "higress" || !request.IsTrandition || !request.Reinstall || request.ThirdpartyCDToken != "secret" {
		t.Fatalf("%+v", request)
	}
	data, err := json.Marshal(InstallResult{ReleaseName: "app", InstallID: "id", Namespace: "ns"})
	if err != nil || !strings.Contains(string(data), `"installId":"id"`) {
		t.Fatalf("%s %v", data, err)
	}
	var conflict *ArtifactInstallConflictError
	if !errors.As(&ArtifactInstallConflictError{}, &conflict) {
		t.Fatal("conflict error type lost")
	}
}

func TestInstallRequestDomain(t *testing.T) {
	tests := []struct {
		name    string
		request InstallRequest
		want    string
	}{
		{
			name: "ingress host takes precedence",
			request: InstallRequest{
				IngressHost: "request.example.test",
				InstallOptions: []types.InstallOption{{EnvKv: []types.EnvKv{
					{Name: "DOMAIN_URL", Value: "dependency.example.test"},
				}}},
			},
			want: "request.example.test",
		},
		{
			name: "domain url startup parameter",
			request: InstallRequest{InstallOptions: []types.InstallOption{{EnvKv: []types.EnvKv{
				{Name: "DOMAIN_URL", Value: "https://Plugin.Example.Test/"},
			}}}},
			want: "plugin.example.test",
		},
		{
			name: "ssl domain startup parameter",
			request: InstallRequest{InstallOptions: []types.InstallOption{{EnvKv: []types.EnvKv{
				{Name: "domain_ssl_url", Value: "plugin.example.test"},
			}}}},
			want: "plugin.example.test",
		},
		{
			name: "unresolved placeholder is skipped",
			request: InstallRequest{InstallOptions: []types.InstallOption{{EnvKv: []types.EnvKv{
				{Name: "DOMAIN_URL", Value: "%DOMAIN_URL%"},
			}}}},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := installRequestDomain(tt.request); got != tt.want {
				t.Fatalf("install request domain = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestAPIExecuteInstallPreservesDeliveryNamespaceAndInstance(t *testing.T) {
	namespaceCreates := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == "POST" && r.URL.Path == "/api/v1/namespaces" {
			namespaceCreates++
			t.Error("API installation created namespace")
		}
		if r.URL.Path == "/api/v1/namespaces/target" {
			w.Write([]byte(`{"kind":"Namespace","apiVersion":"v1","metadata":{"name":"target"}}`))
			return
		}
		w.WriteHeader(404)
		w.Write([]byte(`{"kind":"Status","apiVersion":"v1","status":"Failure","reason":"NotFound","code":404}`))
	}))
	defer server.Close()
	sdk, err := k8s.NewForRestConfig(&rest.Config{Host: server.URL, BearerToken: "api-credential"}, "target")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, chartNamespace string
		once, fail           bool
	}{{"valid", "", false, false}, {"manifest namespace ignored", "other", false, false}, {"single-instance name", "", true, false}} {
		t.Run(tc.name, func(t *testing.T) {
			manifest := HelmManifestApp(&HelmMemory{Identifie: "desktop", ChartName: "chart", Version: "1.0.0"})
			manifest.Application.Once = tc.once
			manifest.Platform.StartParams = []types.StartParams{{Name: "ACCOUNT", ValuesText: "%USERNAME%"}}
			if tc.chartNamespace != "" {
				manifest.Platform.Container.Env = []types.Env{{Name: "HELM_NAMESPACE", Value: tc.chartNamespace}}
			}
			NewManifestSingleton().Put("api-restricted", &manifest)
			called := false
			_, err := ExecuteInstall(InstallRequest{TargetUsername: "alice", Namespace: "target", ReleaseName: "app-instance", RepoUrl: "memory://api-restricted", InstallOptions: []types.InstallOption{{Identifie: "desktop", Replicas: 1, UserName: "untrusted-option"}}}, InstallExecution{SDK: sdk, install: func(pack types.Package, name, namespace string) error {
				called = true
				wantName := "app-instance"
				if tc.once {
					wantName = "desktop"
				}
				if name != wantName || namespace != "target" || pack.Root.GetKey("ACCOUNT").ValuesText != "alice" || pack.Root.GetLabels()["w7panel.com/create-username"] != "alice" || pack.Root.RealToken != "" {
					t.Error("delivery identity or credentials changed")
				}
				return nil
			}})
			if (err != nil) != tc.fail || called == tc.fail {
				t.Fatalf("called=%v err=%v", called, err)
			}
		})
	}
	if namespaceCreates != 0 {
		t.Fatal("namespace created")
	}
}

func TestPersistGroupResources(t *testing.T) {
	var saved *groupapi.AppGroup
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.Method {
		case http.MethodGet:
			if saved == nil {
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"kind":"Status","apiVersion":"v1","reason":"NotFound","code":404}`))
				return
			}
		case http.MethodPost, http.MethodPut:
			saved = &groupapi.AppGroup{}
			if err := json.NewDecoder(r.Body).Decode(saved); err != nil {
				t.Error(err)
			}
		default:
			t.Errorf("unexpected %s", r.Method)
		}
		_ = json.NewEncoder(w).Encode(saved)
	}))
	defer server.Close()
	sdk, err := k8s.NewForRestConfig(&rest.Config{Host: server.URL}, "team")
	if err != nil {
		t.Fatal(err)
	}
	installer := NewInstall(sdk, types.Package{})
	save := func(resources corev1.ResourceList) {
		t.Helper()
		installer.groupResources = resources
		if err := installer.persistGroup(&groupapi.AppGroup{ObjectMeta: metav1.ObjectMeta{Name: "suite", Namespace: "team"}}); err != nil {
			t.Fatal(err)
		}
	}
	save(nil)
	if saved.Spec.Scheduling != nil {
		t.Fatal("direct install created a quota")
	}
	saved = nil
	save(corev1.ResourceList{"cpu": resource.MustParse("1500m"), "memory": resource.MustParse("4Gi")})
	policy := saved.Spec.Scheduling
	if saved.Name != "team.suite" || policy == nil || policy.PlacementStrategy != "spread" || policy.QueueingStrategy != "BestEffortFIFO" ||
		!slices.Equal(policy.ResourceLimits.CoveredResources, []corev1.ResourceName{"cpu", "memory"}) || policy.ResourceLimits.Resources.Cpu().MilliValue() != 1500 {
		t.Fatalf("created group = %+v", saved)
	}
	policy.QueueingStrategy = "StrictFIFO"
	policy.ResourceLimits.CoveredResources = append(policy.ResourceLimits.CoveredResources, "pods")
	policy.ResourceLimits.Resources["pods"] = resource.MustParse("5")
	save(corev1.ResourceList{"cpu": resource.MustParse("3"), "memory": resource.MustParse("0")})
	save(nil)
	policy = saved.Spec.Scheduling
	limits := policy.ResourceLimits
	if policy.QueueingStrategy != "StrictFIFO" || !slices.Equal(limits.CoveredResources, []corev1.ResourceName{"cpu", "pods"}) ||
		len(limits.Resources) != 2 || limits.Resources.Cpu().Value() != 3 || limits.Resources.Pods().Value() != 5 {
		t.Fatalf("upgraded policy = %+v", policy)
	}
}

func TestInstallGroupResourcesAdmission(t *testing.T) {
	ctx := t.Context()
	scheme := runtime.NewScheme()
	require.NoError(t, clientgoscheme.AddToScheme(scheme))
	require.NoError(t, groupapi.AddToScheme(scheme))
	group := &groupapi.AppGroup{ObjectMeta: metav1.ObjectMeta{Name: "suite", Namespace: "team"},
		Spec: groupapi.AppGroupSpec{Install: &groupapi.InstallSpec{Type: groupapi.ZPK}}}
	applyGroupResources(group, corev1.ResourceList{"cpu": resource.MustParse("1")})
	meta := metav1.ObjectMeta{Namespace: group.Namespace, Name: "web", UID: "web", Annotations: map[string]string{groupapi.GroupNameKey: group.GroupName()}}
	template := func(cpu string) corev1.PodTemplateSpec {
		return corev1.PodTemplateSpec{Spec: corev1.PodSpec{Containers: []corev1.Container{{
			Name: "main", Resources: corev1.ResourceRequirements{Limits: corev1.ResourceList{"cpu": resource.MustParse(cpu)}},
		}}}}
	}
	web := &appsv1.Deployment{ObjectMeta: meta, Spec: appsv1.DeploymentSpec{Replicas: ptr.To[int32](2), Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{
		Resources:      &corev1.ResourceRequirements{Limits: corev1.ResourceList{"cpu": resource.MustParse("500m")}},
		Containers:     []corev1.Container{{Name: "main"}},
		InitContainers: []corev1.Container{{Name: "init"}},
	}}}}
	task := &batchv1.Job{ObjectMeta: *meta.DeepCopy(), Spec: batchv1.JobSpec{Suspend: ptr.To(true), Template: template("500m")}}
	task.Name, task.UID = "task", "task"
	group = group.ClusterCopy()
	store := fake.NewClientBuilder().WithScheme(scheme).WithObjects(group, web, task).Build()
	r := &appgroup.Reconciler{Client: store}
	check := func(suspended bool, allocated int64) {
		t.Helper()
		key := client.ObjectKeyFromObject(group)
		for range 6 {
			_, err := r.Reconcile(ctx, ctrl.Request{NamespacedName: key})
			require.NoError(t, err)
		}
		require.NoError(t, store.Get(ctx, key, group))
		require.NoError(t, store.Get(ctx, client.ObjectKeyFromObject(task), task))
		require.Equal(t, suspended, *task.Spec.Suspend)
		require.Equal(t, allocated, group.Status.Scheduling.Resources.Allocated.Cpu().MilliValue())
	}
	check(true, 1000)
	applyGroupResources(group, corev1.ResourceList{"cpu": resource.MustParse("1500m")})
	require.NoError(t, store.Update(ctx, group))
	check(false, 1500)
}

func TestHelmSetAssignmentsKeepChildReplicasSeparate(t *testing.T) {
	root := types.NewPackageApp(&types.ManifestPackage{}, &types.InstallOption{Replicas: 1})
	child := types.NewPackageApp(&types.ManifestPackage{}, &types.InstallOption{Replicas: 0})
	values := append(helmSetAssignments(root, "", nil, false), helmSetAssignments(child, "worker.", nil, false)...)
	if !slices.Contains(values, "replicas=1") || !slices.Contains(values, "worker.replicas=0") || slices.Contains(values, "replicas=0") {
		t.Fatal(values)
	}
}

func TestSaveInstallPreservesDeclarativeGroupResources(t *testing.T) {
	scheme := runtime.NewScheme()
	for _, add := range []func(*runtime.Scheme) error{groupapi.AddToScheme, installapi.AddToScheme} {
		if err := add(scheme); err != nil {
			t.Fatal(err)
		}
	}
	c := fake.NewClientBuilder().WithScheme(scheme).Build()
	user := addon.UserReference{Name: "alice", UID: "one"}
	request := InstallRequest{Namespace: "team", ReleaseName: "suite", RepoUrl: "https://example.test/suite"}
	if err := json.Unmarshal([]byte(`{"scheduling":{"resourceLimits":{"resources":{"cpu":"99"}}}}`), &request); err != nil {
		t.Fatal(err)
	}
	record, err := SaveInstall(t.Context(), c, request, user)
	if err != nil {
		t.Fatal(err)
	}
	if record.Spec.Scheduling != nil {
		t.Fatal("ordinary install accepted a group quota")
	}
	record.Spec.Scheduling = &installapi.InstallScheduling{}
	record.Spec.Scheduling.ResourceLimits.Resources = corev1.ResourceList{"cpu": resource.MustParse("2")}
	if err := c.Update(t.Context(), record); err != nil {
		t.Fatal(err)
	}
	record, err = SaveInstall(t.Context(), c, request, user)
	if err != nil {
		t.Fatal(err)
	}
	if record.Spec.Scheduling.ResourceLimits.Resources.Cpu().Value() != 2 {
		t.Fatal("ordinary update erased the delivery quota")
	}
}

func TestModuleDeploymentUsesOriginalName(t *testing.T) {
	const groupName = "team.shop-abc"
	var workerReleaseRead, denyGroup atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		const deployments = "/apis/apps/v1/namespaces/team/deployments/"
		switch r.URL.Path {
		case "/apis/w7panel.com/v1alpha1/appgroups/" + groupName:
			if denyGroup.Load() {
				w.WriteHeader(http.StatusForbidden)
				w.Write([]byte(`{"kind":"Status","apiVersion":"v1","status":"Failure","reason":"Forbidden","code":403}`))
				return
			}
			w.Write([]byte(`{"apiVersion":"w7panel.com/v1alpha1","kind":"AppGroup","metadata":{"name":"team.shop-abc","labels":{"w7panel.com/namespace":"team"}}}`))
		case deployments + "shop-abc", deployments + "shop-api-abc", deployments + "other-abc", deployments + "deleting-abc", deployments + "w7-pros-28693-abc":
			name := strings.TrimPrefix(r.URL.Path, deployments)
			deployment := appsv1.Deployment{
				TypeMeta:   metav1.TypeMeta{APIVersion: "apps/v1", Kind: "Deployment"},
				ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "team"},
				Spec: appsv1.DeploymentSpec{Replicas: ptr.To[int32](1), Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{
					Containers: []corev1.Container{{Name: "app", Env: []corev1.EnvVar{{Name: "MODULE", Value: name}}}},
					Volumes:    []corev1.Volume{{VolumeSource: corev1.VolumeSource{PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: "shop-data"}}}},
				}}},
			}
			switch name {
			case "other-abc":
				deployment.Labels = map[string]string{groupapi.GroupNameKey: "team.other"}
			case "deleting-abc":
				deployment.DeletionTimestamp = ptr.To(metav1.Now())
			}
			json.NewEncoder(w).Encode(deployment)
		case "/version":
			w.Write([]byte(`{"major":"1","minor":"32","gitVersion":"v1.32.0"}`))
		case "/api/v1/namespaces/team/secrets":
			if strings.Contains(r.URL.Query().Get("labelSelector"), "name=worker-abc") {
				workerReleaseRead.Store(true)
			}
			w.Write([]byte(`{"apiVersion":"v1","kind":"SecretList","items":[]}`))
		default:
			if r.URL.Path == strings.TrimSuffix(deployments, "/") {
				t.Error("module lookup must not list all Deployments")
			}
			w.WriteHeader(http.StatusNotFound)
			w.Write([]byte(`{"kind":"Status","apiVersion":"v1","status":"Failure","reason":"NotFound","code":404}`))
		}
	}))
	defer server.Close()
	sdk, err := k8s.NewForRestConfig(&rest.Config{Host: server.URL}, "team")
	require.NoError(t, err)
	d := NewDependEnv(sdk)
	main, err := d.LoadLastVersionEnv(groupName, "team", "shop-abc")
	require.NoError(t, err)
	require.Equal(t, "shop-abc", main.Envs["MODULE"])
	require.Equal(t, "shop-data", main.PvcName)
	require.Equal(t, int32(1), main.Replicas)
	denyGroup.Store(true)
	for _, name := range []string{"shop-abc", "shop-api-abc", "other-abc", "deleting-abc"} {
		result, err := d.LoadLastVersionEnv(groupName, "team", name)
		require.NoError(t, err)
		require.Equal(t, name, result.Envs["MODULE"])
	}
	missing, err := d.LoadLastVersionEnv(groupName, "team", "worker-abc")
	require.Error(t, err)
	require.Nil(t, missing)
	worker := types.PackageAddConfig{Identifie: "worker", StartParams: []types.StartParams{{Name: "MODULE", ValuesText: "worker"}}}
	worker = d.ReplacePackageAddConfig(&types.ManifestPackage{}, worker, groupName, "team")
	require.Equal(t, "worker", worker.StartParams[0].ValuesText)
	require.False(t, worker.StartParams[0].Lock)
	require.Empty(t, worker.Volumes)
	require.True(t, workerReleaseRead.Load(), "查询子模块时应保留原有的同名 Helm 查询")
	legacy, err := d.LoadLastVersionEnv(groupName, "team", "w7-pros-28692-abc")
	require.NoError(t, err)
	require.Equal(t, "w7-pros-28693-abc", legacy.Name)
}
