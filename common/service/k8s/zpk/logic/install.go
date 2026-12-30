package logic

import (
	stderrors "errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"

	"github.com/w7panel/w7panel/common/helper"
	helmservice "github.com/w7panel/w7panel/common/service/helm"
	"github.com/w7panel/w7panel/common/service/k8s"
	"github.com/w7panel/w7panel/common/service/k8s/appgroup"
	convert "github.com/w7panel/w7panel/common/service/k8s/zpk"
	"github.com/w7panel/w7panel/common/service/k8s/zpk/logic/types"
	zpktypes "github.com/w7panel/w7panel/common/service/k8s/zpk/types"
	"github.com/w7panel/w7panel/k8s/pkg/apis/appgroup/v1alpha1"
	"helm.sh/helm/v3/pkg/release"
	"helm.sh/helm/v3/pkg/storage/driver"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/util/retry"
)

type Install struct {
	groupResources corev1.ResourceList
	manager        *v1alpha1.ApplicationManager
	sdk            *k8s.Sdk
	pk             types.Package
	groupApi       *appgroup.AppGroupApi
}

func NewInstall(sdk *k8s.Sdk, pk types.Package) *Install {
	groupApi, err := appgroup.NewAppGroupApi(sdk)
	if err != nil {
		return nil
	}
	return &Install{sdk: sdk, pk: pk, groupApi: groupApi}
}

const appGroupParentLabel = v1alpha1.ParentLabel

func (z *Install) parentGroupName() string {
	if z.pk.Root == nil || z.pk.Root.Manifest.Application.Annotation == nil {
		return ""
	}
	return strings.TrimSpace(z.pk.Root.Manifest.Application.Annotation[v1alpha1.AddonParentAnnotation])
}

func (z *Install) ensureParentGroup(group *v1alpha1.AppGroup, parentName string) error {
	parentName = strings.ToLower(strings.TrimSpace(parentName))
	if parentName == "" || group == nil || parentName == group.Name {
		return nil
	}
	if _, err := z.groupApi.GetAppGroup(group.Namespace, parentName); err == nil {
		return nil
	} else if !errors.IsNotFound(err) {
		return err
	}
	parent := group.DeepCopy()
	parent.Name = parentName
	parent.ResourceVersion = ""
	parent.UID = ""
	parent.CreationTimestamp = metav1.Time{}
	delete(parent.Labels, appGroupParentLabel)
	// The parent is only an aggregation object. It must not be treated as a
	// real Helm release by upgrade/install flows.
	parent.Spec.Install = &v1alpha1.InstallSpec{Type: v1alpha1.CUSTOM}
	parent.Status = v1alpha1.AppGroupStatus{
		Install: v1alpha1.InstallStatus{Phase: v1alpha1.StatusDeployed},
		Runtime: v1alpha1.RuntimeStatus{Items: []v1alpha1.AppGroupItemStatus{}},
	}
	// A synthetic parent must not inherit installation credentials or addon ownership.
	parent.Annotations = map[string]string{v1alpha1.ParentRootAnnotation: "true"}
	if attrs := group.Annotations[v1alpha1.AttributeAnnotation]; attrs != "" {
		parent.Annotations[v1alpha1.AttributeAnnotation] = attrs
	}
	_, err := z.groupApi.CreateGroup(group.Namespace, parent)
	return err
}

func (z *Install) applyParentGroup(group *v1alpha1.AppGroup) error {
	parentName := z.parentGroupName()
	if parentName == "" || group == nil {
		return nil
	}
	if group.Labels == nil {
		group.Labels = map[string]string{}
	}
	group.Labels[appGroupParentLabel] = v1alpha1.ClusterName(group.Namespace, parentName)
	return z.ensureParentGroup(group, parentName)
}

func (z *Install) InstallOrUpgrade(name, namespace string) error {
	_, err := z.Get(name, namespace)
	if stderrors.Is(err, driver.ErrReleaseNotFound) {
		return z.Install(name, namespace)
	}
	if err != nil {
		return err
	}
	return z.Upgrade(name, namespace)
}

