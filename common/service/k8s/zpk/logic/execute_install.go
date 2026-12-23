package logic

import (
	"context"
	"errors"
	"fmt"

	"golang.org/x/mod/semver"
	"log/slog"
	"maps"
	"strings"
	"time"

	"github.com/w7panel/w7panel/common/helper"
	"github.com/w7panel/w7panel/common/service/console"
	helmservice "github.com/w7panel/w7panel/common/service/helm"
	"github.com/w7panel/w7panel/common/service/k8s"
	"github.com/w7panel/w7panel/common/service/k8s/appgroup"
	"github.com/w7panel/w7panel/common/service/k8s/dnsprofile"
	"github.com/w7panel/w7panel/common/service/k8s/zpk/logic/types"
	userservice "github.com/w7panel/w7panel/common/service/user"
	appgroupapi "github.com/w7panel/w7panel/k8s/pkg/apis/appgroup/v1alpha1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	k8stypes "k8s.io/apimachinery/pkg/types"
)

type DependencyBinding struct {
	Namespace   string `json:"namespace,omitempty"`
	ReleaseName string `json:"releaseName"`
	Identifie   string `json:"identifie,omitempty"`
}

func appGroupDependencyReferences(defaultNamespace string, bindings []DependencyBinding) []appgroup.DependencyReference {
	references := make([]appgroup.DependencyReference, 0, len(bindings))
	for _, binding := range bindings {
		namespace := binding.Namespace
		if namespace == "" {
			namespace = defaultNamespace
		}
		references = append(references, appgroup.DependencyReference{
			Namespace: namespace,
			Name:      appgroupapi.ClusterName(namespace, binding.ReleaseName),
			Identifie: binding.Identifie,
		})
	}
	return references
}

type InstallRequest struct {
	Manager *appgroupapi.ApplicationManager `json:"manager,omitempty"`
	// TargetUsername is supplied by authenticated callers or resolved from InstallExecution.User.
	TargetUsername     string                `json:"targetUsername,omitempty"`
	BuyerConsoleUID    string                `json:"buyerConsoleUid,omitempty"`
	RegistryAuth       string                `json:"registryAuth,omitempty"`
	Namespace          string                `json:"namespace" binding:"required"`
	RepoUrl            string                `json:"repoUrl" binding:"required"`
	ReleaseName        string                `json:"releaseName" binding:"required"`
	InstallOptions     []types.InstallOption `json:"installOptions" binding:"required"`
	Dependencies       []DependencyBinding   `json:"dependencies,omitempty"`
	IngressHost        string                `json:"ingressHost"`        // 域名
	IngressSeletorName string                `json:"ingressSeletorName"` // 域名选择业务名称
	IngressClassName   string                `json:"ingressClass"`       // 域名选择业务名称
	IngressForceHttps  bool                  `json:"ingressForceHttps"`  // forceHttps
	DNSProfileID       string                `json:"dnsProfileId,omitempty"`
	AutoResolve        bool                  `json:"autoResolve,omitempty"`
	ThirdpartyCDToken  string                `json:"thirdpartyCDToken"` // 域名选择业务名称
	ClusterId          string                `json:"clusterId"`         // 集群ID
	IsTrandition       bool                  `json:"isTrandition"`      // 是否传统应用
	ZipUrl             string                `json:"zipUrl"`            // 代码包地址
	PanelUrl           string                `json:"panelUrl"`          // 安装时候的面板地址
	Reinstall          bool                  `json:"reinstall"`         // 强制覆盖旧安装绑定，仅允许非升级安装
	CRDApprovalDigest  string                `json:"crdApprovalDigest,omitempty"`
}
type InstallResult struct {
	// Internal outcome for lifecycle callers; HTTP response fields remain unchanged.
	Version         string `json:"-"`
	Unchanged       bool   `json:"-"`
	ReleaseName     string `json:"releaseName"`
	InstallID       string `json:"installId"`
	Namespace       string `json:"namespace"`
	DNSResolveError string `json:"dnsResolveError,omitempty"`
}

