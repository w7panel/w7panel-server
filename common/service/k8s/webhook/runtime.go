package webhook

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strings"

	"github.com/w7panel/w7panel/common/service/k8s"
	ar "k8s.io/api/admissionregistration/v1"
	v1 "k8s.io/api/core/v1"
	rbac "k8s.io/api/rbac/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"
)

const RuntimePath = "/validate-runtime"

type RuntimeValidator struct{ Reader client.Reader }

func (v RuntimeValidator) Handle(ctx context.Context, req admission.Request) admission.Response {
	// A Helm rollback can replay the old manifest without the install renderer.
	if req.Kind.Kind == "ClusterRoleBinding" {
		var binding rbac.ClusterRoleBinding
		if err := json.Unmarshal(req.Object.Raw, &binding); err != nil {
			return admission.Errored(http.StatusBadRequest, err)
		}
		ns := binding.Annotations["meta.helm.sh/release-namespace"]
		if ns == "" || binding.Annotations["meta.helm.sh/release-name"] != binding.Name || binding.RoleRef.Name != binding.Name {
			return admission.Allowed("")
		}
		// Very old templates hardcoded the subject namespace, so use Helm ownership.
		var accounts v1.ServiceAccountList
		if err := v.Reader.List(ctx, &accounts, client.InNamespace(ns), client.MatchingLabels{k8s.RestrictResourcesLabel: "true"}); err != nil {
			return admission.Errored(http.StatusInternalServerError, err)
		}
		for _, sa := range accounts.Items {
			if sa.Annotations["meta.helm.sh/release-name"] == binding.Name {
				return admission.Denied("禁止恢复应用旧版集群权限绑定")
			}
		}
		return admission.Allowed("")
	}
	if req.Kind.Kind == "ServiceAccount" {
		var old, next v1.ServiceAccount
		if json.Unmarshal(req.OldObject.Raw, &old) != nil || json.Unmarshal(req.Object.Raw, &next) != nil {
			return admission.Denied("无法读取运行账号")
		}
		if old.Labels[k8s.RestrictResourcesLabel] == "true" && (next.Labels[k8s.RestrictResourcesLabel] != "true" || next.Annotations["w7.cc/menu-name"] == "k3k.permission.founder") {
			return admission.Denied("禁止恢复旧版应用运行账号权限")
		}
		return admission.Allowed("")
	}
	ns, name, ok := strings.Cut(strings.TrimPrefix(req.UserInfo.Username, "system:serviceaccount:"), ":")
	if !strings.HasPrefix(req.UserInfo.Username, "system:serviceaccount:") || !ok {
		return admission.Allowed("")
	}
	var account v1.ServiceAccount
	if err := v.Reader.Get(ctx, client.ObjectKey{Namespace: ns, Name: name}, &account); err != nil {
		return admission.Errored(http.StatusInternalServerError, fmt.Errorf("读取应用运行账号失败: %w", err))
	}
	if account.Labels[k8s.RestrictResourcesLabel] != "true" {
		return admission.Allowed("")
	}
	if ns != req.Namespace {
		return admission.Denied("应用运行账号仅能修改所属命名空间的资源")
	}
	if req.SubResource != "" {
		return admission.Denied("应用运行账号不能调整副本或 Pod 资源")
	}
	old, err := runtimeSpec(req.OldObject.Raw, req.Kind.Kind)
	if err != nil {
		return admission.Errored(http.StatusBadRequest, err)
	}
	next, err := runtimeSpec(req.Object.Raw, req.Kind.Kind)
	if err != nil {
		return admission.Errored(http.StatusBadRequest, err)
	}
	if old.Account != name {
		return admission.Denied("应用运行账号不能修改使用其他账号的工作负载")
	}
	if !equality.Semantic.DeepEqual(old, next) {
		return admission.Denied("应用运行账号不能修改 CPU、内存、GPU、带宽或工作负载运行身份，请通过资源管理服务调整")
	}
	return admission.Allowed("")
}

type runtimeFields struct {
	Account                      string
	Resources                    *v1.ResourceRequirements
	Containers, Init             map[string]v1.ResourceRequirements
	Bandwidth, TemplateBandwidth map[string]string
}

func bandwidth(a map[string]string) map[string]string {
	out := map[string]string{}
	for _, k := range []string{"kubernetes.io/ingress-bandwidth", "kubernetes.io/egress-bandwidth", "w7.cc/bandwidth"} {
		if val, ok := a[k]; ok {
			out[k] = val
		}
	}
	return out
}

