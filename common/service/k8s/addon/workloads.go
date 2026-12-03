package addon

import (
	"context"
	"fmt"
	"strconv"

	appgroupv1 "github.com/w7panel/w7panel/k8s/pkg/apis/appgroup/v1alpha1"
	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const savedReplicas = "addon.w7panel.com/replicas-before-disable"

// SetDisabled scales replica-based workloads and removes other Pod-producing
// workloads. The installation controller recreates removed workloads on resume.
func SetDisabled(ctx context.Context, c client.Client, group *appgroupv1.AppGroup, disabled bool) error {
	for _, item := range group.Status.DeployItems {
		for _, resource := range item.ResourceList {
			if !resource.IsWorkLoad() {
				continue
			}
			key := types.NamespacedName{Namespace: resource.Namespace, Name: resource.Name}
			var obj client.Object
			switch resource.Kind {
			case "Deployment":
				obj = &appsv1.Deployment{}
			case "StatefulSet":
				obj = &appsv1.StatefulSet{}
			case "DaemonSet":
				obj = &appsv1.DaemonSet{}
			case "Job":
				obj = &batchv1.Job{}
			case "CronJob":
				obj = &batchv1.CronJob{}
			}
			if obj == nil {
				return fmt.Errorf("unsupported workload kind %q", resource.Kind)
			}
			if !disabled && resource.Kind != "Deployment" && resource.Kind != "StatefulSet" {
				continue
			}
			if err := c.Get(ctx, key, obj); err != nil {
				if apierrors.IsNotFound(err) {
					continue
				}
				return err
			}
			if resource.Kind != "Deployment" && resource.Kind != "StatefulSet" {
				if err := c.Delete(ctx, obj); err != nil && !apierrors.IsNotFound(err) {
					return err
				}
				continue
			}
			base := obj.DeepCopyObject().(client.Object)
			annotations := obj.GetAnnotations()
			if annotations == nil {
				annotations = map[string]string{}
			}
			var replicas **int32
			switch workload := obj.(type) {
			case *appsv1.Deployment:
				replicas = &workload.Spec.Replicas
			case *appsv1.StatefulSet:
				replicas = &workload.Spec.Replicas
			}
			if disabled {
				if _, saved := annotations[savedReplicas]; saved {
					continue
				}
				original := int32(1)
				if *replicas != nil {
					original = **replicas
				}
				annotations[savedReplicas] = strconv.FormatInt(int64(original), 10)
				zero := int32(0)
				*replicas = &zero
			} else {
				value, saved := annotations[savedReplicas]
				if !saved {
					continue
				}
				original, err := strconv.ParseInt(value, 10, 32)
				if err != nil || original < 0 {
					return fmt.Errorf("invalid saved replicas on %s %s/%s", resource.Kind, key.Namespace, key.Name)
				}
				restored := int32(original)
				*replicas = &restored
				delete(annotations, savedReplicas)
			}
			obj.SetAnnotations(annotations)
			if err := c.Patch(ctx, obj, client.MergeFrom(base)); err != nil {
				return err
			}
		}
	}
	return nil
}
