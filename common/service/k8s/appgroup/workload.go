package appgroup

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/url"

	"github.com/w7panel/w7panel/common/helper"
	helmservice "github.com/w7panel/w7panel/common/service/helm"
	"github.com/w7panel/w7panel/common/service/k8s"
	"github.com/w7panel/w7panel/common/service/k8s/user/k3k"
	appv1 "github.com/w7panel/w7panel/k8s/pkg/apis/appgroup/v1alpha1"
	v1alpha1Lister "github.com/w7panel/w7panel/k8s/pkg/client/appgroup/listers/appgroup/v1alpha1"
	"helm.sh/helm/v3/pkg/storage/driver"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8stypes "k8s.io/apimachinery/pkg/types"
	appsv1lister "k8s.io/client-go/listers/apps/v1"
	batchv1lister "k8s.io/client-go/listers/batch/v1"
	corev1lister "k8s.io/client-go/listers/core/v1"
	networkingv1lister "k8s.io/client-go/listers/networking/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const InstallJobAppGroupNamespaceLabel = "w7panel.com/appgroup-namespace"

type WorkloadManager struct {
	cleanupClient               client.Client
	groupApi                    *AppGroupApi
	helm                        *helmservice.Helm
	sdk                         *k8s.Sdk
	AppGroupLister              v1alpha1Lister.AppGroupLister
	DeploymentLister            appsv1lister.DeploymentLister
	DaemonSetLister             appsv1lister.DaemonSetLister
	StatefulSetLister           appsv1lister.StatefulSetLister
	JobLister                   batchv1lister.JobLister
	SecretLister                corev1lister.SecretLister
	IngressLister               networkingv1lister.IngressLister
	helmworkload                *HelmWorkload
	AppGroupItemResourceTracked *AppGroupItemResourceTracked
}

func NewWorkLoadTestManager() *WorkloadManager {
	sdk := k8s.NewK8sClientInner()
	helm := helmservice.NewHelm(sdk)
	groupApi, err := NewAppGroupApi(sdk)
	if err != nil {
		panic(fmt.Errorf("init appgroup api error: %v", err))
	}

	return NewWorkloadManager(groupApi, helm)
}

func NewWorkloadManager(groupApi *AppGroupApi, helm *helmservice.Helm) *WorkloadManager {
	return &WorkloadManager{
		groupApi:                    groupApi,
		helm:                        helm,
		sdk:                         groupApi.sdk,
		AppGroupItemResourceTracked: NewAppGroupItemResourceTracked(),
	}
}

func (d *WorkloadManager) SetGroupLister(lister v1alpha1Lister.AppGroupLister) {
	d.groupApi.SetLister(lister)
	d.AppGroupLister = lister
}

func NewWorkloadManagerWithLister(groupApi *AppGroupApi, helm *helmservice.Helm,
	groupLister v1alpha1Lister.AppGroupLister,
	deployment appsv1lister.DeploymentLister,
	statefulset appsv1lister.StatefulSetLister,
	daemonset appsv1lister.DaemonSetLister,
	job batchv1lister.JobLister,
	secret corev1lister.SecretLister,
) *WorkloadManager {
	manager := NewWorkloadManager(groupApi, helm)
	manager.AppGroupLister = groupLister
	manager.DeploymentLister = deployment
	manager.StatefulSetLister = statefulset
	manager.DaemonSetLister = daemonset
	manager.JobLister = job
	manager.SecretLister = secret
	manager.AppGroupItemResourceTracked.RegisterWorkloads(deployment, statefulset, daemonset)
	return manager
}

func shouldHandleAppGroupEvent(group *appv1.AppGroup) bool {
	if group.Namespace == "default" || (group.Namespace != "" && group.Labels[appv1.NamespaceLabel] == group.Namespace) || group.DeletionTimestamp != nil {
		return true
	}
	for _, deployment := range group.Status.Install.Items {
		for _, resource := range deployment.Resources {
			if resource.Kind == "Job" && resource.ApiVersion == "batch/v1" && resource.Namespace != "" {
				return true
			}
		}
	}
	return false
}

