package ingress

import (
	"encoding/json"
	"testing"

	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestPrepareTLSIngressRoundTrip(t *testing.T) {
	old := &networkingv1.Ingress{
		ObjectMeta: metav1.ObjectMeta{Annotations: map[string]string{"cert-manager.io/cluster-issuer": "issuer"}},
		Spec: networkingv1.IngressSpec{
			Rules: []networkingv1.IngressRule{{Host: "old.example.com"}},
			TLS:   []networkingv1.IngressTLS{{Hosts: []string{"old.example.com"}, SecretName: "original"}},
		},
	}
	enabled := old.DeepCopy()
	enabled.Annotations[TLSRouteAnnotation] = "passthrough"
	if err := PrepareTLSIngress(enabled, old); err != nil {
		t.Fatal(err)
	}
	if len(enabled.Spec.TLS) != 0 || enabled.Annotations["cert-manager.io/cluster-issuer"] != "" || enabled.Annotations[tlsRestoreAnnotation] == "" {
		t.Fatalf("certificate was not saved and cleared: %+v", enabled)
	}
	renamed := enabled.DeepCopy()
	renamed.Spec.Rules[0].Host = "new.example.com"
	if err := PrepareTLSIngress(renamed, enabled); err != nil {
		t.Fatal(err)
	}
	disabled := renamed.DeepCopy()
	disabled.Annotations[TLSRouteAnnotation] = "termination"
	if err := PrepareTLSIngress(disabled, renamed); err != nil {
		t.Fatal(err)
	}
	if len(disabled.Spec.TLS) != 1 || disabled.Spec.TLS[0].SecretName != "original" || disabled.Spec.TLS[0].Hosts[0] != "new.example.com" || disabled.Annotations["cert-manager.io/cluster-issuer"] != "issuer" || disabled.Annotations[tlsRestoreAnnotation] != "" {
		t.Fatalf("certificate was not restored: %+v", disabled)
	}
}

func TestPrepareChildTLSModesPreservesOtherFields(t *testing.T) {
	old := &networkingv1.Ingress{ObjectMeta: metav1.ObjectMeta{Annotations: map[string]string{
		"w7.cc/child-hosts": `[{"name":"child","host":"child.example.com","autoSsl":true,"dnsProfileId":"profile","extra":{"keep":true}}]`,
	}}}
	enabled := old.DeepCopy()
	enabled.Annotations["w7.cc/child-hosts"] = `[{"name":"child","host":"child.example.com","tlsRoute":"passthrough","autoSsl":true,"dnsProfileId":"profile","extra":{"keep":true}}]`
	if err := PrepareChildTLSModes(enabled, old); err != nil {
		t.Fatal(err)
	}
	var children []map[string]json.RawMessage
	_ = json.Unmarshal([]byte(enabled.Annotations["w7.cc/child-hosts"]), &children)
	if childBool(children[0], "autoSsl") || childString(children[0], "tlsRestore") == "" || string(children[0]["extra"]) != `{"keep":true}` {
		t.Fatalf("child state was not saved: %s", enabled.Annotations["w7.cc/child-hosts"])
	}
	disabled := enabled.DeepCopy()
	children[0]["tlsRoute"] = json.RawMessage(`"termination"`)
	data, _ := json.Marshal(children)
	disabled.Annotations["w7.cc/child-hosts"] = string(data)
	if err := PrepareChildTLSModes(disabled, enabled); err != nil {
		t.Fatal(err)
	}
	children = nil
	_ = json.Unmarshal([]byte(disabled.Annotations["w7.cc/child-hosts"]), &children)
	if !childBool(children[0], "autoSsl") || childString(children[0], "dnsProfileId") != "profile" || childString(children[0], "tlsRestore") != "" {
		t.Fatalf("child state was not restored: %s", disabled.Annotations["w7.cc/child-hosts"])
	}
}
