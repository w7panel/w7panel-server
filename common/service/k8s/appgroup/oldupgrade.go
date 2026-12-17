package appgroup

import (
	"log/slog"

	"github.com/w7panel/w7panel/common/service/k8s"
	appmeta "github.com/w7panel/w7panel/k8s/pkg/apis/appgroup/v1alpha1"
	appsv1 "k8s.io/api/apps/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

type OldUpgrade struct {
	sdk      *k8s.Sdk
	groupApi *AppGroupApi
}

func NewOldUpgrade(sdk *k8s.Sdk) (*OldUpgrade, error) {
	groupApi, err := NewAppGroupApi(sdk)
	if err != nil {
		return nil, err
	}
	return &OldUpgrade{
		sdk:      sdk,
		groupApi: groupApi,
	}, nil
}

func (o *OldUpgrade) Upgrade() error {
	namespace := o.sdk.GetNamespace()
	ingresses, err := o.sdk.ClientSet.NetworkingV1().Ingresses(namespace).List(o.sdk.Ctx, metav1.ListOptions{})
	if err != nil {
		return err
	}
	slog.Info("ingress count", "count", len(ingresses.Items))
	for _, ingress := range ingresses.Items {
		appName, ok := ingress.Labels["app"]
		if !ok {
			slog.Info("ingress has not app label", "appName", appName)
			continue
		}
		_, ok2 := ingress.Labels["group"]
		if ok2 {
			slog.Info("ingress has group label", "appName", appName)
			continue
		}
		deployment, err := o.sdk.ClientSet.AppsV1().Deployments(namespace).Get(o.sdk.Ctx, appName, metav1.GetOptions{})
		if err != nil {
			slog.Error("get deployment error", "error", err, "deployment", appName)
			continue
		}
		groupName := o.GetAppGroupName(deployment)
		if groupName == "" {
			slog.Info("deployment has not release-name label", "appName", appName)
			continue
		}
		ingress.Labels["group"] = groupName
		//patch add group label
		slog.Info("patch ingress", "appName", appName)

		// patch := metav1.Patch{
		// 	Type:     metav1.PatchTypeJSONPatch,
		// 	Data:     []byte(`[{"op": "add", "path": "/metadata/labels/group", "value":"` + groupName + `"}]`),
		// }
		// _, err = o.sdk.ClientSet.NetworkingV1().Ingresses("default").Patch(o.sdk.Ctx, ingress.Name, metav1.ApplyPatchType, patch)

		_, err = o.sdk.ClientSet.NetworkingV1().Ingresses(namespace).Update(o.sdk.Ctx, &ingress, metav1.UpdateOptions{})
		if err != nil {
			slog.Error("update ingress error", "error", err, "appName", appName)
			continue
		}
		group, err := o.groupApi.GetAppGroup(deployment.Namespace, groupName)
		if err != nil {
			slog.Error("get appgroup error", "error", err, "appName", appName)
			continue
		}
		isHelmSync, ok := group.Annotations["w7panel.com/helm-sync"] //同步旧版注解
		if ok && isHelmSync == "true" {
			title, ok := deployment.Annotations["w7panel.com/title"]
			if ok {
				group.Spec.Info.Title = title
			}
			icon, ok := deployment.Annotations["w7panel.com/icon"]
			if ok {
				group.Spec.Info.Icon = icon
			}
			delete(group.Annotations, "w7panel.com/helm-sync")
			if group.Labels == nil {
				group.Labels = map[string]string{}
			}
			appmeta.SetAppAttributes(deployment.Annotations, group.Labels, group.Annotations)
			for _, name := range []string{"domains", "default-domain", "ingress-domains", "ingress-config", "shells"} {
				if value := deployment.Annotations[appmeta.MetadataPrefix+name]; value != "" {
					group.Annotations[appmeta.MetadataPrefix+name] = value
				}
			}
			_, err = o.groupApi.UpdateAppGroup(deployment.Namespace, group)
			if err != nil {
				slog.Error("update appgroup error", "error", err, "appName", appName)
			}
		}

	}
	return nil
}

func (o *OldUpgrade) GetAppGroupName(d *appsv1.Deployment) string {
	labels := d.Labels
	if labels == nil {
		return ""
	}
	_, ok2 := labels["w7panel.com/release-name"]
	if ok2 {
		return labels["w7panel.com/release-name"]
	}
	_, ok1 := labels["app.kubernetes.io/instance"]
	if ok1 {
		return labels["app.kubernetes.io/instance"]
	}
	_, ok := labels["w7panel.com/suffix"]
	if ok {
		return labels["w7panel.com/suffix"]
	}

	return d.Name
	//isHelm
}
