package helm

import (
	"bytes"
	"testing"
)

func TestPassthroughIngressSkipsCertificateDefaults(t *testing.T) {
	manifest := []byte(`apiVersion: networking.k8s.io/v1
kind: Ingress
metadata:
  name: app
  annotations:
    w7panel.com/tls-route: passthrough
spec:
  tls:
    - hosts: [app.example.com]
      secretName: old
  rules:
    - host: app.example.com
`)
	rendered, err := (&ingressCertificateRenderer{namespace: "test", autoSSLHosts: []string{"app.example.com"}}).renderDocument(manifest)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(rendered, manifest) {
		t.Fatalf("passthrough Ingress was changed: %s", rendered)
	}
}
