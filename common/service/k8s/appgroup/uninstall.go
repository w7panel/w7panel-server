package appgroup

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"github.com/w7panel/w7panel/common/helper"
	helmservice "github.com/w7panel/w7panel/common/service/helm"
	addon "github.com/w7panel/w7panel/k8s/pkg/apis/addon/v1alpha1"
	appv1 "github.com/w7panel/w7panel/k8s/pkg/apis/appgroup/v1alpha1"
	microapp "github.com/w7panel/w7panel/k8s/pkg/apis/microapp/v1alpha1"
	"helm.sh/helm/v3/pkg/storage/driver"
	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
)

// Older namespaced groups may already be terminating with the plural key.
const legacyAppGroupFinalizer = "w7panel.com/finalizers"

type appGroupCleanupRetryError struct {
	err error
}

func (e *appGroupCleanupRetryError) Error() string {
	return e.err.Error()
}

func (e *appGroupCleanupRetryError) Unwrap() error {
	return e.err
}

func newAppGroupCleanupRetryError(err error) error {
	return &appGroupCleanupRetryError{err: err}
}

// StandaloneGroup 独立分组删除时仅解除 Helm 资源排队；应用卸载不恢复副本。
func StandaloneGroup(group *appv1.AppGroup) bool {
	return group.Name != "image-build" && group.Spec.Install == nil && group.Spec.Addon == nil &&
		group.Labels[appv1.ParentLabel] == "" && group.Annotations[helmservice.CRDCleanupAnnotation] == ""
}

func (d *WorkloadManager) finalizeAppGroup(group *appv1.AppGroup) error {
	// 只在显式关联资源、调度记录和应用清理都完成后提交 finalizer 变更。
	updated := group.DeepCopy()
	if !removeManagedAppGroupFinalizers(updated) {
		return nil
	}
	if group.Namespace == "" {
		return fmt.Errorf("missing namespace for deleting AppGroup %s", group.Name)
	}
	// A standalone scheduling group must not uninstall a same-named Helm release.
	hasApplication := group.Name != "image-build" && !StandaloneGroup(group)
	isParent := group.Labels[appv1.ParentLabel] == ""
	if hasApplication {
		if _, err := d.syncParentDomains(group, true); err != nil {
			return err
		}
		if isParent || group.Annotations[helmservice.CRDCleanupAnnotation] != "" {
			if err := d.cleanGroupChildren(group); err != nil {
				return err
			}
		}
	}

	var crdNames []string
	if raw := group.Annotations[helmservice.CRDCleanupAnnotation]; raw != "" {
		var after []string
		if err := json.Unmarshal([]byte(group.Annotations[helmservice.CRDCleanupAfterGroupsAnnotation]), &after); err != nil {
			return err
		}
		forceShared := group.Annotations[helmservice.CRDCleanupForceSharedAnnotation]
		if (forceShared != "true" && forceShared != "false") || !helmservice.VerifyCRDCleanupSignature(group.Namespace, string(group.UID), raw+"\n"+group.Annotations[helmservice.CRDCleanupAfterGroupsAnnotation]+"\n"+forceShared, group.Annotations[helmservice.CRDCleanupSignatureAnnotation]) {
			return fmt.Errorf("invalid CRD cleanup authorization for %s/%s", group.Namespace, group.Name)
		}
		for _, name := range after {
			if _, err := d.groupApi.GetAppGroup(group.Namespace, name); err == nil {
				return fmt.Errorf("waiting for dependent application %s/%s to uninstall before CRD cleanup", group.Namespace, name)
			} else if !apierrors.IsNotFound(err) {
				return err
			}
		}
		groups, err := d.groupApi.GetAppGroupList(group.Namespace)
		if err != nil {
			return err
		}
		selected := map[string]bool{group.Name: true}
		for _, name := range after {
			selected[name] = true
		}
		if remaining := remainingCRDDependent(groups.Items, selected, group.Namespace); remaining != "" {
			return fmt.Errorf("waiting for dependent application %s/%s before CRD cleanup", group.Namespace, remaining)
		}
		if err := json.Unmarshal([]byte(raw), &crdNames); err != nil {
			return err
		}
		if forceShared != "true" {
			if risks := d.helm.SharedCRDRisks(d.sdk.Ctx, crdNames, group.Name, group.Namespace); len(risks) > 0 {
				return fmt.Errorf("CRD cleanup needs shared-resource confirmation: %s", strings.Join(risks, "; "))
			}
		}
	}
	if len(crdNames) > 0 {
		if err := helmservice.DeleteCRDResources(d.sdk.Ctx, d.sdk, crdNames, group.Name, group.Namespace, group.Annotations[helmservice.CRDCleanupForceSharedAnnotation] == "true"); err != nil {
			return err
		}
	}
	if hasApplication {
		if err := d.cleanAppGroup(group); err != nil {
			return err
		}
	}
	// 先卸载应用，避免等待仍被 Helm 工作负载占用的 PVC。
	if err := cleanupGroupResources(d.sdk.Ctx, d.cleanupClient, group); err != nil {
		return err
	}
	if len(crdNames) > 0 {
		if err := helmservice.DeleteCRDs(d.sdk.Ctx, d.sdk, crdNames); err != nil {
			return err
		}
	}
	base := group.ClusterCopy()
	patch := client.MergeFromWithOptions(base, client.MergeFromWithOptimisticLock{})
	if err := d.cleanupClient.Patch(d.sdk.Ctx, updated.ClusterCopy(), patch); err != nil {
		return err
	}
	if hasApplication && isParent {
		go func() {
			if err := NotifyDeleted(group); err != nil {
				slog.Warn("notify appgroup deleted failed", "namespace", group.Namespace, "name", group.Name, "error", err)
			}
		}()
	}
	return nil
}

