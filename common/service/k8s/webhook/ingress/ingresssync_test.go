package ingress

import (
	"encoding/json"
	"maps"
	"strings"
	"testing"

	"github.com/w7panel/w7panel/common/helper"
	"github.com/w7panel/w7panel/common/service/k8s"
	networkingv1 "k8s.io/api/networking/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
)

func TestBoundDomainPathMatching(t *testing.T) {
	const regex = "higress.io/use-regex"
	root := testIngress()
	root.Spec.Rules[0].Host = "passport.w7.cc"
	root.Spec.Rules[0].HTTP.Paths[0].PathType = new(networkingv1.PathTypePrefix)
	root.Annotations = map[string]string{
		"w7.cc/child-hosts": `[{"name":"ojzlosvm","host":"passport.w7.com","autoSsl":true},{"name":"other","host":"other.example.com"}]`,
		regex:               "false",
	}
	path := root.DeepCopy()
	path.Name, path.UID = "path", "456"
	path.Labels = map[string]string{"parents": root.Name}
	path.Annotations = map[string]string{regex: "true"}
	path.Spec.Rules[0].HTTP.Paths[0].Path = "/api/.*"
	client := testTLSClient(t, root, path).Build()
	check := func(source *networkingv1.Ingress) {
		t.Helper()
		for suffix, host := range map[string]string{"ojzlosvm": "passport.w7.com", "other": "other.example.com"} {
			key := types.NamespacedName{Namespace: root.Namespace, Name: source.Name + "-" + suffix}
			got := &networkingv1.Ingress{}
			if err := client.Get(t.Context(), key, got); err != nil {
				t.Fatal(err)
			}
			rule := got.Spec.Rules[0]
			want := source.Spec.Rules[0].HTTP.Paths[0]
			if rule.Host != host || rule.HTTP.Paths[0].Path != want.Path || *rule.HTTP.Paths[0].PathType != *want.PathType {
				t.Errorf("%s: unexpected rule for %s: %+v", key, host, rule.HTTP.Paths[0])
			}
			wantRegex, present := source.Annotations[regex]
			if value, ok := got.Annotations[regex]; value != wantRegex || ok != present {
				t.Errorf("%s: %s = %q, want %q", key, regex, value, wantRegex)
			}
			if got.Spec.TLS[0].Hosts[0] != host || (got.Annotations["cert-manager.io/cluster-issuer"] != "") != (suffix == "ojzlosvm") {
				t.Errorf("%s: incorrect per-domain TLS settings", key)
			}
		}
	}

	OnAdd(client, root)
	check(root)
	check(path)

	updated := root.DeepCopy()
	updated.Spec.Rules[0].HTTP.Paths[0].Path = "/(oauth|jsdata|util/captcha)"
	updated.Annotations[regex] = "true"
	OnUpdate(client, root, updated)
	check(updated)

	// 只切换匹配方式，路径文本和 Prefix 都不变。
	prefix := path.DeepCopy()
	prefix.Annotations[regex] = "false"
	if err := client.Update(t.Context(), prefix); err != nil {
		t.Fatal(err)
	}
	OnUpdate(client, path, prefix)
	check(prefix)
	check(updated)

	exact := updated.DeepCopy()
	exact.Spec.Rules[0].HTTP.Paths[0].PathType = new(networkingv1.PathTypeExact)
	delete(exact.Annotations, regex)
	OnUpdate(client, updated, exact)
	check(exact)
	check(prefix)
}

func TestBoundDomainMatchAnnotations(t *testing.T) {
	source := testIngress()
	source.Annotations = map[string]string{
		"higress.io/match-method":                "GET POST",
		"higress.io/exact-match-header-X-Client": "mobile",
		"higress.io/regex-match-query-version":   "v[0-9]+",
		"higress.io/ssl-redirect":                "false",
	}
	existing := source.DeepCopy()
	existing.Labels = map[string]string{"w7.cc/ingress-rootname": "root"}
	existing.Annotations = map[string]string{
		"disabled.higress.io/match-method":     "GET",
		"higress.io/prefix-match-header-X-Old": "old",
		"higress.io/ssl-redirect":              "true",
		"example.org/note":                     "keep",
	}
	client := testTLSClient(t, existing).Build()
	alias := domain{Name: "alias", Host: "alias.example.com", SslRedirect: true}
	check := func(want map[string]string) {
		t.Helper()
		got, err := syncIngress(client, source, alias, "root-alias", "root")
		if err != nil {
			t.Fatal(err)
		}
		want["higress.io/ssl-redirect"] = "true"
		want["addon.w7panel.com/ssl-redirect"] = "true"
		want["example.org/note"] = "keep"
		if !maps.Equal(got.Annotations, want) {
			t.Errorf("got annotations %v, want %v", got.Annotations, want)
		}
	}
	check(maps.Clone(source.Annotations))
	source.Annotations = map[string]string{"disabled.higress.io/match-method": ""}
	check(maps.Clone(source.Annotations))
	source.Annotations = nil
	check(map[string]string{})
}