func (d *WorkloadManager) GetGroupName(ds WorkloadWrapperInterface) string {
	name := ds.Name()
	parentName := ds.ReleaseName()
	if parentName != "" {
		name = parentName
	}
	lb := ds.Labels()
	managerBy, ok := lb["app.kubernetes.io/managed-by"]
	if ok {
		if managerBy != "Helm" {
			deployment, err := d.DeploymentLister.Deployments(ds.Namespace()).Get(managerBy)
			if err != nil {
				slog.Error("get deployment error", "error", err)
				return name
			}
			releaseName, ok := deployment.Labels["app.kubernetes.io/instance"]
			if ok {
				name = releaseName
			}
		}
	}
	anno := ds.Annotations()
	if releaseName, ok := anno["meta.helm.sh/release-name"]; ok {
		name = releaseName
	}
	return name
}

func (d *WorkloadManager) GetFromRO(kind, namespace, name string) (WorkloadWrapperInterface, error) {

	switch kind {
	case "Deployment":
		deployment, err := d.DeploymentLister.Deployments(namespace).Get(name)
		if err != nil {
			return nil, err
		}
		return NewWorkloadWrapper(deployment), nil
	case "StatefulSet":
		statefulset, err := d.StatefulSetLister.StatefulSets(namespace).Get(name)
		if err != nil {
			return nil, err
		}
		return NewWorkloadWrapper(statefulset), nil
	case "DaemonSet":
		daemonset, err := d.DaemonSetLister.DaemonSets(namespace).Get(name)
		if err != nil {
			return nil, err
		}
		return NewWorkloadWrapper(daemonset), nil
	case "Job":
		job, err := d.JobLister.Jobs(namespace).Get(name)
		if err != nil {
			return nil, err
		}
		return NewWorkloadWrapper(job), nil
	default:

		return nil, fmt.Errorf("unknown kind: %s", kind)
	}
}

func (d *WorkloadManager) GetSecretFromRO(kind, namespace, name string) (*corev1.Secret, error) {
	return d.SecretLister.Secrets(namespace).Get(name)
}

func (d *WorkloadManager) GetAppGroupFromRO(namespace, name string) (*appv1.AppGroup, error) {
	group, err := d.AppGroupLister.Get(appv1.ClusterName(namespace, name))
	if err != nil {
		return nil, err
	}
	// Informer lister 返回的对象属于共享缓存，协调过程需要修改 finalizer，
	// 必须先复制，避免污染缓存或与其他 worker 产生数据竞争。
	return group.LogicalCopy(), nil
}

func (d *WorkloadManager) GetAppGroupWrapper(ds WorkloadWrapperInterface) *appgroupWrapper {
	name := d.GetGroupName(ds)
	spec := appv1.AppGroupSpec{
		Identifie: ds.Identifie(), Suffix: ds.Labels()["w7panel.com/suffix"],
		Info:    appv1.EditableInfo{Name: name, Title: ds.Title()},
		Install: &appv1.InstallSpec{Type: appv1.CUSTOM},
	}

	namespace := ds.Namespace()
	if ann := ds.Annotations(); ann["meta.helm.sh/release-name"] == name && ann["meta.helm.sh/release-namespace"] != "" {
		namespace = ann["meta.helm.sh/release-namespace"]
	}
	if target := ds.Labels()[InstallJobAppGroupNamespaceLabel]; ds.Kind() == "Job" && target != "" {
		namespace = target
	}
	return d.groupApi.GetAppGroupWrapper(namespace, name, spec)
}