func (d *WorkloadManager) cleanGroupChildren(group *appv1.AppGroup) error {
	children, err := d.groupApi.GetAppGroupListByLabel(group.Namespace, appv1.ParentLabel+"="+group.Name)
	if err != nil {
		return err
	}
	for i := range children.Items {
		child := &children.Items[i]
		if child.DeletionTimestamp != nil {
			continue
		}
		if err := d.groupApi.deleteAppGroup(child); err != nil && !apierrors.IsNotFound(err) {
			return err
		}
	}
	if len(children.Items) > 0 {
		return fmt.Errorf("waiting for child applications of %s/%s", group.Namespace, group.Name)
	}
	return nil
}

func remainingCRDDependent(groups []appv1.AppGroup, selected map[string]bool, namespace string) string {
	for _, group := range groups {
		if selected[group.Name] {
			continue
		}
		for _, dependency := range group.Spec.Dependencies {
			if (dependency.Namespace == "" || dependency.Namespace == namespace) && selected[dependency.Name] {
				return group.Name
			}
		}
	}
	return ""
}

func removeManagedAppGroupFinalizers(group *appv1.AppGroup) bool {
	removed := controllerutil.RemoveFinalizer(group, appv1.Finalizer)
	return controllerutil.RemoveFinalizer(group, legacyAppGroupFinalizer) || removed
}

func skipHelmCleanup(group *appv1.AppGroup) bool {
	return group.Name == "longhorn" || group.Name == "w7panel-offline"
}

func helmLookupBlocksCRDCleanup(group *appv1.AppGroup, err error) bool {
	return err != nil && group.Annotations[helmservice.CRDCleanupAnnotation] != "" && !errors.Is(err, driver.ErrReleaseNotFound)
}

func (d *WorkloadManager) cleanHelm(group *appv1.AppGroup) error {
	if skipHelmCleanup(group) { //LonghornUpgrade 之前版本有bug 暂时不清理
		return nil
	}
	_, err := d.helm.UnInstall(group.Name, group.Namespace)
	if err != nil {
		return fmt.Errorf("uninstall helm release %s/%s: %w", group.Namespace, group.Name, err)
	}
	return nil
}

