package webhook

import (
	"fmt"

	"github.com/w7panel/w7panel/common/helper"
	"github.com/w7panel/w7panel/common/service/k8s"
	"k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	// admissionregistrationv1 "k8s.io/client-go/kubernetes/typed/admissionregistration/v1"
	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
)

const WebHookName = "webhook-w7panel"
const certManagerInjectCAFromAnnotation = "cert-manager.io/inject-ca-from"

type WebHookMutate struct {
	sdk *k8s.Sdk
}

type webhookTLSConfig struct {
	CABundle     []byte
	InjectCAFrom string
	Port         int32
}

func NewWebHookMutate(sdk *k8s.Sdk) *WebHookMutate {
	return &WebHookMutate{
		sdk: sdk,
	}
}
func getOperations() []admissionregistrationv1.RuleWithOperations {
	if helper.IsChildAgent() {
		return getAgentOperations()
	}
	return getDefaultOperations()
}

func getCrdOperations() []admissionregistrationv1.RuleWithOperations {
	if helper.IsChildAgent() {
		return getAgentCrdOperations()
	}
	return getDefaultCrdOperations()
}

func getMatchConditions() []admissionregistrationv1.MatchCondition {
	return []admissionregistrationv1.MatchCondition{
		{
			Name:       "only-longhorn-storageclass",
			Expression: `request.resource.group != "storage.k8s.io" || request.resource.resource != "storageclasses" || object.metadata.name == "longhorn"`,
		},
		{
			Name:       "only-k3k-logo-configmap",
			Expression: `request.resource.group != "" || request.resource.resource != "configmaps" || (object.metadata.name == "k3k.logo.config" && request.namespace == "kube-system")`,
		},
	}
}

func getAgentOperations() []admissionregistrationv1.RuleWithOperations {
	return []admissionregistrationv1.RuleWithOperations{
		certificateMutationRule(),
		podMutationRule(),
		{
			Operations: []admissionregistrationv1.OperationType{"CREATE", "UPDATE", "DELETE"},
			Rule: admissionregistrationv1.Rule{
				APIGroups:   []string{"networking.k8s.io"},
				APIVersions: []string{"v1"},
				Resources:   []string{"ingresses"},
			},
		},

		{
			Operations: []admissionregistrationv1.OperationType{"CREATE", "UPDATE", "DELETE"},
			Rule: admissionregistrationv1.Rule{
				APIGroups:   []string{""},
				APIVersions: []string{"v1"},
				Resources:   []string{"secrets"},
			},
		},
	}
}

func getAgentCrdOperations() []admissionregistrationv1.RuleWithOperations {
	return []admissionregistrationv1.RuleWithOperations{
		{
			Operations: []admissionregistrationv1.OperationType{"CREATE", "UPDATE"},
			Rule: admissionregistrationv1.Rule{
				APIGroups:   []string{"microapp.w7.cc", "w7panel.w7.com"},
				APIVersions: []string{"v1alpha1"},
				Resources:   []string{"microapps"},
			},
		},
		{
			Operations: []admissionregistrationv1.OperationType{"CREATE", "UPDATE"},
			Rule: admissionregistrationv1.Rule{
				APIGroups:   []string{"w7panel.w7.com"},
				APIVersions: []string{"v1alpha1"},
				Resources:   []string{"sites"},
			},
		},
	}
}