type installIdentity struct {
	Username           string
	ServiceAccountName string
	CloudAccessToken   string
}

// resolveInstallIdentity keeps purchase authorization and execution-user rules in ZPK.
// An empty user is allowed for background installation without purchase credentials.
func resolveInstallIdentity(ctx context.Context, sdk *k8s.Sdk, name string, uid k8stypes.UID, buyer string) (installIdentity, error) {
	var identity installIdentity
	if name == "" {
		if buyer != "" {
			return identity, errors.New("购买制品必须指定用户")
		}
		return identity, nil
	}
	if sdk == nil {
		return identity, errors.New("安装身份解析服务不可用")
	}
	user, err := userservice.Get(ctx, sdk, name)
	if err != nil || user.Name != name {
		return identity, errors.New("应用所属用户不可用")
	}
	if err := validateInstallUser(user, uid, buyer); err != nil {
		return identity, err
	}
	identity.Username = user.Name
	identity.ServiceAccountName, err = userservice.ExecutionServiceAccount(ctx, sdk, user)
	if err != nil {
		return identity, errors.New("用户执行权限不可用")
	}
	if user.Spec.CloudOpenID() != "" {
		identity.CloudAccessToken, err = console.GetCachedCloudAccessToken(user.Spec.CloudOpenID())
		if err != nil && buyer != "" {
			return identity, errors.New("购买账号授权不可用，请恢复用户的控制台绑定")
		}
	}

	return identity, nil
}

func validateInstallUser(user *userservice.User, uid k8stypes.UID, buyer string) error {
	if uid != "" && (user.Object == nil || user.Object.GetUID() != uid) {
		return errors.New("用户 UID 已变化，不能继承原用户授权")
	}
	if buyer != "" {
		if user.Spec.CloudUID() != buyer {
			return errors.New("购买 UID 与用户绑定的 cloud.uid 不一致")
		}
		if user.Spec.CloudOpenID() == "" {
			return errors.New("购买账号缺少 cloudOpenid 绑定")
		}
	}
	return nil
}

// InstallUser identifies a persistent user binding supplied by a background caller.
// An empty binding represents anonymous installation; a named binding requires its UID.
type InstallUser struct {
	Name string
	UID  k8stypes.UID
}

// InstallAuthorizationError contains a safe diagnostic for an unavailable user binding or purchase authorization.
type InstallAuthorizationError struct{ reason string }

func (e *InstallAuthorizationError) Error() string { return e.reason }

type InstallExecution struct {
	// Only a declarative Install supplies group quotas. HTTP installation inputs are per application.
	AppGroupResources corev1.ResourceList
	// User requests identity resolution inside ZPK. Nil preserves the caller's resolved HTTP context.
	User *InstallUser
	// RootAnnotations carries caller metadata without supplying application options.
	RootAnnotations    map[string]string
	TargetVersion      string
	CloudAccessToken   string
	ServiceAccountName string
	SDK                *k8s.Sdk
	Identity           *k8s.K8sToken
	PanelToken         string
	InstallID          string
	CallbackHost       string
	install            func(types.Package, string, string) error
}

// prepareInstallRepo resolves the optional user and configures the repository in one place.
func prepareInstallRepo(params *InstallRequest, execution *InstallExecution) (*repo, error) {
	if ref := execution.User; ref != nil {
		if (ref.Name == "") != (ref.UID == "") {
			return nil, &InstallAuthorizationError{"用户引用必须包含 name 和 uid"}
		}
		identity, err := resolveInstallIdentity(execution.SDK.Ctx, execution.SDK, ref.Name, ref.UID, params.BuyerConsoleUID)
		if err != nil {
			return nil, &InstallAuthorizationError{err.Error()}
		}
		params.TargetUsername = identity.Username
		execution.CloudAccessToken = identity.CloudAccessToken
	}
	repository := NewRepo(params.RepoUrl, params.ThirdpartyCDToken, "")
	repository.SetRegistryAuth(params.RegistryAuth)
	repository.SetTargetVersion(execution.TargetVersion)
	repository.SetCloudAccessToken(execution.CloudAccessToken)
	repository.SetDomain(installRequestDomain(*params))
	repository.SetAppIdentify(appgroupapi.ClusterName(params.Namespace, params.ReleaseName))
	repository.SetReinstall(params.Reinstall)
	repository.SetPanelToken(execution.PanelToken)
	return repository, nil
}