func (d *WorkloadManager) cleanAppGroup(group *appv1.AppGroup) error {
	defer helper.CleanStaticDir(group.Name)

	helmInfo, err := d.helm.Info(group.Name, group.Namespace)
	if err != nil {
		if helmLookupBlocksCRDCleanup(group, err) {
			return fmt.Errorf("check Helm release before CRD cleanup: %w", err)
		}
		slog.Error("failed to get helm info", slog.String("error", err.Error()))
	}
	if helmInfo != nil { //如果云端应用也是helm 资源
		// vm metrics opertor 会监听资源删除 如果helm uninstall 最后执行 会导致资源无法删除 helm清理不干净
		slog.Info("start delete helm ")
		err := d.cleanHelm(group)
		if err != nil {
			return err
		}
	}

	slog.Info("start delete workload")
	for _, workload := range group.Status.Runtime.Items {
		// Helm owns cross-namespace resources. Never delete foreign objects or guessed services by name.
		if workload.Namespace != "" && workload.Namespace != group.Namespace {
			continue
		}
		if err := d.deleteAppGroupStatusItemResource(group.Namespace, workload); err != nil {
			slog.Error("failed to delete appgroup status item",
				slog.String("apiVersion", workload.ApiVersion),
				slog.String("kind", workload.Kind),
				slog.String("name", workload.Name),
				slog.String("error", err.Error()),
			)
		}
		//清理service
		err := d.sdk.ClientSet.CoreV1().Services(group.Namespace).Delete(context.TODO(), workload.Name, metav1.DeleteOptions{})
		if err != nil {
			slog.Error("failed to delete service", slog.String("error", err.Error()))
		}
		err = d.sdk.ClientSet.CoreV1().Services(group.Namespace).Delete(context.TODO(), workload.Name+"-lb", metav1.DeleteOptions{})
		if err != nil {
			slog.Error("failed to delete servicelb", slog.String("error", err.Error()))
		}
	}

	jobNamespaces := []string{group.Namespace}
	if group.Namespace != metav1.NamespaceDefault {
		jobNamespaces = append(jobNamespaces, metav1.NamespaceDefault)
	}
	for _, namespace := range jobNamespaces {
		selector := labels.Set{groupNameKey: group.Name}
		if namespace != group.Namespace {
			selector[InstallJobAppGroupNamespaceLabel] = group.Namespace
		}
		jobs, err := d.sdk.ClientSet.BatchV1().Jobs(namespace).List(context.TODO(), metav1.ListOptions{LabelSelector: selector.String()})
		if err != nil {
			slog.Error("failed to list jobs", slog.String("error", err.Error()))
			continue
		}
		for _, job := range jobs.Items {
			if target := job.Labels[InstallJobAppGroupNamespaceLabel]; target != "" && target != group.Namespace {
				continue
			}
			d.sdk.ClientSet.BatchV1().Jobs(namespace).Delete(context.TODO(), job.Name, metav1.DeleteOptions{})
		}
	}

	cronJobs, err := d.sdk.ClientSet.BatchV1beta1().CronJobs(group.Namespace).List(context.TODO(), metav1.ListOptions{LabelSelector: fmt.Sprintf("w7panel.com/group-name=%s", group.Name)})
	if err != nil {
		slog.Error("failed to list cronjobs", slog.String("error", err.Error()))
	}
	if cronJobs != nil {
		for _, cronJob := range cronJobs.Items {
			d.sdk.ClientSet.BatchV1beta1().CronJobs(group.Namespace).Delete(context.TODO(), cronJob.Name, metav1.DeleteOptions{})
		}
	}

	slog.Info("start delete ingress")
	ingressLabel := fmt.Sprintf("group=%s", group.Name)
	ingress, err := d.sdk.ClientSet.NetworkingV1().Ingresses(group.Namespace).List(context.TODO(), metav1.ListOptions{LabelSelector: ingressLabel})
	if err != nil {
		slog.Error("failed to list ingress", slog.String("error", err.Error()))
		return nil
	}
	for _, item := range ingress.Items {
		slog.Info("delete ingress", slog.String("ingressName", item.Name))
		d.sdk.ClientSet.NetworkingV1().Ingresses(group.Namespace).Delete(context.TODO(), item.Name, metav1.DeleteOptions{})
	}

	menu := &microapp.MicroApp{ObjectMeta: metav1.ObjectMeta{Name: group.Name, Namespace: group.Namespace}}
	if err := client.IgnoreNotFound(d.cleanupClient.Delete(d.sdk.Ctx, menu)); err != nil {
		slog.Error("failed to delete microapp", slog.String("error", err.Error()))
	}
	return nil
}

