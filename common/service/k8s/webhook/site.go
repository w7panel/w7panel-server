package webhook

import (
	"context"
	"log/slog"
	"net/http"

	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	sigclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"
)

func (m *ResourceMutator) handleSite(ctx context.Context, req admission.Request) admission.Response {
	if req.Kind.Group != "w7panel.w7.com" {
		return admission.Allowed("")
	}
	if req.DryRun != nil && *req.DryRun {
		return admission.Allowed("legacy site dry-run skipped")
	}

	item := &unstructured.Unstructured{}
	if err := item.UnmarshalJSON(req.Object.Raw); err != nil {
		return admission.Errored(http.StatusBadRequest, err)
	}

	item.SetAPIVersion("w7panel.com/v1alpha1")
	item.SetKind("Site")
	item.SetNamespace("")
	item.SetUID("")
	item.SetResourceVersion("")
	item.SetGeneration(0)
	item.SetCreationTimestamp(metav1.Time{})
	item.SetManagedFields(nil)
	item.SetOwnerReferences(nil)
	unstructured.RemoveNestedField(item.Object, "status")

	current := &unstructured.Unstructured{}
	current.SetAPIVersion(item.GetAPIVersion())
	current.SetKind(item.GetKind())
	if err := m.client.Get(ctx, types.NamespacedName{Name: item.GetName()}, current); err == nil {
		return admission.Allowed("current site already exists")
	} else if !k8serrors.IsNotFound(err) {
		return admission.Errored(http.StatusInternalServerError, err)
	}

	annotations := item.GetAnnotations()
	if annotations != nil {
		delete(annotations, "kubectl.kubernetes.io/last-applied-configuration")
		item.SetAnnotations(annotations)
	}

	if err := m.client.Patch(ctx, item, sigclient.Apply, sigclient.FieldOwner("w7panel-webhook"), sigclient.ForceOwnership); err != nil {
		slog.Error("mirror legacy site to w7panel group failed", "name", item.GetName(), "error", err)
		return admission.Allowed("legacy site mirror failed")
	}

	return admission.Allowed("legacy site mirrored to w7panel group")
}