// ExecuteInstall shares the HTTP installation workflow without HTTP authentication.
func ExecuteInstall(params InstallRequest, execution InstallExecution) (InstallResult, error) {
	return executeInstall(params, execution, false)
}

// UpdateInstall checks the available version and updates only when needed.
// Configuration changes use ExecuteInstall to reapply the requested version.
func UpdateInstall(params InstallRequest, execution InstallExecution) (InstallResult, error) {
	return executeInstall(params, execution, true)
}

func executeInstall(params InstallRequest, execution InstallExecution, checkVersion bool) (InstallResult, error) {
	if execution.SDK == nil {
		return InstallResult{}, errors.New("installation SDK is required")
	}
	params.IngressHost = normalizeInstallIngressHost(params.IngressHost)

	if params.RepoUrl == "" {
		return InstallResult{}, errors.New("repo url is empty")
	}
	params.ReleaseName = strings.ReplaceAll(strings.ToLower(params.ReleaseName), "_", "-")
	repo, err := prepareInstallRepo(&params, &execution)
	if err != nil {
		return InstallResult{}, err
	}
	token := execution.PanelToken
	k8sToken := execution.Identity
	client := execution.SDK
	// helmApi := helmservice.NewHelm(client)
	appgroupObj, err := appgroup.GetAppgroupUseSdk(params.ReleaseName, params.Namespace, client)
	if err != nil && !apierrors.IsNotFound(err) {
		return InstallResult{}, err
	}
	isUpgrade := err == nil && appgroupObj != nil
	if appgroupObj != nil && !appgroupObj.DeletionTimestamp.IsZero() {
		return InstallResult{}, fmt.Errorf("应用 %s/%s 正在删除，等待删除完成", appgroupObj.Namespace, appgroupObj.Name)
	}

	if err == nil {
		repo.SetUpgrade(true)
		if appgroupObj != nil {
			repo.SetCurVersion(appgroupObj.Status.Install.Version)
		}
	}
	// os.Setenv("KUBERNETES_SERVICE_HOST", "172.16.1.13")
	// os.Setenv("KUBERNETES_SERVICE_PORT", "6443")
	namespace := params.Namespace
	mPackage, err := repo.LoadContext(client.Ctx)
	if err != nil {
		return InstallResult{}, err
	}
	if isUpgrade && checkVersion && !shouldUpdateArtifact(execution.TargetVersion, appgroupObj.Status.Install.Version, mPackage.Version.Name) {
		return InstallResult{ReleaseName: params.ReleaseName, Namespace: namespace, Version: mPackage.Version.Name, Unchanged: true}, nil
	}
	if !isUpgrade && mPackage.Manifest.IsOnce() {
		name := strings.ToLower(strings.ReplaceAll(mPackage.Manifest.Application.Identifie, "_", "-"))
		version, installed, err := installedHelmVersion(client, name, params.Namespace)
		if err != nil {
			return InstallResult{}, err
		}
		if installed {
			isUpgrade = true
			repo.SetUpgrade(true)
			repo.SetCurVersion(version)
			mPackage, err = repo.LoadContext(client.Ctx)
			if err != nil {
				return InstallResult{}, err
			}
		}
	}
	if isCKMChildPanelUpgrade(params, mPackage) {
		if err := requestCKMChildPanelUpgrade(client.Ctx, params.ReleaseName, mPackage.Version.Name); err != nil {
			return InstallResult{}, err
		}
		return InstallResult{ReleaseName: params.ReleaseName, Namespace: params.Namespace, Version: mPackage.Version.Name}, nil
	}
	username := params.TargetUsername
	if username == "" && k8sToken != nil {
		username, _ = k8sToken.GetUserName()
	}
	if isUpgrade {
		previous := NewDependEnv(client)
		for _, option := range params.InstallOptions {
			manifest := mPackage.GetChildren(option.Identifie)
			if manifest == nil || option.Replicas == 0 {
				continue
			}
			config := manifest.ToPackageAddConfig(params.ReleaseName, false)
			config.Namespace = namespace
			declared := append([]types.StartParams(nil), manifest.Manifest.Platform.StartParams...)
			previous.ReplacePackageAddConfig(manifest, config, appgroupapi.ClusterName(namespace, params.ReleaseName), namespace)
			for i, param := range declared {
				if param.ModuleName != "" && mPackage.GetStartParamSource(param.ModuleName) != nil {
					manifest.Manifest.Platform.StartParams[i] = param
				}
			}
		}
	}
	mPackage.PrepareStartParams(params.InstallOptions, username)
	if params.IngressHost == "" {
		for _, option := range params.InstallOptions {
			if mPackage.GetChildren(option.Identifie) == mPackage {
				params.IngressHost, params.IngressForceHttps = option.IngressHost, option.IngressForceHttps
				break
			}
		}
	}
	repo.SetDomain(installRequestDomain(params))
	if err := validateRootInstallOption(mPackage, params.InstallOptions); err != nil {
		return InstallResult{}, err
	}

	if err := prepareInstallDomainGroups(mPackage, &params); err != nil {
		return InstallResult{}, err
	}

	releaseName := strings.ToLower(params.ReleaseName)
	if mPackage.Manifest.IsOnce() {
		onceName := strings.ToLower(strings.ReplaceAll(mPackage.Manifest.Application.Identifie, "_", "-"))
		releaseName = onceName
	}
	appSecret := &console.AppSecret{}
	if repo.IsConsole {
		// if (params.ClusterId == "") {
		// 	params.ClusterId = config.MainW7Config.ClusterId
		// }
		preinstall, err := repo.PreInstall(params.ReleaseName)
		if err != nil {
			return InstallResult{}, err
		}
		releaseName = preinstall.ReleaseName
		zipUrl := preinstall.ZipURL
		mPackage.ZipUrl = zipUrl

		// cdClient := console.NewConsoleCdClient(params.ThirdpartyCDToken)
		// appSecret, err = cdClient.CreateSite(params.IngressHost, releaseName)
		// if err != nil {
		// 	slog.Warn("create site error may not need secret", "err", err)
		// }
	}
	if err := appgroupapi.ValidateGroupLabel(appgroupapi.ClusterName(namespace, releaseName)); err != nil {
		return InstallResult{}, err
	}
	if params.PanelUrl != "" {
		mPackage.PanelUrl = params.PanelUrl
	}
	if params.IsTrandition {
		mPackage.ZipUrl = params.ZipUrl

	}
	//随机k8s deployment name
	installId := execution.InstallID
	if installId == "" {
		installId = helper.RandomString(5)
	}
	// releaseName = params.ReleaseName
	primaryDomain := primaryInstallDomain(mPackage.Manifest.Application.Identifie, params)
	packageApps := types.NewPackage(mPackage, params.InstallOptions, releaseName, installId, namespace,
		primaryDomain.Host, params.IngressSeletorName, params.IngressClassName)
	if len(execution.RootAnnotations) > 0 {
		packageApps.Root.Annotations = maps.Clone(packageApps.Root.Annotations)
		if packageApps.Root.Annotations == nil {
			packageApps.Root.Annotations = map[string]string{}
		}
		maps.Copy(packageApps.Root.Annotations, execution.RootAnnotations)
	}
	var upgradeCRDs map[string]*unstructured.Unstructured
	if isUpgrade {
		check, crds, err := upgradeChartCRDs(client.Ctx, client, mPackage, packageApps)
		if err != nil {
			return InstallResult{}, err
		}
		if err := requireUpgradeCRDApproval(check, params.CRDApprovalDigest); err != nil {
			return InstallResult{}, err
		}
		packageApps.Root.ChartApprovalDigest = check.Digest
		// ZPK Chart URLs can be single-use; the CRD check has consumed this one.
		if mPackage.HelmUrl != "" || (mPackage.Manifest.IsHelm() && mPackage.Manifest.Platform.Helm.Repository == "" && mPackage.Manifest.Platform.Helm.ChartName == "") {
			zipURL, helmURL, err := repo.FreshChartURLs(params.ReleaseName)
			if err != nil {
				return InstallResult{}, err
			}
			if mPackage.HelmUrl != "" {
				if helmURL == "" {
					return InstallResult{}, errors.New("fresh Helm Chart download URL is missing")
				}
				mPackage.HelmUrl = helmURL
			} else {
				if zipURL == "" {
					return InstallResult{}, errors.New("fresh Helm Chart zip URL is missing")
				}
				mPackage.ZipUrl = zipURL
			}
		}
		if len(check.Names) > 0 {
			upgradeCRDs = crds
		}
	}
	dependencies, err := appgroup.ResolveDependencies(
		client,
		namespace,
		appGroupDependencyReferences(namespace, params.Dependencies),
	)
	if err != nil {
		return InstallResult{}, err
	}
	packageApps.Root.AppGroupDependencies = dependencies
	packageApps.ForceHttps(primaryDomain.AutoSSL)

	for _, app := range append([]*types.PackageApp{packageApps.Root}, packageApps.Children...) {
		if app.Replicas == 0 {
			continue
		}
		for _, binding := range app.DomainGroups {
			if binding.Host == "" || !binding.AutoSSL || !strings.HasPrefix(binding.Host, "*.") {
				continue
			}
			if username == "" {
				return InstallResult{}, errors.New("泛域名自动 HTTPS 需要用户身份")
			}
			store := dnsprofile.Store{SDK: client}
			grant, err := store.Grant(client.Ctx, username, binding.DNSProfileID, namespace, dnsprofile.HelmGrantScope(releaseName), binding.Host)
			if err != nil {
				return InstallResult{}, err
			}
			packageApps.Root.IngressDNSGrants = append(packageApps.Root.IngressDNSGrants, dnsprofile.HelmGrant{
				Host: binding.Host, ProfileID: binding.DNSProfileID, Signature: grant[dnsprofile.GrantAnnotation],
			})
		}
	}

	realToken := ""
	config, err := client.ToRESTConfig()
	if err != nil {
		slog.Warn("client config err", "err", err)
	}
	if config != nil && k8sToken != nil {
		realToken = config.BearerToken
	}
	// An omitted application account uses Kubernetes default, never the installer credentials.
	sa := "default"
	if execution.ServiceAccountName != "" {
		sa = execution.ServiceAccountName
	}
	packageApps.Root.ServiceAccountName = sa
	packageApps.Root.K8sToken = k8sToken
	packageApps.Root.RealToken = realToken
	packageApps.Root.UserName = username
	for _, child := range packageApps.Children {
		child.ServiceAccountName = sa
		child.K8sToken = k8sToken
		child.RealToken = realToken
		child.UserName = username

	}

	// 微擎有安装脚本需要预先获取appid和secret
	if appSecret != nil && appSecret.AppId != "" && appSecret.AppSecret != "" {
		appId := types.Env{}
		appId.Name = "APP_ID"
		appId.Value = appSecret.AppId
		secret := types.Env{}
		secret.Name = "APP_SECRET"
		secret.Value = appSecret.AppSecret
		packageApps.Root.Manifest.Platform.Container.Env = append(packageApps.Root.Manifest.Platform.Container.Env, appId, secret)
	}
	if err != nil {
		return InstallResult{}, err
	}

	if execution.CallbackHost != "" {
		packageApps.Root.InstallOption.BuildImageSuccessUrl = "http://" + execution.CallbackHost + "/panel-api/v1/zpk/build-image-success?namespace=" + params.Namespace + "&releaseName=" + releaseName + "&domainHost=" + primaryDomain.Host + "&deploymentName=" + packageApps.Root.GetName() + "&thirdpartyCDToken=" + params.ThirdpartyCDToken + "&api-token=" + token
	}
	packageApps.Root.ThirdpartyCDToken = params.ThirdpartyCDToken

	// 父节点发布名不为空 且 需要父节点发布名 且 有父节点 则设置父节点
	// 20250321
	// PackageApp label annnoations 添加 ["w7.cc/parent"]
	if packageApps.Root.ManifestPackage.RequireParentReleaseName &&
		packageApps.Root.ManifestPackage.Parent != nil &&
		packageApps.Root.ParentReleaseName != "" {
		parent := types.NewPackageApp(packageApps.Root.ManifestPackage.Parent, &types.InstallOption{ReleaseName: packageApps.Root.ParentReleaseName})
		packageApps.Root.Parent = parent
	}
	if len(upgradeCRDs) > 0 {
		if err := helmservice.ApplyCRDs(client.Ctx, client, upgradeCRDs); err != nil {
			return InstallResult{}, err
		}
	}
	helper.Set(releaseName, installId, time.Minute*30) //site.go 注册站点 installId 要匹配
	if execution.install != nil {
		err = execution.install(packageApps, releaseName, namespace)
	} else {
		install := NewInstall(client, packageApps)
		if install == nil {
			return InstallResult{}, errors.New("initialize installer failed")
		}
		install.manager = params.Manager.DeepCopy()
		install.groupResources = execution.AppGroupResources
		err = install.InstallOrUpgrade(releaseName, namespace)
	}
	if err != nil {
		// panic(err)
		return InstallResult{}, err
	}
	result := InstallResult{ReleaseName: releaseName, InstallID: installId, Namespace: namespace, Version: mPackage.Version.Name}
	if params.AutoResolve && strings.HasPrefix(primaryDomain.Host, "*.") {
		if primaryDomain.DNSProfileID == "" || username == "" {
			result.DNSResolveError = "缺少已验证的 DNS 配置"
		} else if resolveErr := (dnsprofile.Store{SDK: client}).EnsureRecord(client.Ctx, username, primaryDomain.DNSProfileID, primaryDomain.Host); resolveErr != nil {
			result.DNSResolveError = resolveErr.Error()
		}
	}
	return result, nil
}

