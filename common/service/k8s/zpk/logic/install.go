package logic

import (
	"cmp"
	stderrors "errors"
	"fmt"
	"log/slog"
	"maps"
	"strings"

	"github.com/w7panel/w7panel/common/helper"
	helmservice "github.com/w7panel/w7panel/common/service/helm"
	"github.com/w7panel/w7panel/common/service/k8s"
	"github.com/w7panel/w7panel/common/service/k8s/appgroup"
	convert "github.com/w7panel/w7panel/common/service/k8s/zpk"
	helm "github.com/w7panel/w7panel/common/service/k8s/zpk"
	"github.com/w7panel/w7panel/common/service/k8s/zpk/logic/types"
	zpktypes "github.com/w7panel/w7panel/common/service/k8s/zpk/types"
	"github.com/w7panel/w7panel/k8s/pkg/apis/appgroup/v1alpha1"
	"helm.sh/helm/v3/pkg/release"
	"helm.sh/helm/v3/pkg/storage/driver"
	batchv1 "k8s.io/api/batch/v1"
	"k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

type Install struct {
	manager  *v1alpha1.ApplicationManager
	sdk      *k8s.Sdk
	pk       types.Package
	groupApi *appgroup.AppGroupApi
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
	return strings.TrimSpace(z.pk.Root.Manifest.Application.Annotation[v1alpha1.ParentLabel])
}

func (z *Install) ensureParentGroup(group *v1alpha1.AppGroup, parentName string) error {
	parentName = strings.ToLower(strings.TrimSpace(parentName))
	if parentName == "" || group == nil || parentName == group.Name {
		return nil
	}
	if existing, err := z.groupApi.GetAppGroup(group.Namespace, parentName); err == nil {
		// Normalize parents created by an earlier version that still looked like
		// Helm AppGroups. Do not modify a real, user-created AppGroup with the
		// same name unless it carries our synthetic-parent marker.
		if existing.Annotations[v1alpha1.ParentRootAnnotation] == "true" && existing.Spec.IsHelm {
			existing.Spec.Type = "custom"
			existing.Spec.IsHelm = false
			existing.Spec.HelmConfig = v1alpha1.HelmConfig{}
			_, err = z.groupApi.UpdateAppGroup(group.Namespace, existing)
			return err
		}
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
	parent.Spec.Type = "custom"
	parent.Spec.IsHelm = false
	parent.Spec.HelmConfig = v1alpha1.HelmConfig{}
	parent.Status = v1alpha1.AppGroupStatus{DeployItems: []v1alpha1.DeployItem{}, Items: []v1alpha1.AppGroupItemStatus{}}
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
	group.Labels[appGroupParentLabel] = parentName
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
func (z *Install) createHelmPackageJob(shellType types.ShellType) (v1alpha1.DeployItem, []*batchv1.Job, error) {
	myPack := z.pk.Root
	children := z.pk.Children
	jobs := []*batchv1.Job{}
	job := toHelmInstallJob(myPack, children)
	if helper.ServiceAccountName() == "" {
		return v1alpha1.DeployItem{}, nil, fmt.Errorf("panel installation Job identity is unavailable")
	}
	// The installer uses panel permissions in default; --namespace still targets the application namespace.
	job.Namespace = metav1.NamespaceDefault
	job.Spec.Template.Spec.ServiceAccountName = helper.ServiceAccountName()
	job.Labels[appgroup.InstallJobGroupNamespaceLabel] = myPack.GetNamespace()
	jobs = append(jobs, job)
	shell := myPack.GetShellByType(string(shellType))
	var shellJob *batchv1.Job
	if shell != nil {
		shellJob = convert.ToShellJob2(myPack, myPack, string(shellType))
		shellJob.Namespace = myPack.GetNamespace()
		jobs = append(jobs, shellJob)
	}
	info := v1alpha1.ResourceInfo{
		Name:         job.Name,
		Namespace:    job.Namespace,
		Kind:         "Job",
		ApiVersion:   "batch/v1",
		DeployStatus: v1alpha1.StatusDeploying,
		DeployTitle:  "helm安装",
	}

	installResult := v1alpha1.DeployItem{
		Identifie:    myPack.GetIdentifie(),
		Title:        myPack.GetTitle(),
		ResourceList: []v1alpha1.ResourceInfo{info},
		DeployStatus: v1alpha1.StatusDeploying,
	}
	if shellJob != nil {
		// 新版制品库 已经自带了helm job
		// shellInfo := v1alpha1.ResourceInfo{
		// 	Name:         shellJob.Name,
		// 	Namespace:    myPack.GetNamespace(),
		// 	Kind:         "Job",
		// 	ApiVersion:   "batch/v1",
		// 	DeployStatus: v1alpha1.StatusDeploying,
		// 	DeployTitle:  shell.GetTitle(),
		// }
		// installResult.ResourceList = append(installResult.ResourceList, shellInfo)
	}
	return installResult, jobs, nil
}

func (z *Install) InstallUseJob(name, namespace string, shellType types.ShellType) error {

	items := []v1alpha1.DeployItem{}
	jobs := []*batchv1.Job{}
	groups := []*v1alpha1.AppGroup{}
	// microApps := []*microapp.MicroApp{}
	root := z.pk.Root
	rootItem, rootjobs, err := z.createHelmPackageJob(shellType)
	if err != nil {
		slog.Error("create helm job error", slog.String("error", err.Error()))
		return err
	}
	// rootMicro := convert.ToMicroApp(root)
	// if rootMicro != nil {
	// 	microApps = append(microApps, rootMicro)
	// }

	items = append(items, rootItem)
	jobs = append(jobs, rootjobs...)

	rootGroup := convert.ToAppGroup(root, items)
	rootGroup.Spec.UpgradingVersion = rootGroup.Spec.Version
	if err := z.applyParentGroup(rootGroup); err != nil {
		return err
	}

	// if (root.Parent != nil)  { //package app getLabel 判断了Parent is nil 就不需要设置parent
	// 	continue
	// }
	groups = append(groups, rootGroup)

	// sigClient, err := z.sdk.ToSigClient()
	// if err != nil {
	// 	slog.Error("create sig client error", slog.String("error", err.Error()))
	// 	return err
	// }

	for _, group := range groups {
		err = z.persistGroup(group)
		if err != nil {
			slog.Error("update group error", slog.String("error", err.Error()))
			return err
		}
	}

	// if !z.pk.IsHelm() {
	// 	for _, microApp := range microApps {
	// 		clone := microApp.DeepCopy()
	// 		_, err = controllerutil.CreateOrUpdate(z.sdk.Ctx, sigClient, clone, func() error {
	// 			clone.Spec = microApp.Spec
	// 			return nil
	// 		})
	// 		if err != nil {
	// 			slog.Error("create microapp error", slog.String("error", err.Error()))
	// 			return err
	// 		}
	// 	}
	// }
	for _, job := range jobs {
		_, err = z.sdk.ClientSet.BatchV1().Jobs(job.Namespace).Create(z.sdk.Ctx, job, metav1.CreateOptions{})
		if err != nil {
			if errors.IsAlreadyExists(err) {
				continue
			}
			slog.Error("create job error", slog.String("error", err.Error()))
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

	helmchart := NewHelmChart(z.pk, types.ShellInstall)
	group, chart, err := helmchart.ToHelmChartWithGroup()
	if err != nil {
		return err
	}
	err = z.CreateOrUpdateGroup(namespace, name, group.Status.DeployItems)
	if err != nil {
		slog.Error("create or update group error", slog.String("error", err.Error()))
		return err
	}
	vals := map[string]interface{}{}
	// if z.pk.IsHelm() {
	vals, err = helmchart.GetValues()
	if err != nil {
		return err
	}
	// }
	helmApi := helmservice.NewHelm(z.sdk)
	helmApi.IngressDNSGrants(z.pk.Root.IngressDNSGrants)
	autoSSLHosts := z.pk.Root.AutoSSLHosts()
	for _, child := range z.pk.Children {
		autoSSLHosts = append(autoSSLHosts, child.AutoSSLHosts()...)
	}
	helmApi.IngressAutoSSLHosts(autoSSLHosts)
	labels := z.GetLabels()
	_, err = helmApi.Install(z.sdk.Ctx, chart, vals, name, namespace, labels)
	if err != nil {
		return err
	}
	return nil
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
	helmchart := NewHelmChart(z.pk, types.ShellUpgrade)
	group, chart, err := helmchart.ToHelmChartWithGroup()
	if err != nil {
		return err
	}
	err = z.CreateOrUpdateGroup(namespace, name, group.Status.DeployItems)
	if err != nil {
		slog.Error("create or update group error", slog.String("error", err.Error()))
		return err
	}
	helmApi := helmservice.NewHelm(z.sdk)
	helmApi.IngressDNSGrants(z.pk.Root.IngressDNSGrants)
	autoSSLHosts := z.pk.Root.AutoSSLHosts()
	for _, child := range z.pk.Children {
		autoSSLHosts = append(autoSSLHosts, child.AutoSSLHosts()...)
	}
	helmApi.IngressAutoSSLHosts(autoSSLHosts)
	labels := z.GetLabels()
	vals := map[string]interface{}{}
	if z.pk.IsHelm() {
		vals, err = helmchart.GetValues()
		if err != nil {
			return err
		}
	}
	_, err = helmApi.Upgrade(z.sdk.Ctx, chart, vals, name, namespace, labels)
	if err != nil {
		return err
	}
	return nil
}
func (z *Install) persistGroup(group *v1alpha1.AppGroup) error {
	group.Spec.Manager = z.manager.DeepCopy()
	namespace := group.Namespace
	fetchGroup, err := z.groupApi.GetAppGroup(namespace, group.Name)
	if err != nil {
		if errors.IsNotFound(err) {
			_, err = z.groupApi.CreateGroup(namespace, group)
			if err != nil {
				slog.Error("create group error", slog.String("error", err.Error()))
				return err
			}
		}
		return err
	}
	oldVersion := fetchGroup.Spec.Version
	source, manager, addon, info := fetchGroup.Spec.Source, fetchGroup.Spec.Manager, fetchGroup.Spec.Addon, fetchGroup.Spec.Info
	if z.manager != nil {
		manager = z.manager.DeepCopy()
	}
	fetchGroup.Spec = group.Spec
	fetchGroup.Spec.Source, fetchGroup.Spec.Manager, fetchGroup.Spec.Addon, fetchGroup.Spec.Info = source, manager, addon, info
	if addon != nil {
		addon.Type = group.Labels[v1alpha1.AddonTypeLabel]
	}
	replaceAppGroupMetadata(fetchGroup, group)

	fetchGroup.Spec.Version = oldVersion
	fetchGroup.Spec.UpgradingVersion = group.Spec.Version

	fetchGroup.Status.DeployItems = []v1alpha1.DeployItem{}
	fetchGroup.Status.DeployStatus = v1alpha1.StatusDeploying
	fetchGroup.Status.DeployItems = group.Status.DeployItems
	_, err = z.groupApi.UpdateAppGroup(namespace, fetchGroup)
	if err != nil {
		slog.Error("update group error", slog.String("error", err.Error()))
		return err
	}
	return nil
}

func (z *Install) CreateOrUpdateGroup(namespace, name string, items []v1alpha1.DeployItem) error {
	group, err := z.groupApi.GetAppGroup(namespace, name)
	if err != nil {
		group2 := helm.ToAppGroup(z.pk.Root, items)
		if err := z.applyParentGroup(group2); err != nil {
			return err
		}
		// group2.Spec.IsHelm = z.pk.IsHelm()
		_, err = z.groupApi.CreateGroup(namespace, group2)
		if err != nil {
			return err
		}
		return nil
	}
	if group != nil {
		group3 := helm.ToAppGroup(z.pk.Root, items)
		if err := z.applyParentGroup(group3); err != nil {
			return err
		}
		replaceAppGroupMetadata(group, group3)
		oldVersion := group.Spec.Version
		source, manager, addon, info := group.Spec.Source, group.Spec.Manager, group.Spec.Addon, group.Spec.Info
		group.Spec = group3.Spec
		group.Spec.Source, group.Spec.Manager, group.Spec.Addon, group.Spec.Info = source, manager, addon, info
		if addon != nil {
			addon.Type = group.Labels[v1alpha1.AddonTypeLabel]
		}
		group.Spec.Version = oldVersion
		group.Spec.UpgradingVersion = group3.Spec.Version
		group.Status.DeployItems = []v1alpha1.DeployItem{}
		group.Status.DeployStatus = v1alpha1.StatusDeploying
		group.Status.DeployItems = append(group.Status.DeployItems, items...)
		_, err := z.groupApi.UpdateAppGroup(namespace, group)
		if err != nil {
			return err
		}
		return nil
	}
	return nil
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
			if !strings.HasPrefix(key, v1alpha1.MetadataPrefix) {
				result[key] = value
			}
		}
		maps.Copy(result, next)
		return result
	}
	labels := merge(current.Labels, desired.Labels)
	annotations := merge(current.Annotations, desired.Annotations)
	for _, name := range []string{"bootstrap-owner", "domains", "default-domain", "ingress-domains"} {
		if value := current.Annotations[v1alpha1.MetadataPrefix+name]; value != "" {
			annotations[v1alpha1.MetadataPrefix+name] = value
		}
	}
	// Keep the legacy type only where older clients already read it.
	const legacyType = "w7.cc/manifest-type"
	addonType := labels[v1alpha1.AddonTypeLabel]
	if previous, ok := current.Labels[legacyType]; ok {
		labels[legacyType] = cmp.Or(addonType, previous)
	}
	if previous, ok := current.Annotations[legacyType]; ok {
		annotations[legacyType] = cmp.Or(addonType, previous)
	}
	current.Labels, current.Annotations = labels, annotations
}
