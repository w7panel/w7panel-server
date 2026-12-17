package webhook

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"

	"github.com/w7panel/w7panel/common/service/k8s/appgroup"
	api "github.com/w7panel/w7panel/k8s/pkg/apis/appgroup/v1alpha1"
	appsv1 "k8s.io/api/apps/v1"
	autoscalingv1 "k8s.io/api/autoscaling/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"
)

func (m *ResourceMutator) handleGroupedScale(ctx context.Context, req admission.Request) admission.Response {
	scale := &autoscalingv1.Scale{}
	if err := m.decoder.Decode(req, scale); err != nil {
		return admission.Errored(http.StatusBadRequest, err)
	}
	var workload client.Object
	var replicas **int32
	switch req.Resource.Resource {
	case "deployments":
		deploy := &appsv1.Deployment{}
		workload, replicas = deploy, &deploy.Spec.Replicas
	case "statefulsets":
		stateful := &appsv1.StatefulSet{}
		workload, replicas = stateful, &stateful.Spec.Replicas
	default:
		return admission.Allowed("unmanaged scale")
	}
	if err := m.client.Get(ctx, types.NamespacedName{Namespace: req.Namespace, Name: req.Name}, workload); err != nil {
		return admission.Errored(http.StatusInternalServerError, err)
	}
	name := workload.GetAnnotations()[api.GroupNameKey]
	if name == "" {
		return admission.Allowed("ungrouped scale")
	}
	group, err := m.appGroup(ctx, req.Namespace, name)
	if err != nil {
		return admission.Denied("AppGroup not found")
	}
	if !appgroup.SchedulesAppWorkloads(group) {
		return admission.Allowed("installation without scheduling")
	}
	if req.DryRun == nil || !*req.DryRun {
		base := workload.DeepCopyObject().(client.Object)
		annotations := workload.GetAnnotations()
		annotations[desiredReplicasAnnotation] = strconv.FormatInt(int64(scale.Spec.Replicas), 10)
		workload.SetAnnotations(annotations)
		if err := m.client.Patch(ctx, workload, client.MergeFrom(base)); err != nil {
			return admission.Errored(http.StatusInternalServerError, err)
		}
	}
	if appgroup.QueueingEnabled(group) {
		// Record the new target without applying a pending decision from an
		// earlier reconciliation. The controller updates the parent directly.
		scale.Spec.Replicas = ptr.Deref(*replicas, 1)
	}
	data, err := json.Marshal(scale)
	if err != nil {
		return admission.Errored(http.StatusInternalServerError, err)
	}
	return admission.PatchResponseFromRaw(req.Object.Raw, data)
}