func normalizeInstallIngressHost(host string) string {
	host = strings.ToLower(host)
	host = strings.ReplaceAll(host, "https://", "")
	host = strings.ReplaceAll(host, "http://", "")
	return strings.ReplaceAll(host, "/", "")
}

func installRequestDomain(params InstallRequest) string {
	if params.IngressHost != "" {
		return params.IngressHost
	}

	if len(params.InstallOptions) > 0 && len(params.InstallOptions[0].DomainGroups) > 0 {
		for _, binding := range params.InstallOptions[0].DomainGroups {
			if host := normalizeInstallDomainHost(binding.Host); host != "" {
				return host
			}
		}
		return ""
	}
	for _, option := range params.InstallOptions {
		for _, env := range option.EnvKv {
			name := strings.ToUpper(strings.TrimSpace(env.Name))
			if name != "DOMAIN_URL" && name != "DOMAIN_SSL_URL" {
				continue
			}
			if domain := normalizeInstallDomainHost(env.Value); domain != "" {
				return domain
			}
		}
	}
	return ""
}

func normalizeInstallDomainHost(value string) string {
	if strings.Contains(strings.ToUpper(value), "%DOMAIN_") {
		return ""
	}
	parsed, ok := helper.ParseDomainURL(value, "http://")
	if !ok {
		return ""
	}
	return strings.ToLower(parsed.Host)
}

