package webhook

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"net/http"
	"os"
	"time"

	"github.com/w7panel/w7panel/common/helper"
	"github.com/w7panel/w7panel/common/service/k8s"
	"github.com/w7panel/w7panel/common/service/k8s/oversold"
	"github.com/we7coreteam/w7-rangine-go/v2/pkg/support/facade"
	admissionv1 "k8s.io/api/admissionregistration/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/webhook"
)

const agentWebhookPort = 9444

func PanelListenerEnabled() bool {
	return facade.GetConfig().GetBool("webhook.enabled") && os.Getenv("AGENT_WEBHOOK_MODE") != "agent"
}

func StartAgent(ctx context.Context, sdk *k8s.Sdk, panel, nodeOversold bool) error {
	server := webhook.NewServer(webhook.Options{Port: agentWebhookPort, CertDir: "/etc/w7panel/agent-webhook/tls"})
	if panel {
		client, err := sdk.ToSigClient()
		if err != nil {
			return err
		}
		server.Register("/mutate", &webhook.Admission{Handler: MigrationAdmission(sdk.ClientSet, NewResourceMutator(client, sdk))})
	}
	if nodeOversold {
		oversold.Register(server)
	}
	server.Register("/readyz", http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		writer.WriteHeader(http.StatusOK)
	}))
	return server.Start(ctx)
}

func PrepareAgent(sdk *k8s.Sdk, service, mode string, panel, nodeOversold bool) error {
	namespace := sdk.GetNamespace()
	host := service + "." + namespace + ".svc"
	certManager := !helper.IsChildAgent() && facade.GetConfig().GetBool("webhook.certManager.enabled")
	if !certManager {
		certs := NewCert(sdk)
		certs.secretName = service + "-tls"
		if _, err := certs.GetCert(host); err != nil {
			return err
		}
	}
	if mode == "stage" {
		if nodeOversold {
			return restoreLegacyOversold(sdk, namespace)
		}
		return nil
	}
	secret, err := sdk.ClientSet.CoreV1().Secrets(namespace).Get(sdk.Ctx, service+"-tls", metav1.GetOptions{})
	if err != nil {
		return err
	}
	target := webhookTLSConfig{CABundle: secret.Data["ca.crt"], Port: agentWebhookPort}
	if certManager {
		target.InjectCAFrom = namespace + "/" + service
	} else {
		target.CABundle = secret.Data["tls.crt"]
	}
	if err := probeWebhook(host, target.Port, target.CABundle); err != nil {
		return err
	}
	if panel {
		if err := NewWebHookMutate(sdk).createOrUpdatePanelRules(target, service, namespace); err != nil {
			return err
		}
	}
	if nodeOversold {
		return switchOversold(sdk, service, namespace, target)
	}
	return nil
}

func probeWebhook(host string, port int32, ca []byte) error {
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(ca) {
		return fmt.Errorf("agent webhook CA for %s is missing or invalid", host)
	}
	transport := &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: 3 * time.Second}
	response, err := client.Get(fmt.Sprintf("https://%s:%d/readyz", host, port))
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("agent webhook readiness: %s", response.Status)
	}
	return nil
}

func switchOversold(sdk *k8s.Sdk, service, namespace string, target webhookTLSConfig) error {
	configs := sdk.ClientSet.AdmissionregistrationV1().MutatingWebhookConfigurations()
	config, err := configs.Get(sdk.Ctx, svcName+"-agent-oversold."+namespace, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return fmt.Errorf("waiting for Helm to install the oversold admission rules: %w", err)
	}
	if err != nil {
		return err
	}
	return updateOversold(sdk, config, service, namespace, target)
}

func restoreLegacyOversold(sdk *k8s.Sdk, namespace string) error {
	service := svcName + "-agent-oversold"
	config, err := sdk.ClientSet.AdmissionregistrationV1().MutatingWebhookConfigurations().Get(sdk.Ctx, service+"."+namespace, metav1.GetOptions{})
	if err != nil {
		return err
	}
	for _, item := range config.Webhooks {
		if item.Name == "oversold.w7panel.w7.com" && item.ClientConfig.Service != nil && item.ClientConfig.Service.Name == service {
			return nil
		}
	}
	secret, err := sdk.ClientSet.CoreV1().Secrets(namespace).Get(sdk.Ctx, service+"-tls", metav1.GetOptions{})
	if err != nil {
		return err
	}
	target := webhookTLSConfig{Port: 443, CABundle: secret.Data["ca.crt"], InjectCAFrom: namespace + "/" + service}
	if err := probeWebhook(service+"."+namespace+".svc", target.Port, target.CABundle); err != nil {
		return err
	}
	return updateOversold(sdk, config, service, namespace, target)
}

func updateOversold(sdk *k8s.Sdk, config *admissionv1.MutatingWebhookConfiguration, service, namespace string, target webhookTLSConfig) error {
	for index := range config.Webhooks {
		item := &config.Webhooks[index]
		if item.Name != "oversold.w7panel.w7.com" {
			continue
		}
		path := "/mutate-oversold"
		item.ClientConfig = admissionv1.WebhookClientConfig{
			Service:  &admissionv1.ServiceReference{Name: service, Namespace: namespace, Port: &target.Port, Path: &path},
			CABundle: target.CABundle,
		}
		if config.Annotations == nil {
			config.Annotations = map[string]string{}
		}
		if target.InjectCAFrom != "" {
			config.Annotations[certManagerInjectCAFromAnnotation] = target.InjectCAFrom
		} else {
			delete(config.Annotations, certManagerInjectCAFromAnnotation)
		}
		_, err := sdk.ClientSet.AdmissionregistrationV1().MutatingWebhookConfigurations().Update(sdk.Ctx, config, metav1.UpdateOptions{})
		return err
	}
	return fmt.Errorf("oversold admission rule missing from %s", config.Name)
}