func (d *WorkloadManager) deleteAppGroupStatusItemResource(namespace string, item appv1.AppGroupItemStatus) error {
	if item.Name == "" || item.Kind == "" {
		return nil
	}

	switch item.Kind {
	case "Deployment":
		return d.sdk.ClientSet.AppsV1().Deployments(namespace).Delete(context.TODO(), item.Name, metav1.DeleteOptions{})
	case "DaemonSet":
		return d.sdk.ClientSet.AppsV1().DaemonSets(namespace).Delete(context.TODO(), item.Name, metav1.DeleteOptions{})
	case "StatefulSet":
		return d.sdk.ClientSet.AppsV1().StatefulSets(namespace).Delete(context.TODO(), item.Name, metav1.DeleteOptions{})
	case "CronJob":
		if item.ApiVersion == "batch/v1" {
			return d.sdk.ClientSet.BatchV1().CronJobs(namespace).Delete(context.TODO(), item.Name, metav1.DeleteOptions{})
		}
		return d.sdk.ClientSet.BatchV1beta1().CronJobs(namespace).Delete(context.TODO(), item.Name, metav1.DeleteOptions{})
	case "Job":
		return d.sdk.ClientSet.BatchV1().Jobs(namespace).Delete(context.TODO(), item.Name, metav1.DeleteOptions{})
	case "Ingress":
		return d.sdk.ClientSet.NetworkingV1().Ingresses(namespace).Delete(context.TODO(), item.Name, metav1.DeleteOptions{})
	case "Service":
		return d.sdk.ClientSet.CoreV1().Services(namespace).Delete(context.TODO(), item.Name, metav1.DeleteOptions{})
	case "Secret":
		return d.sdk.ClientSet.CoreV1().Secrets(namespace).Delete(context.TODO(), item.Name, metav1.DeleteOptions{})
	case "ConfigMap":
		return d.sdk.ClientSet.CoreV1().ConfigMaps(namespace).Delete(context.TODO(), item.Name, metav1.DeleteOptions{})
	case "PersistentVolumeClaim":
		return d.sdk.ClientSet.CoreV1().PersistentVolumeClaims(namespace).Delete(context.TODO(), item.Name, metav1.DeleteOptions{})
	case "ServiceAccount":
		return d.sdk.ClientSet.CoreV1().ServiceAccounts(namespace).Delete(context.TODO(), item.Name, metav1.DeleteOptions{})
	default:
		return d.deleteAppGroupStatusItemWithDynamicClient(namespace, item)
	}
}

func (d *WorkloadManager) deleteAppGroupStatusItemWithDynamicClient(namespace string, item appv1.AppGroupItemStatus) error {
	if item.ApiVersion == "" || d.sdk == nil || d.sdk.DynamicClient() == nil {
		return nil
	}
	mapping, err := d.sdk.GetRestMapping(item.ApiVersion, item.Kind)
	if err != nil {
		return err
	}
	return d.sdk.DynamicClient().Resource(mapping.Resource).Namespace(namespace).Delete(context.TODO(), item.Name, metav1.DeleteOptions{})
}