func TestBoundDomainRouteSettings(t *testing.T) {
	source := testIngress()
	source.Spec.IngressClassName = new("higress")
	source.Labels = map[string]string{"destination": "new", "higress.io/destination": "new.dns"}
	source.Annotations = map[string]string{
		"destination": "new", "higress.io/destination": "new.dns", "kubernetes.io/ingress.class": "higress",
		"higress.io/enable-rewrite": "true", "higress.io/rewrite-target": "/api", "higress.io/upstream-vhost": "api.example.com",
		"higress.io/enable-header-control": "true", "higress.io/request-header-control-add": "X-Test two words",
		"disabled.higress.io/response-header-control-remove": "X-Key",
		"higress.io/enable-cors":                             "true", "higress.io/cors-allow-origin": "https://example.com",
		"higress.io/proxy-next-upstream-tries": "2", "higress.io/route-limit-rps": "10",
		"nginx.ingress.kubernetes.io/whitelist-source-range": "192.0.2.0/24",
		"higress.io/temporal-redirect":                       "https://example.com", "higress.io/canary-by-header": "X-Test",
	}
	existing := source.DeepCopy()
	existing.Labels = map[string]string{"w7.cc/ingress-rootname": "root", "w7.cc/zhida": "true", "external": "keep"}
	existing.Annotations = map[string]string{
		"higress.io/ssl-redirect": "true", "addon.w7panel.com/ssl-redirect": "true",
		"higress.io/canary-weight": "30", "higress.io/permanent-redirect": "stale",
		"disabled.higress.io/cors-allow-origin": "stale", "w7.cc/child-hosts": "[]",
		"higress.io/custom": "keep", "cert-manager.io/issuer": "stale",
	}
	client := testTLSClient(t, existing).Build()
	alias := domain{Name: "a", Host: "a.example.com"}
	actual, err := syncIngress(client, source, alias, "root-a", "root")
	if err != nil {
		t.Fatal(err)
	}
	want := maps.Clone(source.Annotations)
	want["higress.io/custom"] = "keep"
	want["addon.w7panel.com/ssl-redirect"], want["higress.io/ssl-redirect"] = "false", "false"
	if !maps.Equal(actual.Annotations, want) || *actual.Spec.IngressClassName != "higress" ||
		actual.Labels["higress.io/destination"] != "new.dns" || actual.Labels["destination"] != "new" ||
		actual.Labels["external"] != "keep" || actual.Labels["w7.cc/zhida"] != "" {
		t.Fatalf("route settings out of sync: %+v", actual.ObjectMeta)
	}
	source.Annotations, source.Labels = nil, nil
	actual, err = syncIngress(client, source, alias, "root-a", "root")
	if err != nil || len(actual.Annotations) != 3 || actual.Labels["higress.io/destination"] != "" || actual.Labels["destination"] != "" {
		t.Fatalf("stale proxy settings after switching to Service: %v, %+v", err, actual)
	}
}