// Compare by container name, using Kubernetes quantity equality (1 == 1000m).
func runtimeSpec(raw []byte, kind string) (runtimeFields, error) {
	var obj struct {
		Metadata metav1.ObjectMeta `json:"metadata"`
		Spec     json.RawMessage   `json:"spec"`
	}
	var out runtimeFields
	if err := json.Unmarshal(raw, &obj); err != nil {
		return out, err
	}
	out.Bandwidth = bandwidth(obj.Metadata.Annotations)
	var pod v1.PodSpec
	if kind == "Pod" {
		if err := json.Unmarshal(obj.Spec, &pod); err != nil {
			return out, err
		}
	} else {
		var workload struct {
			Template v1.PodTemplateSpec `json:"template"`
		}
		if err := json.Unmarshal(obj.Spec, &workload); err != nil {
			return out, err
		}
		out.TemplateBandwidth = bandwidth(workload.Template.Annotations)
		pod = workload.Template.Spec
	}
	if len(pod.Containers) == 0 {
		return out, fmt.Errorf("缺少 Pod 容器配置")
	}
	out.Account = pod.ServiceAccountName
	if pod.Resources != nil {
		filtered := protectedResources(*pod.Resources)
		if len(filtered.Limits)+len(filtered.Requests) > 0 {
			out.Resources = &filtered
		}
	}
	collect := func(containers []v1.Container) map[string]v1.ResourceRequirements {
		items := map[string]v1.ResourceRequirements{}
		for _, c := range containers {
			items[c.Name] = protectedResources(c.Resources)
		}
		return items
	}
	out.Containers = collect(pod.Containers)
	out.Init = collect(pod.InitContainers)
	return out, nil
}

func protectedResources(in v1.ResourceRequirements) v1.ResourceRequirements {
	filter := func(list v1.ResourceList) v1.ResourceList {
		result := v1.ResourceList{}
		for k, q := range list {
			key := strings.ToLower(string(k))
			if k == v1.ResourceCPU || k == v1.ResourceMemory || strings.Contains(key, "gpu") || strings.HasPrefix(key, "nvidia.com/mig-") {
				result[k] = q
			}
		}
		return result
	}
	return v1.ResourceRequirements{Requests: filter(in.Requests), Limits: filter(in.Limits), Claims: in.Claims}
}

// Keep the panel's own rollout independent of its admission endpoint. Match
// trusted identities and exact targets, never a label supplied by an application.
func panelRecoveryCondition(namespace, deployment, account string) string {
	controller := "system:serviceaccount:kube-system:deployment-controller"
	panel := "system:serviceaccount:" + namespace + ":" + account
	return fmt.Sprintf(`!(request.namespace == %q && request.resource.group == "apps" && (
      (request.resource.resource == "deployments" && request.name == %q &&
        request.userInfo.username in [%q, %q]) ||
      (request.resource.resource == "replicasets" && request.userInfo.username == %q &&
        has(oldObject.metadata.ownerReferences) && oldObject.metadata.ownerReferences.exists(o,
          o.kind == "Deployment" && o.name == %q && has(o.controller) && o.controller))
    ))`, namespace, deployment, panel, controller, controller, deployment)
}

func runtimeConfig(tls webhookTLSConfig, namespace string) *ar.ValidatingWebhookConfiguration {
	rule := func(group string, resources ...string) ar.RuleWithOperations {
		return ar.RuleWithOperations{Operations: []ar.OperationType{ar.Update}, Rule: ar.Rule{APIGroups: []string{group}, APIVersions: []string{"v1"}, Resources: resources}}
	}
	annotations := map[string]string{}
	if tls.InjectCAFrom != "" {
		annotations[certManagerInjectCAFromAnnotation] = tls.InjectCAFrom
	}
	binding := rule(rbac.GroupName, "clusterrolebindings")
	binding.Operations = []ar.OperationType{ar.Create, ar.Update}
	cfg := &ar.ValidatingWebhookConfiguration{
		ObjectMeta: metav1.ObjectMeta{Name: getHookName() + "-runtime", Annotations: annotations},
		Webhooks: []ar.ValidatingWebhook{{
			Name:                    "runtime." + getSvcHost(namespace),
			ClientConfig:            ar.WebhookClientConfig{Service: &ar.ServiceReference{Namespace: namespace, Name: svcName, Port: ptr.To(int32(9443)), Path: ptr.To(RuntimePath)}, CABundle: tls.CABundle},
			AdmissionReviewVersions: []string{"v1"}, FailurePolicy: ptr.To(ar.Fail), SideEffects: ptr.To(ar.SideEffectClassNone), TimeoutSeconds: ptr.To(int32(5)),
			MatchConditions: []ar.MatchCondition{{Name: "runtime-scope", Expression: `
 request.resource.resource == 'clusterrolebindings'
 ? has(object.metadata.labels) && ('w7panel.com/identifie' in object.metadata.labels || 'w7.cc/identifie' in object.metadata.labels)
 : request.resource.resource == 'serviceaccounts'
   ? has(oldObject.metadata.labels) && 'w7panel.com/restrict-resources' in oldObject.metadata.labels && oldObject.metadata.labels['w7panel.com/restrict-resources'] == 'true'
   : request.userInfo.username.startsWith('system:serviceaccount:')`}},
			Rules: []ar.RuleWithOperations{binding, rule("", "pods", "pods/resize", "serviceaccounts"), rule("apps", "deployments", "statefulsets", "daemonsets", "replicasets", "deployments/scale", "statefulsets/scale", "replicasets/scale")},
		}},
	}
	deployment, account := os.Getenv("DEPLOYMENT_NAME"), os.Getenv("SERVICE_ACCOUNT_NAME")
	if deployment != "" && account != "" && account != "default" && namespace != "" {
		hook := &cfg.Webhooks[0]
		hook.MatchConditions = append(hook.MatchConditions, ar.MatchCondition{Name: "panel-recovery", Expression: panelRecoveryCondition(namespace, deployment, account)})
	}
	return cfg
}
