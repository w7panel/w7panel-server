package webhook

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"

	"github.com/w7panel/w7panel/common/service/k8s"
	"github.com/w7panel/w7panel/common/service/k8s/appgroup"
	appv1 "github.com/w7panel/w7panel/k8s/pkg/apis/appgroup/v1alpha1"
	microapp "github.com/w7panel/w7panel/k8s/pkg/apis/microapp/v1alpha1"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	sigclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"
)

// not use in webhook
func (m *ResourceMutator) handleMicroApp(ctx context.Context, req admission.Request) admission.Response {
	// slog.Info("处理 MicroApp admission 请求")
	if req.Kind.Group == "microapp.w7.cc" || req.Kind.Group == "w7panel.w7.com" {
		return m.handleLegacyMicroApp(ctx, req)
	}

	modified := false
	microApp := &microapp.MicroApp{}
	if err := (m.decoder).Decode(req, microApp); err != nil {
		return admission.Errored(http.StatusBadRequest, err)
	}
	modified = SetControllerReference(microApp, m.client)

	if !modified {
		return admission.Allowed("")
	}
	md, err := json.Marshal(microApp)
	if err != nil {
		return admission.Errored(http.StatusInternalServerError, err)
	}

	return admission.PatchResponseFromRaw(req.Object.Raw, md)
}

func (m *ResourceMutator) handleLegacyMicroApp(ctx context.Context, req admission.Request) admission.Response {
	if req.DryRun != nil && *req.DryRun {
		return admission.Allowed("legacy microapp dry-run skipped")
	}

	item := &unstructured.Unstructured{}
	if err := item.UnmarshalJSON(req.Object.Raw); err != nil {
		return admission.Errored(http.StatusBadRequest, err)
	}

	item.SetAPIVersion("w7panel.com/v1alpha1")
	item.SetKind("MicroApp")
	if item.GetNamespace() == "" {
		item.SetNamespace(req.Namespace)
	}
	item.SetUID("")
	item.SetResourceVersion("")
	item.SetGeneration(0)
	item.SetCreationTimestamp(metav1.Time{})
	item.SetManagedFields(nil)
	item.SetOwnerReferences(nil)
	current := &unstructured.Unstructured{}
	current.SetAPIVersion(item.GetAPIVersion())
	current.SetKind(item.GetKind())
	if err := m.client.Get(ctx, types.NamespacedName{Namespace: item.GetNamespace(), Name: item.GetName()}, current); err == nil {
		return admission.Allowed("current microapp already exists")
	} else if !k8serrors.IsNotFound(err) {
		return admission.Errored(http.StatusInternalServerError, err)
	}

	if groupName := item.GetLabels()[appv1.GroupNameKey]; groupName != "" {
		if group, err := appgroup.GetAppgroup(groupName, item.GetNamespace(), m.client); err == nil {
			if err := controllerutil.SetControllerReference(group.ClusterCopy(), item, k8s.GetScheme()); err != nil {
				slog.Error("set mirrored microapp controller reference failed", "namespace", item.GetNamespace(), "name", item.GetName(), "error", err)
			}
		}
	}

	annotations := item.GetAnnotations()
	if annotations != nil {
		delete(annotations, "kubectl.kubernetes.io/last-applied-configuration")
		item.SetAnnotations(annotations)
	}

	if err := m.client.Patch(ctx, item, sigclient.Apply, sigclient.FieldOwner("w7panel-webhook"), sigclient.ForceOwnership); err != nil {
		slog.Error("mirror legacy microapp to w7panel group failed", "namespace", item.GetNamespace(), "name", item.GetName(), "error", err)
		return admission.Allowed("legacy microapp mirror failed")
	}

	return admission.Allowed("legacy microapp mirrored to w7panel group")
}

func SetControllerReference(item *microapp.MicroApp, client sigclient.Client) bool {
	if controllerutil.HasControllerReference(item) {
		return false
	}
	groupName := item.Labels[appv1.GroupNameKey]
	if groupName == "" {
		return false
	}
	group, err := appgroup.GetAppgroup(groupName, item.Namespace, client)
	if err != nil {
		return false
	}
	if err := controllerutil.SetControllerReference(group.ClusterCopy(), item, k8s.GetScheme()); err != nil {
		slog.Error("SetControllerReference error", "error", err)
		return false
	}
	return true
}
