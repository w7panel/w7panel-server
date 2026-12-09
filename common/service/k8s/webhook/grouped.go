package webhook

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"

	jobgroupsvc "github.com/w7panel/w7panel/common/service/k8s/jobgroup"
	api "github.com/w7panel/w7panel/k8s/pkg/apis/appgroup/v1alpha1"
	jobgroupapi "github.com/w7panel/w7panel/k8s/pkg/apis/jobgroup/v1alpha1"
	admissionv1 "k8s.io/api/admission/v1"
	appsv1 "k8s.io/api/apps/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"
)

const desiredReplicasAnnotation = "w7panel.com/desired-replicas"
const desiredSuspendAnnotation = "w7panel.com/desired-suspend"

func (m *ResourceMutator) groupedAssociation(ctx context.Context, req admission.Request) (*api.AppGroup, *admission.Response) {
	if req.Operation != admissionv1.Create && req.Operation != admissionv1.Update {
		return nil, nil
	}
	current := &metav1.PartialObjectMetadata{}
	if err := json.Unmarshal(req.Object.Raw, current); err != nil {
		response := admission.Errored(http.StatusBadRequest, err)
		return nil, &response
	}
	name := current.Annotations[api.Annotation]
	oldName := ""
	if req.Operation == admissionv1.Update {
		old := &metav1.PartialObjectMetadata{}
		if err := json.Unmarshal(req.OldObject.Raw, old); err != nil {
			response := admission.Errored(http.StatusBadRequest, err)
			return nil, &response
		}
		oldName = old.Annotations[api.Annotation]
		if oldName != "" && oldName != name {
			response := admission.Denied("JobGroup cannot be changed on an existing resource")
			return nil, &response
		}
	}
	if name == "" {
		return nil, nil
	}
	group, err := m.jobGroup(ctx, req.Namespace, name)
	if err != nil {
		if oldName == name && req.Operation == admissionv1.Update {
			return nil, nil
		}
		response := admission.Denied("JobGroup not found or deleting")
		return nil, &response
	}
	if group.DeletionTimestamp != nil {
		if oldName == name && req.Operation == admissionv1.Update {
			return nil, nil
		}
		response := admission.Denied("JobGroup is deleting")
		return nil, &response
	}
	return group, nil
}

func (m *ResourceMutator) handleGroupedApp(ctx context.Context, req admission.Request, group *api.AppGroup) admission.Response {
	if group.Status.Scheduling == nil {
		group.Status.Scheduling = &jobgroupapi.JobGroupStatus{}
	}
	var template *appsv1.Deployment
	var stateful *appsv1.StatefulSet
	var daemon *appsv1.DaemonSet
	var spec *appsv1.DeploymentSpec
	switch req.Kind.Kind {
	case "Deployment":
		template = &appsv1.Deployment{}
		if err := m.decoder.Decode(req, template); err != nil {
			return admission.Errored(http.StatusBadRequest, err)
		}
		spec = &template.Spec
	case "StatefulSet":
		stateful = &appsv1.StatefulSet{}
		if err := m.decoder.Decode(req, stateful); err != nil {
			return admission.Errored(http.StatusBadRequest, err)
		}
	case "DaemonSet":
		daemon = &appsv1.DaemonSet{}
		if err := m.decoder.Decode(req, daemon); err != nil {
			return admission.Errored(http.StatusBadRequest, err)
		}
	}
	if daemon != nil {
		if err := jobgroupsvc.ValidateTemplate(group, daemon.Spec.Template); err != nil && jobgroupsvc.QueueingEnabled(group) {
			return admission.Denied(err.Error())
		}
		injectJobGroup(&daemon.Spec.Template, group)
		ResetImage(daemon.Namespace, daemon.Name, "DaemonSet", daemon.Annotations)
		data, err := json.Marshal(daemon)
		if err != nil {
			return admission.Errored(http.StatusInternalServerError, err)
		}
		return admission.PatchResponseFromRaw(req.Object.Raw, data)
	}
	var replicas **int32
	var annotations *map[string]string
	if spec != nil {
		if err := jobgroupsvc.ValidateTemplate(group, spec.Template); err != nil && jobgroupsvc.QueueingEnabled(group) {
			return admission.Denied(err.Error())
		}
		injectJobGroup(&spec.Template, group)
		replicas = &spec.Replicas
		annotations = &template.Annotations
		ResetImage(template.Namespace, template.Name, "Deployment", template.Annotations)
	} else {
		if err := jobgroupsvc.ValidateTemplate(group, stateful.Spec.Template); err != nil && jobgroupsvc.QueueingEnabled(group) {
			return admission.Denied(err.Error())
		}
		injectJobGroup(&stateful.Spec.Template, group)
		replicas = &stateful.Spec.Replicas
		annotations = &stateful.Annotations
		ResetImage(stateful.Namespace, stateful.Name, "StatefulSet", stateful.Annotations)
	}
	desired := int32(1)
	if *replicas != nil {
		desired = **replicas
	}
	if raw := (*annotations)[desiredReplicasAnnotation]; raw != "" {
		value, err := strconv.ParseInt(raw, 10, 32)
		if err != nil || value < 0 {
			return admission.Denied("invalid desired replicas")
		}
		if req.Operation == admissionv1.Create {
			desired = int32(value)
		} else {
			var old struct {
				Spec struct {
					Replicas *int32 `json:"replicas"`
				} `json:"spec"`
			}
			if err := json.Unmarshal(req.OldObject.Raw, &old); err != nil {
				return admission.Errored(http.StatusBadRequest, err)
			}
			if old.Spec.Replicas != nil && *replicas != nil && *old.Spec.Replicas == **replicas {
				desired = int32(value)
			}
		}
	}
	current := int32(0)
	name, uid := "", types.UID("")
	if template != nil {
		name, uid = template.Name, template.UID
	} else {
		name, uid = stateful.Name, stateful.UID
	}
	for _, item := range group.Status.Scheduling.Items {
		if item.Kind == req.Kind.Kind && item.Name == name && item.UID == string(uid) {
			current = item.AdmittedReplicas
			break
		}
	}
	if req.Operation == admissionv1.Update {
		if desired == current {
			// shortcut: an unchanged admitted value cannot signal cancellation of a queued expansion; use the scale subresource or desired-replicas annotation until intent has a separate API.
		} else {
			if *annotations == nil {
				*annotations = map[string]string{}
			}
			(*annotations)[desiredReplicasAnnotation] = strconv.FormatInt(int64(desired), 10)
		}
	} else {
		if *annotations == nil {
			*annotations = map[string]string{}
		}
		(*annotations)[desiredReplicasAnnotation] = strconv.FormatInt(int64(desired), 10)
	}
	if jobgroupsvc.QueueingEnabled(group) {
		*replicas = &current
	}
	var data []byte
	var err error
	if template != nil {
		data, err = json.Marshal(template)
	} else {
		data, err = json.Marshal(stateful)
	}
	if err != nil {
		return admission.Errored(http.StatusInternalServerError, err)
	}
	return admission.PatchResponseFromRaw(req.Object.Raw, data)
}