func (d *WorkloadManager) HandleQueue(key interface{}) error {
	evt, err := ParseEvent(key)
	if err != nil {
		slog.Error("parse key error", "error", err)
		return nil
	}

	if evt.Kind == "AppGroup" {
		group, err := d.GetAppGroupFromRO(evt.Namespace, evt.Name)
		if err != nil {
			slog.Error("get from ro error", "error", err)
			return nil
		}
		if !shouldHandleAppGroupEvent(group) {
			return nil
		}
		return d.HandleAppGroup(group, false, evt.IsInit)
	}

	if evt.Kind == "Event" {
		return nil
	}
	if evt.Kind == "Secret" {
		if evt.Namespace != "default" {
			return nil
		}
		secret, err := d.GetSecretFromRO(evt.Kind, evt.Namespace, evt.Name)
		if err != nil {
			return nil
		}
		go func() {
			if helper.IsK3kVirtual() {
				k3k.SyncSecretHttp(secret) // virtual agent 可能在启动中导致secret 没有接收到webhook事件
			}
		}()
		return d.HandleSecret(secret, false)
	}
	if d.AppGroupItemResourceTracked.isAppGroupResourceTrackedKind(evt.Kind) {
		err = d.handleAppGroupResourceTrackedEvent(evt, d.GetAppGroupResourceTrackedGroupWrappers(evt))
		if err != nil {
			return err
		}
	}

	if isWorkloadKind(evt.Kind) {
		ds, err := d.GetFromRO(evt.Kind, evt.Namespace, evt.Name)
		if err != nil {
			if apierrors.IsNotFound(err) {
				workload := NewWorkloadFromEvent(evt)
				return d.HandleWorkload(NewWorkloadWrapper(workload), true)
			}
			slog.Error("get from ro error", "error", err)
			return nil
		}
		return d.handleWorkload(ds, evt.EventType == "delete", evt)
	}

	return nil
}

func (d *WorkloadManager) HandleWorkload(ds WorkloadWrapperInterface, delete bool) error {
	return d.handleWorkload(ds, delete, nil)
}

func (d *WorkloadManager) handleWorkload(ds WorkloadWrapperInterface, delete bool, evt *K8sResourceEvent) error {
	slog.Debug("handle workload", "workload", ds.Name())

	// The resource tracker handles explicit bindings. Do not create an extra group named after the workload.
	if ds.Annotations()[groupNameKey] != "" && getResourceGroupName(ds.Labels()) == "" && ds.Annotations()["meta.helm.sh/release-name"] == "" {
		return nil
	}
	group := d.GetAppGroupWrapper(ds)
	if ds.Namespace() != "default" && (group == nil || !group.exists || !shouldHandleAppGroupEvent(group.AppGroup)) {
		return nil
	}
	// 外部控制器管理的资源只同步到已有分组，不接管其 Service。
	meta := ds.Metadata()
	controlled := metav1.GetControllerOfNoCopy(&meta) != nil
	if controlled && (group == nil || !group.exists) {
		return nil
	}
	itemStatus := ds.ToItemStatus()
	if itemStatus.Kind != "Job" && !controlled && (evt == nil || !evt.SkipServiceSync) {
		if err := d.fixSvc(ds, delete); err != nil {
			return err
		}
	}
	if delete {
		if itemStatus.Kind == "Job" {
			group := d.GetAppGroupWrapper(ds)
			if group != nil && group.exists {
				if itemStatus.DeployStatus == appv1.StatusDeployed || itemStatus.DeployStatus == appv1.StatusFailed {
					group.FixDeployItem(itemStatus)
				} else {
					if err := d.resolveMissingInstallJob(group, itemStatus); err != nil {
						return err
					}
				}
				if group.IsChange() {
					_, err := d.groupApi.Persist(group)
					return err
				}
			}
		}
		return nil
	}

	if group == nil {
		return nil
	}
	added := evt != nil && evt.EventType == "add" && evt.UID == meta.UID && meta.DeletionTimestamp == nil
	if !group.exists {
		// 删除标签后会回退到工作负载名。只有新增事件可以创建独立应用。
		_, managed := ds.Labels()["app.kubernetes.io/managed-by"]
		if itemStatus.Kind == "Job" || managed || !added || getResourceGroupName(evt.Labels) != getResourceGroupName(meta.Labels) {
			return nil
		}
	}

	group.FixDeployItem(itemStatus)
	_, err := d.groupApi.Persist(group)
	if err != nil {
		slog.Error("update group error", "error", err)
		return err
	}
	// 只在首次创建时写入。标签被移除后，更新事件和已有分组的启动扫描都不回填。
	if added && (!evt.IsInit || !group.exists) && evt.Labels[groupNameKey] == "" && !controlled {
		return d.ensureWorkloadGroupNameLabel(ds, group.Name)
	}
	return nil
}

