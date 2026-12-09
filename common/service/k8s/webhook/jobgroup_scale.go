package webhook

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"

	jobgroupsvc "github.com/w7panel/w7panel/common/service/k8s/jobgroup"
	api "github.com/w7panel/w7panel/k8s/pkg/apis/appgroup/v1alpha1"
	appsv1 "k8s.io/api/apps/v1"
	autoscalingv1 "k8s.io/api/autoscaling/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"
)

func (m *ResourceMutator) handleJobGroupScale(ctx context.Context, req admission.Request) admission.Response {
	scale := &autoscalingv1.Scale{}
	if err := m.decoder.Decode(req, scale); err != nil {
		return admission.Errored(http.StatusBadRequest, err)
	}
	var workload client.Object
	switch req.Resource.Resource {
	case "deployments":
		workload = &appsv1.Deployment{}
	case "statefulsets":
		workload = &appsv1.StatefulSet{}
	default:
		return admission.Allowed("unmanaged scale")
	}
	if err := m.client.Get(ctx, types.NamespacedName{Namespace: req.Namespace, Name: req.Name}, workload); err != nil {
		return admission.Errored(http.StatusInternalServerError, err)
	}
	name := workload.GetAnnotations()[api.Annotation]
	if name == "" {
		return admission.Allowed("ungrouped scale")
	}
	group, err := m.jobGroup(ctx, req.Namespace, name)
	if err != nil {
		return admission.Denied("JobGroup not found")
	}
	if req.DryRun == nil || !*req.DryRun {
		base := workload.DeepCopyObject().(client.Object)
		annotations := workload.GetAnnotations()
		if annotations == nil {
			annotations = map[string]string{}
		}
		annotations[desiredReplicasAnnotation] = strconv.FormatInt(int64(scale.Spec.Replicas), 10)
		workload.SetAnnotations(annotations)
		if err := m.client.Patch(ctx, workload, client.MergeFrom(base)); err != nil {
			return admission.Errored(http.StatusInternalServerError, err)
		}
	}
	if jobgroupsvc.QueueingEnabled(group) {
		kind := "Deployment"
		if req.Resource.Resource == "statefulsets" {
			kind = "StatefulSet"
		}
		scale.Spec.Replicas = 0
		for _, item := range group.Status.Scheduling.Items {
			if item.Kind == kind && item.Name == req.Name && item.UID == string(workload.GetUID()) {
				scale.Spec.Replicas = item.AdmittedReplicas
				break
			}
		}
	}
	data, err := json.Marshal(scale)
	if err != nil {
		return admission.Errored(http.StatusInternalServerError, err)
	}
	return admission.PatchResponseFromRaw(req.Object.Raw, data)
}