// 旧版本在 Helm CronJob 的 Job 模板写入了显式组名。必须校验同空间
// CronJob 的 UID、模板和发布归属，不能由同名的重建对象接管旧任务。
func retainedHelmResource(obj client.Object, crons map[string]*batchv1.CronJob) bool {
	if SchedulingAnnotations(obj)[appv1.GroupNameKey] == "" {
		return true
	}
	job, ok := obj.(*batchv1.Job)
	if !ok {
		return false
	}
	owner := metav1.GetControllerOfNoCopy(job)
	if owner == nil || owner.Kind != "CronJob" || owner.UID == "" || (owner.APIVersion != "" && owner.APIVersion != "batch/v1") {
		return false
	}
	cron := crons[owner.Name]
	return cron != nil && cron.UID == owner.UID && cron.DeletionTimestamp == nil &&
		SchedulingAnnotations(cron)[appv1.GroupNameKey] == "" &&
		cron.Spec.JobTemplate.Annotations[appv1.GroupNameKey] == SchedulingGroupName(job.Namespace, job)
}

// 临时目标已清理时，调度记录是用户意图的唯一来源。新提交的暂停或缩容优先。
func releaseHelmQueue(ctx context.Context, c client.Client, entry *groupedResource, item appv1.AppGroupItem) error {
	obj := entry.object
	annotations := obj.GetAnnotations()
	if annotations[addon.ResumeAnnotation] != "" || obj.GetUID() == "" {
		return nil
	}
	if item.UID != string(obj.GetUID()) {
		item = appv1.AppGroupItem{}
	}
	// 已准入但尚未写回实际副本的条目也需要在最后一次清理中落实。
	restore := item.Phase == "Queued" || item.Phase == "Admitted" && item.DesiredReplicas > 0
	base := obj.DeepCopyObject().(client.Object)
	var replicas **int32
	switch v := obj.(type) {
	case *appsv1.Deployment:
		replicas = &v.Spec.Replicas
	case *appsv1.StatefulSet:
		replicas = &v.Spec.Replicas
	case *batchv1.Job:
		if Terminal(v) || ptr.Deref(v.Spec.Parallelism, 1) == 0 || !ptr.Deref(v.Spec.Suspend, false) {
			return nil
		}
		raw := annotations[desiredSuspendAnnotation]
		if raw != "false" && (raw != "" || !restore || item.DesiredSuspend) {
			return nil
		}
		v.Spec.Suspend = ptr.To(false)
		delete(annotations, desiredSuspendAnnotation)
	default:
		return nil
	}
	if replicas != nil {
		explicit := annotations[desiredReplicasAnnotation] != ""
		if !explicit && !restore {
			return nil
		}
		want, err := desiredReplicas(*replicas, annotations, item)
		if err != nil {
			return err
		}
		// 有明确目标时也要落实尚未写回的缩容或取消，随后清除临时注解。
		if !explicit && want <= ptr.Deref(*replicas, 1) {
			return nil
		}
		*replicas = ptr.To(want)
		delete(annotations, desiredReplicasAnnotation)
	}
	return client.IgnoreNotFound(c.Patch(ctx, obj, client.MergeFromWithOptions(base, client.MergeFromWithOptimisticLock{})))
}

