package appgroup

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/w7panel/w7panel/common/helper"
	helmservice "github.com/w7panel/w7panel/common/service/helm"
	appv1 "github.com/w7panel/w7panel/k8s/pkg/apis/appgroup/v1alpha1"
	microapp "github.com/w7panel/w7panel/k8s/pkg/apis/microapp/v1alpha1"
	"helm.sh/helm/v3/pkg/storage/driver"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const (
	appGroupFinalizer       = "w7panel.com/finalizer"
	legacyAppGroupFinalizer = "w7panel.com/finalizers"
)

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

func (d *WorkloadManager) finalizeAppGroup(group *appv1.AppGroup) error {
	// 调度控制器独立处理自己的 finalizer。仅在应用清理成功后提交这份副本。
	updated := group.DeepCopy()
	if !removeManagedAppGroupFinalizers(updated) {
		return nil
	}
	if _, err := d.syncParentDomains(group, true); err != nil {
		return err
	}
	isParent := group.Labels[appv1.ParentLabel] == ""
	if isParent || group.Annotations[helmservice.CRDCleanupAnnotation] != "" {
		if err := d.cleanGroupChildren(group); err != nil {
			return err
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
	if err := d.cleanAppGroup(group); err != nil {
		return err
	}
	if len(crdNames) > 0 {
		if err := helmservice.DeleteCRDs(d.sdk.Ctx, d.sdk, crdNames); err != nil {
			return err
		}
	}
	if _, err := d.groupApi.UpdateAppGroup(group.Namespace, updated); err != nil {
		return err
	}
	if isParent {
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
	if group == nil || len(group.Finalizers) == 0 {
		return false
	}
	finalizers := group.Finalizers[:0]
	for _, finalizer := range group.Finalizers {
		if finalizer == appGroupFinalizer || finalizer == legacyAppGroupFinalizer {
			continue
		}
		finalizers = append(finalizers, finalizer)
	}
	changed := len(finalizers) != len(group.Finalizers)
	group.Finalizers = finalizers
	return changed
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

	sigClient, err := d.sdk.ToSigClient()
	if err != nil {
		slog.Error("failed to get sig client", slog.String("error", err.Error()))
		return nil
	}
	mc := &microapp.MicroApp{
		ObjectMeta: metav1.ObjectMeta{
			Name:      group.Name,
			Namespace: group.Namespace,
		},
		TypeMeta: metav1.TypeMeta{
			Kind:       "MicroApp",
			APIVersion: "w7panel.com/v1alpha1",
		},
	}
	err = sigClient.Delete(d.sdk.Ctx, mc, &client.DeleteOptions{})
	if err != nil {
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

func (r *Reconciler) cleanup(ctx context.Context, group *appv1.AppGroup, resources []*groupedResource) (ctrl.Result, error) {
	if !slices.Contains(group.Finalizers, groupFinalizer) {
		return ctrl.Result{}, nil
	}
	if len(resources) > 0 {
		// Closing the build queue never authorizes cascading deletion. Cover
		// resources created concurrently with the DELETE admission check.
		if group.Name == "image-build" {
			return ctrl.Result{RequeueAfter: 5 * time.Second}, nil
		}
		for _, entry := range resources {
			if entry.object.GetDeletionTimestamp() == nil {
				uid := entry.object.GetUID()
				if err := r.Delete(ctx, entry.object, client.Preconditions{UID: &uid}, client.PropagationPolicy(metav1.DeletePropagationForeground)); err != nil && !apierrors.IsNotFound(err) {
					return ctrl.Result{}, err
				}
			}
		}
		return ctrl.Result{RequeueAfter: time.Second}, nil
	}
	if deleting, err := r.removeWorkload(ctx, group); err != nil {
		return ctrl.Result{}, err
	} else if deleting {
		return ctrl.Result{RequeueAfter: time.Second}, nil
	}
	base := group.DeepCopy()
	group.Finalizers = slices.DeleteFunc(group.Finalizers, func(value string) bool { return value == groupFinalizer })
	return ctrl.Result{}, r.Patch(ctx, group.ClusterCopy(), client.MergeFromWithOptions(base.ClusterCopy(), client.MergeFromWithOptimisticLock{}))
}

func (r *Reconciler) removeWorkload(ctx context.Context, group *appv1.AppGroup) (bool, error) {
	workload := &appv1.Workload{}
	if err := r.Get(ctx, appv1.ClusterKey(group.Namespace, group.Name), workload); err != nil {
		return false, client.IgnoreNotFound(err)
	}
	if workload.Labels[appv1.NamespaceLabel] != group.Namespace || workload.Annotations[appv1.GroupNameKey] != group.Name {
		return false, nil
	}
	if workload.DeletionTimestamp != nil {
		return true, nil
	}
	return true, client.IgnoreNotFound(r.Delete(ctx, workload, client.Preconditions{UID: &workload.UID}))
}
