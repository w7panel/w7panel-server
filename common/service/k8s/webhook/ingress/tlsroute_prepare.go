package ingress

import (
	"encoding/json"
	"fmt"

	networkingv1 "k8s.io/api/networking/v1"
)

const tlsRestoreAnnotation = "w7panel.com/tls-restore"

var certificateAnnotations = []string{
	"cert-manager.io/cluster-issuer", "cert-manager.io/issuer", "cert-manager.io/renew-before",
	"w7.cc/dns-profile", "w7.cc/dns-grant",
}

type savedCertificate struct {
	TLS         []networkingv1.IngressTLS `json:"tls"`
	Annotations map[string]string         `json:"annotations"`
}

// PrepareTLSIngress keeps certificate changes in admission; callers only set the mode annotation.
func PrepareTLSIngress(current, previous *networkingv1.Ingress) error {
	mode := current.Annotations[TLSRouteAnnotation]
	oldMode := ""
	if previous != nil {
		oldMode = previous.Annotations[TLSRouteAnnotation]
	}
	if mode == "" && oldMode != "passthrough" {
		return nil
	}
	if current.Annotations == nil {
		current.Annotations = map[string]string{}
	}
	if mode == "passthrough" {
		if oldMode != "passthrough" {
			source := current
			if previous != nil {
				source = previous
			}
			saved := savedCertificate{TLS: source.Spec.TLS, Annotations: map[string]string{}}
			for _, key := range certificateAnnotations {
				if value, ok := source.Annotations[key]; ok {
					saved.Annotations[key] = value
				}
			}
			// 补齐透传模式时，证书可能已经移入备份，不能用空配置覆盖它。
			if previous != nil && oldMode == "" && len(saved.TLS) == 0 && len(saved.Annotations) == 0 && previous.Annotations[tlsRestoreAnnotation] != "" {
				current.Annotations[tlsRestoreAnnotation] = previous.Annotations[tlsRestoreAnnotation]
			} else {
				data, err := json.Marshal(saved)
				if err != nil {
					return err
				}
				current.Annotations[tlsRestoreAnnotation] = string(data)
			}
		} else if current.Annotations[tlsRestoreAnnotation] == "" {
			current.Annotations[tlsRestoreAnnotation] = previous.Annotations[tlsRestoreAnnotation]
		}
		if oldMode == "passthrough" && len(current.Spec.Rules) == 1 && len(previous.Spec.Rules) == 1 && current.Spec.Rules[0].Host != previous.Spec.Rules[0].Host {
			var saved savedCertificate
			if err := json.Unmarshal([]byte(current.Annotations[tlsRestoreAnnotation]), &saved); err != nil {
				return fmt.Errorf("SSL 透传原证书配置无效: %w", err)
			}
			for i := range saved.TLS {
				saved.TLS[i].Hosts = []string{current.Spec.Rules[0].Host}
			}
			data, _ := json.Marshal(saved)
			current.Annotations[tlsRestoreAnnotation] = string(data)
		}
		current.Spec.TLS = nil
		for _, key := range certificateAnnotations {
			delete(current.Annotations, key)
		}
		delete(current.Annotations, TLSServiceAnnotation)
		delete(current.Annotations, TLSPortAnnotation)
		return nil
	}
	if oldMode != "passthrough" {
		return nil
	}
	var saved savedCertificate
	if err := json.Unmarshal([]byte(previous.Annotations[tlsRestoreAnnotation]), &saved); err != nil {
		return fmt.Errorf("SSL 透传原证书配置无效: %w", err)
	}
	current.Spec.TLS = saved.TLS
	for i := range current.Spec.TLS {
		if len(current.Spec.Rules) == 1 {
			current.Spec.TLS[i].Hosts = []string{current.Spec.Rules[0].Host}
		}
	}
	for _, key := range certificateAnnotations {
		delete(current.Annotations, key)
	}
	for key, value := range saved.Annotations {
		current.Annotations[key] = value
	}
	delete(current.Annotations, tlsRestoreAnnotation)
	delete(current.Annotations, TLSServiceAnnotation)
	delete(current.Annotations, TLSPortAnnotation)
	return nil
}

type childTLSRestore struct {
	AutoSsl      bool   `json:"autoSsl"`
	DNSProfileID string `json:"dnsProfileId"`
	DNSGrant     string `json:"dnsGrant"`
}

// PrepareChildTLSModes stores child certificate settings in the parent annotation.
func PrepareChildTLSModes(current, previous *networkingv1.Ingress) error {
	raw := current.Annotations["w7.cc/child-hosts"]
	if raw == "" {
		return nil
	}
	var children []map[string]json.RawMessage
	if err := json.Unmarshal([]byte(raw), &children); err != nil {
		return err
	}
	oldChildren := map[string]map[string]json.RawMessage{}
	if previous != nil && previous.Annotations["w7.cc/child-hosts"] != "" {
		var old []map[string]json.RawMessage
		if err := json.Unmarshal([]byte(previous.Annotations["w7.cc/child-hosts"]), &old); err != nil {
			return err
		}
		for _, child := range old {
			oldChildren[childString(child, "name")] = child
		}
	}
	changed := false
	for _, child := range children {
		old := oldChildren[childString(child, "name")]
		mode, oldMode := childString(child, "tlsRoute"), childString(old, "tlsRoute")
		if mode == "passthrough" && oldMode != "passthrough" {
			if old == nil {
				old = child
			}
			saved := childTLSRestore{childBool(old, "autoSsl"), childString(old, "dnsProfileId"), childString(old, "dnsGrant")}
			data, _ := json.Marshal(saved)
			child["tlsRestore"], _ = json.Marshal(string(data))
			child["autoSsl"] = json.RawMessage("false")
			delete(child, "tlsService")
			delete(child, "tlsPort")
			changed = true
		} else if mode != "passthrough" && oldMode == "passthrough" {
			var saved childTLSRestore
			if err := json.Unmarshal([]byte(childString(old, "tlsRestore")), &saved); err != nil {
				return fmt.Errorf("子域名 SSL 透传原配置无效: %w", err)
			}
			child["autoSsl"], _ = json.Marshal(saved.AutoSsl)
			child["dnsProfileId"], _ = json.Marshal(saved.DNSProfileID)
			child["dnsGrant"], _ = json.Marshal(saved.DNSGrant)
			delete(child, "tlsRestore")
			delete(child, "tlsService")
			delete(child, "tlsPort")
			changed = true
		}
	}
	if changed {
		data, err := json.Marshal(children)
		if err != nil {
			return err
		}
		current.Annotations["w7.cc/child-hosts"] = string(data)
	}
	return nil
}

func childString(child map[string]json.RawMessage, key string) string {
	var value string
	_ = json.Unmarshal(child[key], &value)
	return value
}

func childBool(child map[string]json.RawMessage, key string) bool {
	var value bool
	_ = json.Unmarshal(child[key], &value)
	return value
}