func getDefaultOperations() []admissionregistrationv1.RuleWithOperations {
	return []admissionregistrationv1.RuleWithOperations{
		certificateMutationRule(),
		{
			Operations: []admissionregistrationv1.OperationType{"CREATE", "UPDATE"},
			Rule: admissionregistrationv1.Rule{
				APIGroups:   []string{""},
				APIVersions: []string{"v1"},
				Resources:   []string{"services"},
			},
		},

		{
			Operations: []admissionregistrationv1.OperationType{"CREATE", "UPDATE"},
			Rule: admissionregistrationv1.Rule{
				APIGroups:   []string{""},
				APIVersions: []string{"v1"},
				Resources:   []string{"configmaps"},
			},
		},

		{
			Operations: []admissionregistrationv1.OperationType{"CREATE", "UPDATE"},
			Rule: admissionregistrationv1.Rule{
				APIGroups:   []string{"apps"},
				APIVersions: []string{"v1"},
				Resources:   []string{"statefulsets"},
				// Scope:       ptr.String(admissionregistrationv1.NamespacedScope),
			},
		},
		{
			Operations: []admissionregistrationv1.OperationType{"CREATE", "UPDATE"},
			Rule: admissionregistrationv1.Rule{
				APIGroups:   []string{"apps"},
				APIVersions: []string{"v1"},
				Resources:   []string{"deployments"},
			},
		},
		{
			Operations: []admissionregistrationv1.OperationType{"CREATE", "UPDATE"},
			Rule: admissionregistrationv1.Rule{
				APIGroups:   []string{"apps"},
				APIVersions: []string{"v1"},
				Resources:   []string{"daemonsets"},
			},
		},
		{
			Operations: []admissionregistrationv1.OperationType{"CREATE", "UPDATE", "DELETE"},
			Rule: admissionregistrationv1.Rule{
				APIGroups:   []string{"networking.k8s.io"},
				APIVersions: []string{"v1"},
				Resources:   []string{"ingresses"},
			},
		},

		podMutationRule(),
		{
			Operations: []admissionregistrationv1.OperationType{"CREATE", "UPDATE", "DELETE"},
			Rule: admissionregistrationv1.Rule{
				APIGroups:   []string{""},
				APIVersions: []string{"v1"},
				Resources:   []string{"secrets"},
			},
		},

		{
			Operations: []admissionregistrationv1.OperationType{"CREATE", "UPDATE", "DELETE"},
			Rule: admissionregistrationv1.Rule{
				APIGroups:   []string{""},
				APIVersions: []string{"v1"},
				Resources:   []string{"nodes"},
			},
		},
		{
			Operations: []admissionregistrationv1.OperationType{"CREATE", "UPDATE"},
			Rule: admissionregistrationv1.Rule{
				APIGroups:   []string{"storage.k8s.io"},
				APIVersions: []string{"v1"},
				Resources:   []string{"storageclasses"},
			},
		},
		{
			Operations: []admissionregistrationv1.OperationType{"UPDATE"},
			Rule: admissionregistrationv1.Rule{
				APIGroups:   []string{""},
				APIVersions: []string{"v1"},
				Resources:   []string{"persistentvolumeclaims"},
			},
		},
	}
}

func certificateMutationRule() admissionregistrationv1.RuleWithOperations {
	return admissionregistrationv1.RuleWithOperations{
		Operations: []admissionregistrationv1.OperationType{"CREATE", "UPDATE"},
		Rule: admissionregistrationv1.Rule{
			APIGroups: []string{"cert-manager.io"}, APIVersions: []string{"v1"}, Resources: []string{"certificates"},
		},
	}
}

func podMutationRule() admissionregistrationv1.RuleWithOperations {
	return admissionregistrationv1.RuleWithOperations{
		Operations: []admissionregistrationv1.OperationType{"CREATE", "UPDATE"},
		Rule: admissionregistrationv1.Rule{
			APIGroups:   []string{""},
			APIVersions: []string{"v1"},
			Resources:   []string{"pods"},
		},
	}
}

func getDefaultCrdOperations() []admissionregistrationv1.RuleWithOperations {
	return []admissionregistrationv1.RuleWithOperations{
		{
			Operations: []admissionregistrationv1.OperationType{"CREATE", "UPDATE"},
			Rule: admissionregistrationv1.Rule{
				APIGroups:   []string{"microapp.w7.cc", "w7panel.w7.com"},
				APIVersions: []string{"v1alpha1"},
				Resources:   []string{"microapps"},
			},
		},
		{
			Operations: []admissionregistrationv1.OperationType{"CREATE", "UPDATE"},
			Rule: admissionregistrationv1.Rule{
				APIGroups:   []string{"w7panel.w7.com"},
				APIVersions: []string{"v1alpha1"},
				Resources:   []string{"sites"},
			},
		},

		{
			Operations: []admissionregistrationv1.OperationType{"CREATE", "UPDATE", "DELETE"},
			Rule: admissionregistrationv1.Rule{
				APIGroups:   []string{"longhorn.io"},
				APIVersions: []string{"v1beta2"},
				Resources:   []string{"replicas"},
			},
		},
		{
			Operations: []admissionregistrationv1.OperationType{"CREATE", "UPDATE"},
			Rule: admissionregistrationv1.Rule{
				APIGroups:   []string{"longhorn.io"},
				APIVersions: []string{"v1beta2"},
				Resources:   []string{"nodes"},
			},
		},

		{
			Operations: []admissionregistrationv1.OperationType{"CREATE", "UPDATE", "DELETE"},
			Rule: admissionregistrationv1.Rule{
				APIGroups:   []string{"w7panel.com"},
				APIVersions: []string{"v1alpha1"},
				Resources:   []string{"apiclients"},
			},
		},
	}
}