// 主子应用已打包为一个 Chart；子应用仅提供带前缀的 Helm values。
func (z *Install) createHelmPackageJob(shellType types.ShellType) (*v1alpha1.InstallJobRef, []*batchv1.Job, error) {
	myPack := z.pk.Root
	children := z.pk.Children
	jobs := []*batchv1.Job{}
	job := toHelmInstallJob(myPack, children)
	if helper.ServiceAccountName() == "" {
		return nil, nil, fmt.Errorf("panel installation Job identity is unavailable")
	}
	// The installer uses panel permissions in default; --namespace still targets the application namespace.
	job.Namespace = metav1.NamespaceDefault
	job.Spec.Template.Spec.ServiceAccountName = helper.ServiceAccountName()
	job.Labels[appgroup.InstallJobAppGroupNamespaceLabel] = myPack.GetNamespace()
	jobs = append(jobs, job)
	shell := myPack.GetShellByType(string(shellType))
	if shell != nil {
		shellJob := convert.ToShellJob2(myPack, myPack, string(shellType))
		shellJob.Namespace = myPack.GetNamespace()
		jobs = append(jobs, shellJob)
	}
	return &v1alpha1.InstallJobRef{Namespace: job.Namespace, Name: job.Name}, jobs, nil
}

func (z *Install) InstallUseJob(name, namespace string, shellType types.ShellType) error {

	ref, jobs, err := z.createHelmPackageJob(shellType)
	if err != nil {
		return err
	}
	group := convert.ToAppGroup(z.pk.Root, ref)
	if err := z.persistGroup(group); err != nil {
		return err
	}

	for _, job := range jobs {
		_, err = z.sdk.ClientSet.BatchV1().Jobs(job.Namespace).Create(z.sdk.Ctx, job, metav1.CreateOptions{})
		if err != nil {
			if errors.IsAlreadyExists(err) {
				continue
			}
			slog.Error("create job error", slog.String("error", err.Error()))
			if job.Name == ref.Name && job.Namespace == ref.Namespace {
				return z.finishInstall(group, err)
			}
			return err
		}
	}

	return nil
}

func (z *Install) IsHelm() bool {
	return z.pk.IsHelm()
}

func (z *Install) NeedHelmInstall() bool {
	// return z.pk.IsHelm()
	return z.pk.IsHelm() || z.pk.Root.HelmUrl != ""
}

func (z *Install) Install(name, namespace string) error {
	// go downStatic(z.pk.Root)
	if z.NeedHelmInstall() {
		//为啥helm 单独走一条线， 如果helmjob 当作一个helmchart安装的花，导致helm更新时候判断currentRelease只有一个job,比对不出来需要更新的资源
		//导致pvc每次都重建 数据丢失
		return z.InstallUseJob(name, namespace, types.ShellInstall)
	}

	return z.installManifest(name, namespace, types.ShellInstall)
}

func (z *Install) Upgrade(name, namespace string) error {
	if z.NeedHelmInstall() {
		if z.pk.Root.ChartApprovalDigest == "" {
			check, _, err := upgradeChartCRDs(z.sdk.Ctx, z.sdk, z.pk.Root.ManifestPackage, z.pk)
			if err != nil {
				return err
			}
			if err := requireUpgradeCRDApproval(check, ""); err != nil {
				return err
			}
			z.pk.Root.ChartApprovalDigest = check.Digest
		}
		return z.InstallUseJob(name, namespace, types.ShellUpgrade)
	}
	return z.installManifest(name, namespace, types.ShellUpgrade)
}