func (d *WorkloadManager) ensureWorkloadGroupNameLabel(workload WorkloadWrapperInterface, groupName string) error {
	if workload == nil || groupName == "" || workload.Labels()[groupNameKey] != "" {
		return nil
	}
	patch, err := json.Marshal(map[string]interface{}{
		"metadata": map[string]interface{}{
			"labels": map[string]string{groupNameKey: groupName},
		},
	})
	if err != nil {
		return fmt.Errorf("marshal workload group name label patch: %w", err)
	}

	ctx := d.sdk.Ctx
	if ctx == nil {
		ctx = context.Background()
	}
	patchOptions := metav1.PatchOptions{FieldManager: "w7panel-appgroup-controller"}
	switch workload.Kind() {
	case "Deployment":
		_, err = d.sdk.ClientSet.AppsV1().Deployments(workload.Namespace()).Patch(ctx, workload.Name(), k8stypes.MergePatchType, patch, patchOptions)
	case "StatefulSet":
		_, err = d.sdk.ClientSet.AppsV1().StatefulSets(workload.Namespace()).Patch(ctx, workload.Name(), k8stypes.MergePatchType, patch, patchOptions)
	case "DaemonSet":
		_, err = d.sdk.ClientSet.AppsV1().DaemonSets(workload.Namespace()).Patch(ctx, workload.Name(), k8stypes.MergePatchType, patch, patchOptions)
	case "Job":
		_, err = d.sdk.ClientSet.BatchV1().Jobs(workload.Namespace()).Patch(ctx, workload.Name(), k8stypes.MergePatchType, patch, patchOptions)
	default:
		return fmt.Errorf("unsupported workload kind for group name label: %s", workload.Kind())
	}
	if err != nil {
		return fmt.Errorf("patch %s %s/%s group name label: %w", workload.Kind(), workload.Namespace(), workload.Name(), err)
	}
	return nil
}

func (d *WorkloadManager) HandleAppGroup(group *appv1.AppGroup, delete bool, isInit bool) error {
	if group.DeletionTimestamp != nil {
		if err := d.finalizeAppGroup(group); err != nil {
			return newAppGroupCleanupRetryError(err)
		}
		return nil
	}
	if changed, err := d.syncParentDomains(group, false); err != nil {
		slog.Error("sync parent domains error", "group", group.Name, "error", err)
		return err
	} else if changed {
		slog.Debug("synced parent domains", "group", group.Name)
	}

	changed, err := NeedsSyncAppGroupLabels(group)
	if err != nil {
		slog.Error("sync appgroup labels error", "group", group.Name, "error", err)
		return err
	}
	if group.Spec.Suffix == "" {
		group.Spec.Suffix = group.Name
		changed = true
	}

	wrapper := NewAppGroupWrapper(group, true)
	if isInit {
		if err := d.markMissingDeployJobsUnknown(wrapper); err != nil {
			return err
		}
		changed = changed || wrapper.IsChange()
	}
	if scanChanged, err := d.AppGroupItemResourceTracked.scanAppGroupResourceTracked(wrapper); err != nil {
		slog.Error("scan appgroup resource tracked error", "error", err)
	} else if scanChanged {
		changed = true
	}
	if err := d.AppGroupItemResourceTracked.syncAllAppGroupResourceTrackedDerivedState(wrapper); err != nil {
		slog.Error("sync appgroup resource tracked derived state error", "error", err)
	} else if wrapper.IsChange() {
		changed = true
	}
	// 工作负载和父子组的状态都由 AppGroup 事件汇总后通知，成功后保存回执。
	var notifyErr error
	if group.Status.Runtime.Ready && NeedNotifyInstalled(group) {
		notifyErr = NotifyInstalled(group)
		if notifyErr == nil {
			group.Annotations[appv1.NotifyInstalledAnnotation] = "true"
			changed = true
		}
	}
	if changed {
		if _, err := d.groupApi.UpdateAppGroup(group.Namespace, group); err != nil {
			return err
		}
	}
	return notifyErr
}