func TestBoundDomainCanaryLifecycle(t *testing.T) {
	ctx := t.Context()
	root := testIngress()
	root.Annotations = map[string]string{"w7.cc/child-hosts": `[{"name":"a","host":"a.example.com"},{"name":"b","host":"b.example.com"}]`}
	path := root.DeepCopy()
	path.Name, path.UID = "path", "path"
	path.Labels = map[string]string{"parents": root.Name}
	path.Annotations = map[string]string{"higress.io/use-regex": "true", "higress.io/match-method": "POST"}
	path.Spec.Rules[0].HTTP.Paths[0].Path = "/(foo|bar)"
	path.Spec.Rules[0].HTTP.Paths[0].PathType = new(networkingv1.PathTypePrefix)
	gray := path.DeepCopy()
	gray.Name, gray.UID = "gray", "gray"
	gray.Labels = map[string]string{"parents": path.Name, "parentsPath": "old"}
	gray.Annotations = map[string]string{"higress.io/canary": "true", "higress.io/canary-weight": "20"}
	gray.Spec.Rules[0].HTTP.Paths[0].Path = "/old"
	gray.Spec.Rules[0].HTTP.Paths[0].Backend.Service.Name = "beta"
	client := testTLSClient(t, root, path, gray).Build()
	get := func(name string) *networkingv1.Ingress {
		t.Helper()
		item := &networkingv1.Ingress{}
		err := client.Get(ctx, types.NamespacedName{Namespace: root.Namespace, Name: name}, item)
		if apierrors.IsNotFound(err) {
			return nil
		}
		if err != nil {
			t.Fatal(err)
		}
		return item
	}
	OnAdd(client, root)
	for _, name := range []string{"gray", "gray-a", "gray-b"} {
		item := get(name)
		if item == nil {
			t.Fatalf("%s not created", name)
		}
		p := item.Spec.Rules[0].HTTP.Paths[0]
		if p.Path != "/(foo|bar)" || p.Backend.Service.Name != "beta" || item.Annotations["higress.io/canary-weight"] != "20" ||
			item.Annotations["higress.io/use-regex"] != "true" || item.Annotations["higress.io/match-method"] != "POST" ||
			item.Labels["parentsPath"] != strings.ToLower(helper.StringToMD5(p.Path)) {
			t.Fatalf("%s has wrong canary configuration: %+v", name, item)
		}
	}
	changed := path.DeepCopy()
	changed.Spec.Rules[0].HTTP.Paths[0].PathType = new(networkingv1.PathTypeExact)
	delete(changed.Annotations, "higress.io/use-regex")
	if err := client.Update(ctx, changed); err != nil {
		t.Fatal(err)
	}
	OnUpdate(client, path, changed)
	if item := get("gray-a"); *item.Spec.Rules[0].HTTP.Paths[0].PathType != networkingv1.PathTypeExact || item.Annotations["higress.io/use-regex"] != "" {
		t.Fatalf("canary still uses regex: %+v", item)
	}
	old := get("gray")
	edited := old.DeepCopy()
	edited.Annotations["higress.io/canary-weight"] = "40"
	if err := client.Update(ctx, edited); err != nil {
		t.Fatal(err)
	}
	OnUpdate(client, old, edited)
	if item := get("gray-b"); item.Labels["parents"] != "path-b" || item.Annotations["higress.io/canary-weight"] != "40" {
		t.Fatalf("canary edit not propagated: %+v", item)
	}
	unbound := root.DeepCopy()
	unbound.Annotations["w7.cc/child-hosts"] = `[{"name":"b","host":"renamed.example.com"}]`
	if err := client.Update(ctx, unbound); err != nil {
		t.Fatal(err)
	}
	OnUpdate(client, root, unbound)
	for _, name := range []string{"app", "path", "gray"} {
		if get(name+"-a") != nil || get(name + "-b").Spec.Rules[0].Host != "renamed.example.com" || get(name) == nil {
			t.Fatalf("unexpected copies after unbinding and renaming %s", name)
		}
	}
	if err := client.Delete(ctx, changed); err != nil {
		t.Fatal(err)
	}
	OnDelete(client, changed)
	if get("path-b") != nil || get("gray-b") != nil || get("app-b") == nil {
		t.Fatal("removing a path must clean only its bound routes")
	}
}

func TestBoundDomainFailureDoesNotBlockOtherHosts(t *testing.T) {
	root := testIngress()
	root.Annotations = map[string]string{"w7.cc/child-hosts": `[{"name":"bad","host":"*.example.org","autoSsl":true},{"name":"ok","host":"ok.example.com"}]`}
	client := testTLSClient(t, root).Build()
	sync := newIngressSync(client, root)
	if err := sync.syncRoot(); err == nil || !strings.Contains(err.Error(), "app-bad") {
		t.Fatalf("expected a failure identifying the invalid DNS grant: %v", err)
	}
	if _, err := sync.getIngress("app-ok", root.Namespace); err != nil {
		t.Fatalf("valid alias skipped: %v", err)
	}
}

