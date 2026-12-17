package webhook

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"

	"github.com/w7panel/w7panel/common/service/k8s/appgroup"
	api "github.com/w7panel/w7panel/k8s/pkg/apis/appgroup/v1alpha1"
	admissionv1 "k8s.io/api/admission/v1"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/utils/ptr"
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
	name := current.Annotations[api.GroupNameKey]
	oldName := ""
	if req.Operation == admissionv1.Update {
		old := &metav1.PartialObjectMetadata{}
		if err := json.Unmarshal(req.OldObject.Raw, old); err != nil {
			response := admission.Errored(http.StatusBadRequest, err)
			return nil, &response
		}
		oldName = old.Annotations[api.GroupNameKey]
		if oldName != "" && oldName != name {
			response := admission.Denied("AppGroup cannot be changed on an existing resource")
			return nil, &response
		}
	}
	if name == "" {
		return nil, nil
	}
	group, err := m.bindingGroup(ctx, req.Namespace, name, oldName == "")
	if err != nil {
		if oldName == name && req.Operation == admissionv1.Update {
			return nil, nil
		}
		response := admission.Denied("AppGroup not found or deleting")
		return nil, &response
	}
	if group.DeletionTimestamp != nil {
		if oldName == name && req.Operation == admissionv1.Update {
			return nil, nil
		}
		response := admission.Denied("AppGroup is deleting")
		return nil, &response
	}
	if !appgroup.SchedulesAppWorkloads(group) {
		// 普通安装只声明归属，不改副本数或 Pod 模板。
		return nil, nil
	}
	return group, nil
}

func (m *ResourceMutator) handleGroupedApp(ctx context.Context, req admission.Request, group *api.AppGroup) admission.Response {
	var object runtime.Object
	var meta *metav1.ObjectMeta
	var template *corev1.PodTemplateSpec
	var replicas **int32
	switch req.Kind.Kind {
	case "Deployment":
		deploy := &appsv1.Deployment{}
		object, meta, template, replicas = deploy, &deploy.ObjectMeta, &deploy.Spec.Template, &deploy.Spec.Replicas
	case "StatefulSet":
		stateful := &appsv1.StatefulSet{}
		object, meta, template, replicas = stateful, &stateful.ObjectMeta, &stateful.Spec.Template, &stateful.Spec.Replicas
	case "DaemonSet":
		daemon := &appsv1.DaemonSet{}
		object, meta, template = daemon, &daemon.ObjectMeta, &daemon.Spec.Template
	default:
		return admission.Allowed("no managed replicas")
	}
	if err := m.decoder.Decode(req, object); err != nil {
		return admission.Errored(http.StatusBadRequest, err)
	}

	var old struct {
		Metadata metav1.ObjectMeta `json:"metadata"`
		Spec     struct {
			Replicas *int32                 `json:"replicas"`
			Template corev1.PodTemplateSpec `json:"template"`
		} `json:"spec"`
	}
	updating := req.Operation == admissionv1.Update
	if updating {
		if err := json.Unmarshal(req.OldObject.Raw, &old); err != nil {
			return admission.Errored(http.StatusBadRequest, err)
		}
	}
	queued := appgroup.QueueingEnabled(group)
	binding := !updating || old.Metadata.Annotations[api.GroupNameKey] != group.Name
	templateChanged := updating && !equality.Semantic.DeepEqual(old.Spec.Template, *template)
	recordTarget := binding
	validate := binding
	if replicas != nil {
		previous := ptr.Deref(old.Spec.Replicas, 1)
		desired := ptr.Deref(*replicas, 1)
		scaling := updating && previous != desired
		raw := meta.Annotations[desiredReplicasAnnotation]
		if raw != "" && (binding || raw != old.Metadata.Annotations[desiredReplicasAnnotation]) {
			value, err := strconv.ParseInt(raw, 10, 32)
			if err != nil || value < 0 {
				return admission.Denied("invalid desired replicas")
			}
			if !scaling {
				desired = int32(value)
			}
		}
		validate = validate || desired > previous
		// An upgrade may first bind a running release. Only new replicas need admission.
		if !updating {
			previous = 0
		} else if !binding && scaling {
			// The controller applies the admitted count. A different request
			// changes only the target until it has been scheduled.
			item := schedulingItem(group, req.Kind.Kind, meta.Name, meta.UID)
			recordTarget = item == nil || desired != item.AdmittedReplicas
		}
		if recordTarget {
			meta.Annotations[desiredReplicasAnnotation] = strconv.FormatInt(int64(desired), 10)
			if queued {
				*replicas = &previous
			}
		}
	}
	if queued && (validate || (templateChanged && appgroup.TemplateNeedsValidation(group, old.Spec.Template, *template))) {
		if err := appgroup.ValidateTemplate(group, *template); err != nil {
			return admission.Denied(err.Error())
		}
	}
	applyTemplate := binding || templateChanged
	if applyTemplate {
		injectAppGroup(template, group)
	}
	if applyTemplate || old.Metadata.Annotations["w7.cc/image-to-sha256"] != meta.Annotations["w7.cc/image-to-sha256"] {
		ResetImage(meta.Namespace, meta.Name, req.Kind.Kind, meta.Annotations)
	}
	if !applyTemplate && !recordTarget {
		return admission.Allowed("no workload patch needed")
	}
	data, err := json.Marshal(object)
	if err != nil {
		return admission.Errored(http.StatusInternalServerError, err)
	}
	return admission.PatchResponseFromRaw(req.Object.Raw, data)
}