// 用户可能刚取消扩容，旧目标仍在组状态里。先同步较小的新目标，再清除资源上的
// 临时注解，否则等待其他资源删除时的下一轮清理会按旧目标重新扩容。
func syncCancelledTargets(ctx context.Context, c client.Client, group *appv1.AppGroup, resources []*groupedResource) error {
	if !StandaloneGroup(group) || group.Status.Scheduling == nil {
		return nil
	}
	targets := map[string]int32{}
	for _, entry := range resources {
		obj := entry.object
		if (entry.kind != "Deployment" && entry.kind != "StatefulSet") || obj.GetUID() == "" || obj.GetDeletionTimestamp() != nil ||
			obj.GetAnnotations()[desiredReplicasAnnotation] == "" || obj.GetAnnotations()[addon.ResumeAnnotation] != "" || SchedulingAnnotations(obj)[appv1.GroupNameKey] != "" {
			continue
		}
		want, err := desiredReplicas(nil, obj.GetAnnotations(), appv1.AppGroupItem{})
		if err != nil {
			return err
		}
		targets[string(obj.GetUID())] = want
	}
	if len(targets) == 0 {
		return nil
	}
	stored := group.ClusterCopy()
	changed := false
	for i := range stored.Status.Scheduling.Items {
		item := &stored.Status.Scheduling.Items[i]
		if want, ok := targets[item.UID]; ok && want < item.DesiredReplicas {
			item.DesiredReplicas = want
			item.AdmittedReplicas = min(item.AdmittedReplicas, want)
			changed = true
		}
	}
	if !changed {
		return nil
	}
	if err := c.Patch(ctx, stored, client.MergeFromWithOptions(group.ClusterCopy(), client.MergeFromWithOptimisticLock{})); err != nil {
		return err
	}
	return fmt.Errorf("waiting for updated replica targets of %s/%s", group.Namespace, group.Name)
}

func cleanupGroupResources(ctx context.Context, c client.Client, group *appv1.AppGroup) error {
	buildQueue := group.Name == "image-build"
	resources, err := grouped(ctx, c, group, buildQueue)
	if err != nil {
		return err
	}
	// Closing the build queue cannot authorize deleting concurrent tasks.
	if buildQueue && len(resources) > 0 {
		return fmt.Errorf("waiting for image-build resources to be removed")
	}
	if err := syncCancelledTargets(ctx, c, group, resources); err != nil {
		return err
	}
	crons := map[string]*batchv1.CronJob{}
	for _, entry := range resources {
		if cron, ok := entry.object.(*batchv1.CronJob); ok {
			crons[cron.Name] = cron
		}
	}
	items := map[string]appv1.AppGroupItem{}
	if group.Status.Scheduling != nil {
		for _, item := range group.Status.Scheduling.Items {
			items[item.Kind+"/"+item.Name] = item
		}
	}
	deletingResources := false
	for _, entry := range resources {
		if retainedHelmResource(entry.object, crons) {
			if StandaloneGroup(group) && entry.object.GetDeletionTimestamp() == nil {
				if err := releaseHelmQueue(ctx, c, entry, items[entry.kind+"/"+entry.object.GetName()]); err != nil {
					return err
				}
			}
			continue
		}
		deletingResources = true
		if entry.object.GetDeletionTimestamp() != nil {
			continue
		}
		uid := entry.object.GetUID()
		if err := c.Delete(ctx, entry.object, client.Preconditions{UID: &uid}, client.PropagationPolicy(metav1.DeletePropagationForeground)); err != nil && !apierrors.IsNotFound(err) {
			return err
		}
	}
	if deletingResources {
		return fmt.Errorf("waiting for resources of %s/%s to terminate", group.Namespace, group.Name)
	}
	deleting, err := removeWorkload(ctx, c, group)
	if err != nil {
		return err
	}
	if deleting {
		return fmt.Errorf("waiting for Workload of %s/%s to terminate", group.Namespace, group.Name)
	}
	return nil
}

func removeWorkload(ctx context.Context, c client.Client, group *appv1.AppGroup) (bool, error) {
	workload := &appv1.Workload{}
	if err := c.Get(ctx, appv1.ClusterKey(group.Namespace, group.Name), workload); err != nil {
		return false, client.IgnoreNotFound(err)
	}
	if workload.Labels[appv1.NamespaceLabel] != group.Namespace || workload.Annotations[appv1.GroupNameKey] != group.Name {
		return false, nil
	}
	if workload.DeletionTimestamp != nil {
		return true, nil
	}
	return true, client.IgnoreNotFound(c.Delete(ctx, workload, client.Preconditions{UID: &workload.UID}))
}