func (w *WebHookMutate) CreateOrUpdate(caBound []byte, svcName string, namespace string, hookName string, rules []admissionregistrationv1.RuleWithOperations) error {
	return w.createOrUpdate(webhookTLSConfig{CABundle: caBound}, svcName, namespace, hookName, rules)
}

func (w *WebHookMutate) CreateOrUpdateWithCertManager(injectCAFrom string, svcName string, namespace string, hookName string, rules []admissionregistrationv1.RuleWithOperations) error {
	return w.createOrUpdate(webhookTLSConfig{InjectCAFrom: injectCAFrom}, svcName, namespace, hookName, rules)
}

func (w *WebHookMutate) createOrUpdatePanelRules(tls webhookTLSConfig, service, namespace string) error {
	if err := w.createOrUpdate(tls, service, namespace, getHookName(), getOperations()); err != nil {
		return err
	}
	if err := w.createOrUpdate(tls, service, namespace, getHookCrdName(), getCrdOperations()); err != nil {
		return err
	}
	return w.createOrUpdate(tls, service, namespace, getHookName()+"-jobs", appGroupMutationRules())
}

func (w *WebHookMutate) createOrUpdate(tlsConfig webhookTLSConfig, svcName string, namespace string, hookName string, rules []admissionregistrationv1.RuleWithOperations) error {
	webhookConfig := buildMutatingWebhookConfiguration(tlsConfig, svcName, namespace, hookName, rules)

	// 尝试获取现有的 webhook 配置
	existingConfig, err := w.sdk.ClientSet.AdmissionregistrationV1().MutatingWebhookConfigurations().Get(w.sdk.Ctx, hookName, metav1.GetOptions{})
	if err != nil {
		if errors.IsNotFound(err) {
			// 如果不存在，创建新的配置
			_, err := w.sdk.ClientSet.AdmissionregistrationV1().MutatingWebhookConfigurations().Create(w.sdk.Ctx, webhookConfig, metav1.CreateOptions{})
			return err
		}
		return err
	}

	// 如果已存在，更新配置
	// 保留现有的 ResourceVersion 以避免冲突
	webhookConfig.ObjectMeta.ResourceVersion = existingConfig.ObjectMeta.ResourceVersion
	preserveInjectedCABundle(webhookConfig, existingConfig)

	_, err = w.sdk.ClientSet.AdmissionregistrationV1().MutatingWebhookConfigurations().Update(w.sdk.Ctx, webhookConfig, metav1.UpdateOptions{})
	return err
}