func (d *WorkloadManager) markMissingDeployJobsUnknown(group *appgroupWrapper) error {
	for _, deploy := range group.Status.Install.Items {
		for _, resource := range deploy.Resources {
			if resource.Kind != "Job" || resource.ApiVersion != "batch/v1" || (resource.Phase != appv1.StatusDeploying && resource.Phase != appv1.StatusUnknown) {
				continue
			}
			namespace := resource.Namespace
			if namespace == "" {
				namespace = group.Namespace
			}
			if _, err := d.JobLister.Jobs(namespace).Get(resource.Name); apierrors.IsNotFound(err) {
				if err := d.resolveMissingInstallJob(group, appv1.AppGroupItemStatus{Namespace: namespace, Name: resource.Name, ApiVersion: resource.ApiVersion, Kind: resource.Kind}); err != nil {
					return err
				}
			} else if err != nil {
				return err
			}
		}
	}
	return nil
}

func (d *WorkloadManager) resolveMissingInstallJob(group *appgroupWrapper, item appv1.AppGroupItemStatus) error {
	if group.Spec.Installation().Type == appv1.HELM && group.Spec.Installation().Version != "" {
		releaseInfo, err := d.helm.Info(group.Name, group.Namespace)
		if err != nil && !errors.Is(err, driver.ErrReleaseNotFound) {
			return err
		}
		if helmReleaseMatchesUpgrade(group.AppGroup, releaseInfo) {
			item.DeployStatus = appv1.StatusDeployed
			group.FixDeployItem(item)
			return nil
		}
	}
	group.MarkDeletedJobUnknown(item)
	return nil
}

func isWorkloadKind(kind string) bool {
	switch kind {
	case "Deployment", "StatefulSet", "DaemonSet", "Job":
		return true
	default:
		return false
	}
}

func NeedNotifyInstalled(group *appv1.AppGroup) bool {
	return group.Annotations[appv1.TicketAnnotation] != "" && group.Annotations[appv1.NotifyInstalledAnnotation] != "true"
}

func NotifyInstalled(group *appv1.AppGroup) error {
	if !NeedNotifyInstalled(group) {
		return nil
	}
	zpkUrl := group.Spec.Installation().ZpkUrl
	uri, err := url.Parse(zpkUrl)
	if err != nil {
		return err
	}
	uri.Path = "/zpk/respo/install/complete-notify"
	return notify(uri.String(), group)
}

func NotifyDeleted(group *appv1.AppGroup) error {
	if group.Annotations[appv1.TicketAnnotation] == "" {
		return nil
	}
	zpkUrl := group.Spec.Installation().ZpkUrl
	uri, err := url.Parse(zpkUrl)
	if err != nil {
		return err
	}
	uri.Path = "/zpk/respo/uninstall/complete-notify"
	return notify(uri.String(), group)
}

func notify(url string, group *appv1.AppGroup) error {
	data := map[string]string{
		"ticket":          group.Annotations[appv1.TicketAnnotation],
		"panel_device_sn": panelDeviceSN(),
		"panel_url":       panelURL(group),
	}
	res, err := helper.RetryHttpClient().R().SetFormData(data).Post(url)
	if err != nil {
		return err
	}
	if res.StatusCode() != 200 {
		return errors.New("appgroup notify error")
	}
	return nil
}

func panelDeviceSN() string {
	return ""
}

func panelURL(group *appv1.AppGroup) string {
	if group == nil || group.Annotations == nil {
		return ""
	}
	return group.Annotations[appv1.PanelInstallURLAnnotation]
}
