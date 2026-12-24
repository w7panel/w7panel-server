package helm

import (
	"bytes"
	"strings"
	"testing"

	networkingv1 "k8s.io/api/networking/v1"
	"sigs.k8s.io/yaml"
)

func TestPassthroughIngressSkipsCertificateDefaults(t *testing.T) {
	manifest := []byte(`apiVersion: networking.k8s.io/v1
kind: Ingress
metadata:
  name: app
  annotations:
    addon.w7panel.com/tls-route: passthrough
    w7panel.com/tls-route: termination
spec:
  tls:
    - hosts: [app.example.com]
      secretName: old
  rules:
    - host: app.example.com
`)
	rendered, err := (&ingressCertificateRenderer{namespace: "test", releaseName: "shop", autoSSLHosts: []string{"app.example.com"}}).renderDocument(manifest)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(rendered, manifest) {
		t.Fatalf("passthrough Ingress was changed: %s", rendered)
	}
}

func TestIngressCertificateDefaultsPreserveGroup(t *testing.T) {
	renderer := ingressCertificateRenderer{namespace: "team", releaseName: "shop", autoSSLHosts: []string{"app.example.com"}}
	rendered, err := renderer.renderDocument([]byte(`apiVersion: networking.k8s.io/v1
kind: Ingress
metadata:
  name: app
  labels:
    w7panel.com/group-name: custom
spec:
  tls:
    - hosts: [app.example.com]
`))
	if err != nil {
		t.Fatal(err)
	}
	var ingress networkingv1.Ingress
	if err := yaml.Unmarshal(rendered, &ingress); err != nil {
		t.Fatal(err)
	}
	if ingress.Labels["w7panel.com/group-name"] != "custom" ||
		ingress.Annotations["cert-manager.io/cluster-issuer"] != "w7-letsencrypt-prod" ||
		ingress.Annotations["cert-manager.io/renew-before"] != "30m" {
		t.Fatalf("unexpected Ingress metadata: %s", rendered)
	}
}

func TestIngressRendererPreservesChartGroupLabels(t *testing.T) {
	service := `apiVersion: v1
kind: Service
metadata:
  name: front-door
  namespace: shared
  labels:
    w7panel.com/group-name: custom
  annotations:
    meta.helm.sh/release-name: shop
    meta.helm.sh/release-namespace: team
spec:
  selector:
    app.kubernetes.io/instance: shop
`
	for _, tc := range []struct{ name, namespace, manifest string }{
		{"explicit group", "team", service},
		{"no group", "team", "apiVersion: apps/v1\nkind: Deployment\nmetadata:\n  name: shop\n"},
		{"long namespace", strings.Repeat("n", 60), service},
	} {
		t.Run(tc.name, func(t *testing.T) {
			renderer := ingressCertificateRenderer{namespace: tc.namespace, releaseName: "shop"}
			rendered, err := renderer.renderDocument([]byte(tc.manifest))
			if err != nil || string(rendered) != tc.manifest {
				t.Fatalf("unexpected chart changes: err=%v manifest=%s", err, rendered)
			}
		})
	}
}