func TestBoundDomainInvalidBindingDoesNotDeleteCopies(t *testing.T) {
	root := testIngress()
	root.Annotations = map[string]string{"w7.cc/child-hosts": `[{"name":"alias","host":"alias.example.com"}]`}
	client := testTLSClient(t, root).Build()
	OnAdd(client, root)
	broken := root.DeepCopy()
	broken.Annotations["w7.cc/child-hosts"] = `[{"name":"alias","host":"alias.example.com","sslRedirect":"false"}]`
	OnUpdate(client, root, broken)
	if err := client.Get(t.Context(), types.NamespacedName{Namespace: root.Namespace, Name: "app-alias"}, &networkingv1.Ingress{}); err != nil {
		t.Fatalf("invalid configuration removed a bound Ingress: %v", err)
	}
}

func TestBoundDomainProtectsUnmanagedIngress(t *testing.T) {
	root := testIngress()
	root.Annotations = map[string]string{"w7.cc/child-hosts": `[{"name":"taken","host":"alias.example.com"}]`}
	foreign := testIngress()
	foreign.Name, foreign.UID = "app-taken", "unmanaged"
	client := testTLSClient(t, root, foreign).Build()
	sync := newIngressSync(client, root)
	if err := sync.syncRoot(); err == nil {
		t.Fatal("expected a name conflict")
	}
	unbound := root.DeepCopy()
	delete(unbound.Annotations, "w7.cc/child-hosts")
	OnUpdate(client, root, unbound)
	got, err := sync.getIngress(foreign.Name, root.Namespace)
	if err != nil || got.UID != foreign.UID || got.Spec.Rules[0].Host != foreign.Spec.Rules[0].Host || !isMain(got.Ingress) {
		t.Fatalf("unmanaged Ingress modified or removed: %+v, %v", got, err)
	}
}

func disabledSyncRootDomain(t *testing.T) {
	sdk := k8s.NewK8sClient()

	ing, err := sdk.ClientSet.NetworkingV1().Ingresses("default").Get(sdk.Ctx, "ing-gverlhgv", metav1.GetOptions{})
	domains := []domain{
		{
			Name:        "a",
			Host:        "a.com",
			AutoSsl:     false,
			SslRedirect: false,
		},
		{
			Name:        "b",
			Host:        "b.com",
			AutoSsl:     true,
			SslRedirect: true,
		},
	}
	data, err := json.Marshal(domains)
	if err != nil {
		t.Error(err)
	}
	ing.Annotations["w7.cc/child-hosts"] = string(data)
	sdk.ClientSet.NetworkingV1().Ingresses("default").Update(sdk.Ctx, ing, metav1.UpdateOptions{})
}

func disabledSyncRoot(t *testing.T) {
	sdk := k8s.NewK8sClient()
	client, err := sdk.ToSigClient()
	if err != nil {
		t.Error(err)
	}
	ing, err := sdk.ClientSet.NetworkingV1().Ingresses("default").Get(sdk.Ctx, "ing-cggfcihm", metav1.GetOptions{})
	sync := &ingressSync{client: client, ingress: &ingress{ing}}
	sync.syncRoot()
}

func disabledSyncChild(t *testing.T) {
	sdk := k8s.NewK8sClient()
	client, err := sdk.ToSigClient()
	if err != nil {
		t.Error(err)
	}
	ing, err := sdk.ClientSet.NetworkingV1().Ingresses("default").Get(sdk.Ctx, "ing-hlrntmgb", metav1.GetOptions{})
	sync := &ingressSync{client: client, ingress: &ingress{ing}}
	sync.syncChild()
}

func disabledSyncRootDelete(t *testing.T) {
	sdk := k8s.NewK8sClient()
	client, err := sdk.ToSigClient()
	if err != nil {
		t.Error(err)
	}
	ing, err := sdk.ClientSet.NetworkingV1().Ingresses("default").Get(sdk.Ctx, "ing-drttficj", metav1.GetOptions{})
	sync := &ingressSync{client: client, ingress: &ingress{ing}}
	sync.syncRootDelete()

}

func disabledSyncChildDelete(t *testing.T) {
	sdk := k8s.NewK8sClient()
	client, err := sdk.ToSigClient()
	if err != nil {
		t.Error(err)
	}
	ing, err := sdk.ClientSet.NetworkingV1().Ingresses("default").Get(sdk.Ctx, "ing-byndqqar", metav1.GetOptions{})
	sync := &ingressSync{client: client, ingress: &ingress{ing}}
	sync.syncChildDelete()
}

func TestMd5(t *testing.T) {
	md5str := helper.StringToMD5("/ccc")
	t.Log(strings.ToLower(md5str))
}