// Manifest charts run synchronously. Their workloads are tracked independently.
func (z *Install) installManifest(name, namespace string, action types.ShellType) error {
	builder := NewHelmChart(z.pk, action)
	group, chart, err := builder.ToHelmChartWithGroup()
	if err != nil {
		return err
	}
	vals := map[string]interface{}{}
	if action == types.ShellInstall {
		vals, err = builder.GetValues()
		if err != nil {
			return err
		}
	}
	if err = z.persistGroup(group); err != nil {
		return err
	}
	helmApi := helmservice.NewHelm(z.sdk)
	helmApi.IngressDNSGrants(z.pk.Root.IngressDNSGrants)
	autoSSLHosts := z.pk.Root.AutoSSLHosts()
	for _, child := range z.pk.Children {
		autoSSLHosts = append(autoSSLHosts, child.AutoSSLHosts()...)
	}
	helmApi.IngressAutoSSLHosts(autoSSLHosts)
	if action == types.ShellUpgrade {
		_, err = helmApi.Upgrade(z.sdk.Ctx, chart, vals, name, namespace, z.GetLabels())
	} else {
		_, err = helmApi.Install(z.sdk.Ctx, chart, vals, name, namespace, z.GetLabels())
	}
	return z.finishInstall(group, err)
}

// Re-read on conflict so the result cannot overwrite a newer attempt or runtime changes.
func (z *Install) finishInstall(attempt *v1alpha1.AppGroup, installErr error) error {
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		group, err := z.groupApi.GetAppGroup(attempt.Namespace, attempt.Name)
		if err != nil {
			return err
		}
		if group.Status.Install.ID != attempt.Status.Install.ID || group.Status.Install.Phase != v1alpha1.StatusDeploying ||
			group.Spec.Installation().Version != attempt.Spec.Installation().Version {
			return nil
		}
		phase := v1alpha1.StatusDeployed
		if installErr != nil {
			phase = v1alpha1.StatusFailed
		}
		group.SetInstallPhase(phase)
		_, err = z.groupApi.UpdateAppGroup(group.Namespace, group)
		return err
	})
	if err != nil {
		return stderrors.Join(installErr, fmt.Errorf("update AppGroup install status: %w", err))
	}
	return installErr
}

// Keep instance settings while refreshing the artifact snapshot from the incoming manifest.
func updateGroupSpec(current, desired *v1alpha1.AppGroup) {
	spec := desired.Spec
	spec.Source = current.Spec.Source
	spec.Scheduling = current.Spec.Scheduling
	spec.Network = current.Spec.Network
	spec.AppCredentials = current.Spec.AppCredentials
	if current.Spec.Addon != nil {
		spec.Addon = &v1alpha1.AddonInfo{
			Type: desired.Labels[v1alpha1.AddonTypeLabel], Name: spec.Identifie,
			Title: spec.Info.Title, Description: spec.Info.Description, IconURL: spec.Info.Icon,
			RepoURL: current.Spec.Addon.RepoURL,
		}
	}
	spec.Info = current.Spec.Info
	current.Spec = spec
}

func (z *Install) persistGroup(group *v1alpha1.AppGroup) error {
	if err := z.applyParentGroup(group); err != nil {
		return err
	}
	group.Spec.Manager = z.manager.DeepCopy()
	namespace := group.Namespace
	fetchGroup, err := z.groupApi.GetAppGroup(namespace, group.Name)
	if err != nil {
		if errors.IsNotFound(err) {
			ApplyGroupResources(group, z.groupResources)
			_, err = z.groupApi.CreateGroup(namespace, group)
			if err != nil {
				slog.Error("create group error", slog.String("error", err.Error()))
				return err
			}
		}
		return err
	}

	if z.manager == nil {
		group.Spec.Manager = fetchGroup.Spec.Manager
	}
	updateGroupSpec(fetchGroup, group)
	ApplyGroupResources(fetchGroup, z.groupResources)
	replaceAppGroupMetadata(fetchGroup, group)

	// Replace the attempt and its Job together, keeping the last successful version.
	install := group.Status.Install
	install.Version = fetchGroup.Status.Install.Version
	fetchGroup.Status.Install = install
	_, err = z.groupApi.UpdateAppGroup(namespace, fetchGroup)
	if err != nil {
		slog.Error("update group error", slog.String("error", err.Error()))
		return err
	}
	return nil
}

