package webhook

import (
	"bytes"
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
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/util/retry"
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
	RegisterReadiness(server)
	return server.Start(ctx)
}

func RegisterReadiness(server webhook.Server) {
	server.Register("/readyz", http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		writer.WriteHeader(http.StatusOK)
	}))
}

func PrepareAgentCertificate(sdk *k8s.Sdk, service string) error {
	if !helper.IsChildAgent() && facade.GetConfig().GetBool("webhook.certManager.enabled") {
		return nil
	}
	host := service + "." + sdk.GetNamespace() + ".svc"
	certs := NewCert(sdk)
	certs.secretName = service + "-tls"
	cert, err := certs.GetCert(host)
	if err != nil {
		return err
	}
	ca := []byte(cert.Cert)
	if err := probeWebhook(host, agentWebhookPort, ca); err != nil {
		return err
	}
	return syncSelfSignedCA(sdk, service, agentWebhookPort, ca)
}

// Only the release's registrations already pointing at this listener need the renewed trust bundle.
func syncSelfSignedCA(sdk *k8s.Sdk, service string, port int32, ca []byte) error {
	namespace := sdk.GetNamespace()
	configs := sdk.ClientSet.AdmissionregistrationV1().MutatingWebhookConfigurations()
	names := []string{
		svcName, svcName + "-crd", svcName + "-jobs",
		svcName + "-webhook", svcName + "-crd-webhook", svcName + "-webhook-jobs",
	}
	if !helper.IsChildAgent() {
		names = append(names, svcName+"-oversold")
	}
	for _, name := range names {
		err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
			config, err := configs.Get(sdk.Ctx, name, metav1.GetOptions{})
			if apierrors.IsNotFound(err) {
				return nil
			}
			if err != nil {
				return err
			}
			if config.Annotations["meta.helm.sh/release-namespace"] != namespace ||
				config.Annotations["cert-manager.io/inject-ca-from"] != "" {
				return nil
			}
			changed := false
			for index := range config.Webhooks {
				target := &config.Webhooks[index].ClientConfig
				if target.Service != nil && target.Service.Name == service && target.Service.Namespace == namespace &&
					target.Service.Port != nil && *target.Service.Port == port && !bytes.Equal(target.CABundle, ca) {
					target.CABundle = ca
					changed = true
				}
			}
			if !changed {
				return nil
			}
			_, err = configs.Update(sdk.Ctx, config, metav1.UpdateOptions{})
			return err
		})
		if err != nil {
			return err
		}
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