func buildMutatingWebhookConfiguration(tlsConfig webhookTLSConfig, svcName string, namespace string, hookName string, rules []admissionregistrationv1.RuleWithOperations) *admissionregistrationv1.MutatingWebhookConfiguration {
	path := "/mutate"
	port := int32(9443)
	if tlsConfig.Port != 0 {
		port = tlsConfig.Port
	}
	sideEffects := admissionregistrationv1.SideEffectClassNoneOnDryRun
	policy := admissionregistrationv1.Ignore
	conditions := getMatchConditions()
	if hookName == getHookName()+"-jobs" {
		policy = admissionregistrationv1.Fail
		conditions = []admissionregistrationv1.MatchCondition{{
			Name: "grouped-batch-only",
			Expression: `request.resource.group == "w7panel.com" || request.kind.kind == "Scale" ||
				(request.operation == "CREATE" && request.kind.kind == "Pod" && has(object.metadata.ownerReferences) &&
					object.metadata.ownerReferences.exists(r, has(r.controller) && r.controller && r.kind == "DaemonSet") &&
					(!has(object.metadata.annotations) || !("w7panel.com/skip-appgroup-scheduling" in object.metadata.annotations) || object.metadata.annotations["w7panel.com/skip-appgroup-scheduling"] != "true")) ||
				(request.operation == "CREATE" && request.kind.kind == "Job" && has(object.metadata.ownerReferences) &&
					object.metadata.ownerReferences.exists(r, has(r.controller) && r.controller && r.kind == "CronJob")) ||
				(has(object.metadata.annotations) && "w7panel.com/group-name" in object.metadata.annotations) ||
				(request.operation == "UPDATE" && has(oldObject.metadata.annotations) && "w7panel.com/group-name" in oldObject.metadata.annotations) ||
				(request.kind.kind in ["Deployment", "StatefulSet", "DaemonSet", "Job", "CronJob"] &&
					[object, oldObject].exists(o, o != null && has(o.spec) &&
						(request.kind.kind == "CronJob" ? has(o.spec.jobTemplate) &&
							[o.spec.jobTemplate, o.spec.jobTemplate.spec.template].exists(t, has(t.metadata) && has(t.metadata.annotations) &&
								("w7panel.com/group-name" in t.metadata.annotations || "meta.helm.sh/release-name" in t.metadata.annotations))
						: has(o.spec.template) && has(o.spec.template.metadata) && has(o.spec.template.metadata.annotations) &&
							("w7panel.com/group-name" in o.spec.template.metadata.annotations || "meta.helm.sh/release-name" in o.spec.template.metadata.annotations)))) ||
				(request.kind.kind in ["Deployment", "StatefulSet", "DaemonSet", "Job", "CronJob", "Pod"] && (
					(has(object.metadata.annotations) && "meta.helm.sh/release-name" in object.metadata.annotations &&
						(!("w7panel.com/skip-appgroup-scheduling" in object.metadata.annotations) || object.metadata.annotations["w7panel.com/skip-appgroup-scheduling"] != "true")) ||
					(request.operation == "UPDATE" && has(oldObject.metadata.annotations) && "meta.helm.sh/release-name" in oldObject.metadata.annotations &&
						(!("w7panel.com/skip-appgroup-scheduling" in oldObject.metadata.annotations) || oldObject.metadata.annotations["w7panel.com/skip-appgroup-scheduling"] != "true"))
				))`,
		}}
		if tlsConfig.Port == agentWebhookPort {
			conditions = append(conditions, admissionregistrationv1.MatchCondition{
				Name: "allow-agent-bootstrap",
				Expression: fmt.Sprintf(`!(request.operation == "CREATE" && request.resource.group == "" && request.resource.resource == "pods" &&
					request.namespace == %q && request.userInfo.username in ["system:kube-controller-manager", "system:serviceaccount:kube-system:daemon-set-controller"] &&
					has(object.metadata.ownerReferences) && object.metadata.ownerReferences.exists(owner,
						owner.apiVersion == "apps/v1" && owner.kind == "DaemonSet" && owner.name == %q && has(owner.controller) && owner.controller))`, namespace, getAgentDaemonSetName()),
			})
		}
	}
	annotations := map[string]string{}
	if tlsConfig.InjectCAFrom != "" {
		annotations[certManagerInjectCAFromAnnotation] = tlsConfig.InjectCAFrom
	}

	// 创建 webhook 配置对象
	return &admissionregistrationv1.MutatingWebhookConfiguration{
		TypeMeta: metav1.TypeMeta{
			Kind:       "MutatingWebhookConfiguration",
			APIVersion: "admissionregistration.k8s.io/v1",
		},
		ObjectMeta: metav1.ObjectMeta{
			Name:        hookName,
			Annotations: annotations,
		},
		Webhooks: []admissionregistrationv1.MutatingWebhook{
			{
				Name: getSvcHost(namespace),
				// 添加命名空间选择器，处理所有命名空间
				NamespaceSelector: &metav1.LabelSelector{
					MatchExpressions: []metav1.LabelSelectorRequirement{
						{
							Key:      "kubernetes.io/metadata.name",
							Operator: metav1.LabelSelectorOpExists,
						},
					},
				},
				Rules: rules,
				ClientConfig: admissionregistrationv1.WebhookClientConfig{
					Service: &admissionregistrationv1.ServiceReference{
						Name:      svcName,
						Namespace: namespace,
						Path:      &path,
						Port:      &port,
					},
					CABundle: tlsConfig.CABundle,
				},
				AdmissionReviewVersions: []string{"v1"},
				SideEffects:             &sideEffects,
				FailurePolicy:           &policy,
				MatchConditions:         conditions,
			},
		},
	}
}

func preserveInjectedCABundle(next, existing *admissionregistrationv1.MutatingWebhookConfiguration) {
	if next.Annotations[certManagerInjectCAFromAnnotation] == "" {
		return
	}
	existingBundles := map[string][]byte{}
	for _, webhook := range existing.Webhooks {
		if len(webhook.ClientConfig.CABundle) > 0 {
			existingBundles[webhook.Name] = webhook.ClientConfig.CABundle
		}
	}
	for i := range next.Webhooks {
		if len(next.Webhooks[i].ClientConfig.CABundle) == 0 {
			next.Webhooks[i].ClientConfig.CABundle = existingBundles[next.Webhooks[i].Name]
		}
	}
}