// ApplyGroupResources applies only the limits explicitly supplied by the Install. The release owns
// these keys, while the group retains its other quotas and scheduling policy.
func ApplyGroupResources(group *v1alpha1.AppGroup, resources corev1.ResourceList) {
	for _, name := range slices.Sorted(maps.Keys(resources)) {
		value := resources[name]
		if group.Spec.Scheduling == nil {
			if value.IsZero() {
				continue
			}
			// Preserve the chart's affinity rather than forcing colocation.
			group.Spec.Scheduling = &v1alpha1.SchedulingSpec{PlacementStrategy: "spread", QueueingStrategy: "BestEffortFIFO"}
		}
		limits := &group.Spec.Scheduling.ResourceLimits
		if value.IsZero() {
			delete(limits.Resources, name)
			limits.CoveredResources = slices.DeleteFunc(limits.CoveredResources, func(key corev1.ResourceName) bool { return key == name })
			continue
		}
		if limits.Resources == nil {
			limits.Resources = corev1.ResourceList{}
		}
		limits.Resources[name] = value.DeepCopy()
		if !slices.Contains(limits.CoveredResources, name) {
			limits.CoveredResources = append(limits.CoveredResources, name)
		}
	}
}

func (z *Install) UnInstall(name, namespace string) error {
	helmApi := helmservice.NewHelm(z.sdk)
	_, err := helmApi.UnInstall(name, namespace)
	if err != nil {
		return err
	}
	return nil
}

func (z *Install) Get(name, namespace string) (*release.Release, error) {
	helmApi := helmservice.NewHelm(z.sdk)
	return helmApi.Info(name, namespace)
}

func releaseLabels(app *types.PackageApp) map[string]string {
	return map[string]string{
		zpktypes.HelmSource:     "zpk",
		v1alpha1.IdentifieLabel: app.GetIdentifie(),
	}
}

func (z *Install) GetLabels() map[string]string {
	return releaseLabels(z.pk.Root)
}

func replaceAppGroupMetadata(current, desired *v1alpha1.AppGroup) {
	// Refresh current panel metadata without erasing legacy or third-party keys.
	merge := func(existing, next map[string]string) map[string]string {
		result := make(map[string]string, len(next))
		for key, value := range existing {
			managed := strings.HasPrefix(key, v1alpha1.MetadataPrefix) ||
				strings.HasPrefix(key, v1alpha1.AddonPrefix) || strings.HasPrefix(key, v1alpha1.AppPrefix)
			if !managed || strings.HasPrefix(key, helmservice.CRDCleanupAnnotation) {
				result[key] = value
			}
		}
		maps.Copy(result, next)
		// Keep legacy domain metadata intact without using it to populate status.
		for _, key := range []string{v1alpha1.MetadataPrefix + "domains", v1alpha1.MetadataPrefix + "default-domain"} {
			if value, ok := existing[key]; ok {
				result[key] = value
			}
		}
		return result
	}
	labels := merge(current.Labels, desired.Labels)
	// 安装应用时沿用创建分组时的展示分类，保留调度控制器的清理标记。
	if category, ok := current.Labels[v1alpha1.ResourceTypeLabel]; ok {
		labels[v1alpha1.ResourceTypeLabel] = category
	}
	for _, finalizer := range desired.Finalizers {
		if !slices.Contains(current.Finalizers, finalizer) {
			current.Finalizers = append(current.Finalizers, finalizer)
		}
	}
	annotations := merge(current.Annotations, desired.Annotations)
	if current.Status.Network == nil {
		current.Status.Network = desired.Status.Network.DeepCopy()
	} else if current.Status.Network.DefaultDomain == "" {
		current.Status.Network.DefaultDomain = desired.GetDefaultDomain()
	}
	for _, name := range []string{"bootstrap-owner", "ingress-domains", "template-reservations", "scope-source-uid", "migrated-from"} {
		if value := current.Annotations[v1alpha1.MetadataPrefix+name]; value != "" {
			annotations[v1alpha1.MetadataPrefix+name] = value
		}
	}
	current.Labels, current.Annotations = labels, annotations
}