// primaryInstallDomain adapts the primary group's data for legacy callers without
// overwriting request fields or the configuration of any other domain group.
func primaryInstallDomain(rootIdentifie string, params InstallRequest) types.DomainBinding {
	for _, option := range params.InstallOptions {
		if option.Identifie != rootIdentifie || len(option.DomainGroups) == 0 {
			continue
		}
		for _, binding := range option.DomainGroups {
			if binding.Host != "" {
				return binding
			}
		}
		return types.DomainBinding{}
	}
	return types.DomainBinding{Param: types.DefaultDomainGroup, Host: params.IngressHost, AutoSSL: params.IngressForceHttps, DNSProfileID: params.DNSProfileID}
}

// Validate grouped input before creating namespaces or installation resources.
func prepareInstallDomainGroups(pack *types.ManifestPackage, params *InstallRequest) error {
	rootIndex := -1
	seen := map[string]bool{}
	for i, option := range params.InstallOptions {
		manifest := pack.GetChildren(option.Identifie)
		if manifest == nil {
			return errors.New("安装选项包含未知应用")
		}
		identifie := manifest.Manifest.Application.Identifie
		if seen[identifie] {
			return errors.New("安装应用不能重复")
		}
		seen[identifie] = true
		if manifest == pack {
			rootIndex = i
		}
	}
	if rootIndex < 0 {
		return errors.New("缺少主应用安装选项")
	}

	root := &params.InstallOptions[rootIndex]
	rootRequest := *params
	rootRequest.InstallOptions = []types.InstallOption{*root}
	authorizedDomain := normalizeInstallDomainHost(installRequestDomain(rootRequest))
	if err := types.PrepareDomainGroups(pack.Manifest, root, authorizedDomain, params.IngressForceHttps, params.DNSProfileID); err != nil {
		return err
	}
	primary := primaryInstallDomain(pack.Manifest.Application.Identifie, *params)
	if len(root.DomainGroups) > 0 && primary.Host != authorizedDomain {
		return errors.New("授权域名与首个已填写的域名分组不一致")
	}

	for i := range params.InstallOptions {
		if i == rootIndex {
			continue
		}
		option := &params.InstallOptions[i]
		manifest := pack.GetChildren(option.Identifie)
		// Normalize old children once at the input boundary. Explicit bindings
		// and declared groups keep their independent configuration.
		namedGroups := false
		for _, group := range manifest.Manifest.Platform.Ingress {
			if group.DomainParam != "" && len(group.Routes) > 0 {
				namedGroups = true
				break
			}
		}
		if !namedGroups && manifest.Manifest.RequireDomain() && len(option.DomainGroups) == 0 {
			binding := primary
			if option.IngressHost != "" {
				binding.Host = option.IngressHost
				binding.AutoSSL = option.IngressForceHttps
				binding.DNSProfileID = ""
			}
			binding.Param = types.DefaultDomainGroup
			option.DomainGroups = []types.DomainBinding{binding}
		}
		if err := types.PrepareDomainGroups(manifest.Manifest, option, "", false, ""); err != nil {
			return err
		}
	}
	return nil
}

// shouldUpdateArtifact follows ZPK update semantics: latest only advances;
// an explicit target may upgrade or roll back. The source owns version selection.
func shouldUpdateArtifact(target, current, available string) bool {
	comparison := compareArtifactVersions(available, current)
	if target = strings.TrimSpace(target); target == "" || strings.EqualFold(target, "latest") {
		return comparison > 0
	}
	return comparison != 0
}

func compareArtifactVersions(available, current string) int {
	normalize := func(version string) string {
		version = strings.TrimSpace(version)
		if version != "" && !strings.HasPrefix(version, "v") {
			version = "v" + version
		}
		return version
	}
	left, right := normalize(available), normalize(current)
	if semver.IsValid(left) && semver.IsValid(right) {
		return semver.Compare(left, right)
	}
	return strings.Compare(available, current)
}
