package install

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"strings"

	"github.com/w7panel/w7panel/common/service/k8s"
	"github.com/w7panel/w7panel/common/service/k8s/zpk/logic"
	logictypes "github.com/w7panel/w7panel/common/service/k8s/zpk/logic/types"
	addon "github.com/w7panel/w7panel/k8s/pkg/apis/addon/v1alpha1"
	appgroupv1 "github.com/w7panel/w7panel/k8s/pkg/apis/appgroup/v1alpha1"
	installationv1 "github.com/w7panel/w7panel/k8s/pkg/apis/bootstrapinstallation/v1alpha1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

type artifactInstaller interface {
	Lookup(context.Context, *installationv1.BootstrapInstallation) (*installedArtifact, error)
	Install(context.Context, *installationv1.BootstrapInstallation) error
	Upgrade(context.Context, *installationv1.BootstrapInstallation, bool) (*artifactUpdate, error)
	Uninstall(context.Context, *installationv1.BootstrapInstallation) error
}

type artifactUpdate struct {
	Version   string
	Unchanged bool
}

type installedArtifactState string

const (
	installedArtifactInstalling installedArtifactState = "Installing"
	installedArtifactReady      installedArtifactState = "Ready"
	installedArtifactFailed     installedArtifactState = "Failed"
	installedArtifactDeleting   installedArtifactState = "Deleting"
)

var (
	errArtifactAlreadyExists = errors.New("artifact already exists")
	errArtifactDeleting      = errors.New("artifact is deleting")
)

type installedArtifact struct {
	Name         string
	Namespace    string
	Identifie    string
	Version      string
	ConfigDigest string
	State        installedArtifactState
}

type zpkArtifactInstaller struct{ sdk *k8s.Sdk }

func newZPKArtifactInstaller(sdk *k8s.Sdk) *zpkArtifactInstaller {
	return &zpkArtifactInstaller{sdk: sdk}
}

func (i *zpkArtifactInstaller) Lookup(ctx context.Context, installation *installationv1.BootstrapInstallation) (*installedArtifact, error) {
	sigClient, err := i.sdk.ToSigClient()
	if err != nil {
		return nil, fmt.Errorf("创建 AppGroup 客户端: %w", err)
	}
	group, err := findArtifactGroup(ctx, sigClient, installation)
	if err != nil {
		return nil, err
	}
	if group == nil {
		return nil, nil
	}
	state := appGroupArtifactState(group)
	return &installedArtifact{
		Name: group.Name, Namespace: group.Namespace,
		Identifie: group.Spec.Identifie, Version: group.Spec.Version,
		State:        state,
		ConfigDigest: group.Annotations[appliedConfigAnnotation],
	}, nil
}

// findArtifactGroup locates an application by its recorded actual name or declared target.
// Application management is shared by declarations targeting the same namespace/name.
func findArtifactGroup(ctx context.Context, reader client.Reader, item *installationv1.BootstrapInstallation) (*appgroupv1.AppGroup, error) {
	key := client.ObjectKey{Namespace: targetNamespace(item), Name: item.Spec.Target.ReleaseName}
	if item.Status.AppGroup.Name != "" {
		key.Name = item.Status.AppGroup.Name
	}
	group := &appgroupv1.AppGroup{}
	if err := reader.Get(ctx, key, group); err != nil {
		return nil, client.IgnoreNotFound(err)
	}
	return group, nil
}

func appGroupArtifactState(group *appgroupv1.AppGroup) installedArtifactState {
	switch {
	case !group.DeletionTimestamp.IsZero():
		return installedArtifactDeleting
	case group.Status.DeployStatus == appgroupv1.StatusFailed || group.Status.ComputeDeployIsFailed():
		return installedArtifactFailed
	// Deployment completion is independent of runtime workload readiness.
	case group.Status.DeployStatus == appgroupv1.StatusDeployed:
		return installedArtifactReady
	default:
		return installedArtifactInstalling
	}
}

func (i *zpkArtifactInstaller) Install(ctx context.Context, installation *installationv1.BootstrapInstallation) error {
	current, err := i.Lookup(ctx, installation)
	if err != nil {
		return err
	}
	if current != nil {
		if current.State == installedArtifactDeleting {
			return errArtifactDeleting
		}
		return errArtifactAlreadyExists
	}
	_, err = i.installOrUpgrade(ctx, installation, false, true)
	return err
}

func (i *zpkArtifactInstaller) Upgrade(ctx context.Context, installation *installationv1.BootstrapInstallation, configurationChanged bool) (*artifactUpdate, error) {
	current, err := i.Lookup(ctx, installation)
	if err != nil {
		return nil, err
	}
	if current == nil {
		return nil, errors.New("待升级的 AppGroup 不存在")
	}
	if current.State == installedArtifactDeleting {
		return nil, errArtifactDeleting
	}

	target := installation.DeepCopy()
	target.Spec.Target.ReleaseName = current.Name
	result, err := i.installOrUpgrade(ctx, target, !configurationChanged, false)
	if err != nil {
		return nil, err
	}
	installation.Status.AppGroup = target.Status.AppGroup
	return &artifactUpdate{Version: result.Version, Unchanged: result.Unchanged}, nil
}

func (i *zpkArtifactInstaller) installOrUpgrade(ctx context.Context, installation *installationv1.BootstrapInstallation, checkVersion, newInstall bool) (logic.InstallResult, error) {
	namespace := targetNamespace(installation)
	if _, err := i.sdk.ClientSet.CoreV1().Namespaces().Get(ctx, namespace, metav1.GetOptions{}); err != nil {
		if apierrors.IsNotFound(err) {
			return logic.InstallResult{}, fmt.Errorf("安装命名空间 %q 不存在，请先创建: %w", namespace, err)
		}
		return logic.InstallResult{}, fmt.Errorf("检查安装命名空间 %q: %w", namespace, err)
	}

	request, execution, err := i.installRequest(ctx, installation)
	if err != nil {
		return logic.InstallResult{}, err
	}
	execution.InstallID = installation.Status.InstallID
	execute := logic.ExecuteInstall
	if checkVersion {
		execute = logic.UpdateInstall
	}
	result, err := execute(request, execution)
	if err != nil {
		var approval *logic.CRDApprovalRequiredError
		if errors.As(err, &approval) {
			return logic.InstallResult{}, &authorizationError{fmt.Sprintf("制品含 CRD 变更，请审核后设置 spec.crdApprovalDigest=%s", approval.Digest)}
		}
		slog.Warn("addon execution failed", "installation", installation.Name, "error", err)
		return logic.InstallResult{}, safeSourceError(err)
	}
	if result.ReleaseName != "" {
		installation.Status.AppGroup = installationv1.ArtifactAppGroupStatus{Name: result.ReleaseName, Namespace: result.Namespace}
		if err := i.syncAddonInfo(ctx, installation, result, newInstall); err != nil {
			return logic.InstallResult{}, err
		}
	}
	return result, nil
}

func (i *zpkArtifactInstaller) syncAddonInfo(ctx context.Context, installation *installationv1.BootstrapInstallation, result logic.InstallResult, newInstall bool) error {
	sigClient, err := i.sdk.ToSigClient()
	if err != nil {
		return err
	}
	group := &appgroupv1.AppGroup{}
	if err := sigClient.Get(ctx, client.ObjectKey{Namespace: result.Namespace, Name: result.ReleaseName}, group); err != nil {
		return err
	}
	if !newInstall && group.Spec.Source != "addon" {
		return nil
	}
	base := group.DeepCopy()
	group.Spec.Source = "addon"
	group.Spec.Addon = &appgroupv1.AddonInfo{
		Title: group.Spec.Title, Name: group.Spec.Identifie,
		Description: group.Spec.Description, IconURL: group.Spec.Logo,
		RepoURL: installation.Spec.Artifact.Source, Version: group.Spec.Version,
		UpgradingVersion: group.Spec.UpgradingVersion,
	}
	if group.Spec.Info == nil {
		group.Spec.Info = &appgroupv1.EditableInfo{Title: group.Spec.Title, Name: group.Spec.Identifie, Description: group.Spec.Description, Icon: group.Spec.Logo}
	}
	return sigClient.Patch(ctx, group, client.MergeFrom(base))
}

// installRequest adapts references and parameters without loading users or artifacts.
func (i *zpkArtifactInstaller) installRequest(ctx context.Context, installation *installationv1.BootstrapInstallation) (logic.InstallRequest, logic.InstallExecution, error) {
	cdToken, registryAuth, err := i.installCredentials(ctx, installation)
	if err != nil {
		return logic.InstallRequest{}, logic.InstallExecution{}, err
	}
	var options []logictypes.InstallOption
	data, err := json.Marshal(installation.Spec.InstallOptions.Items)
	if err != nil {
		return logic.InstallRequest{}, logic.InstallExecution{}, err
	}
	if err := json.Unmarshal(data, &options); err != nil {
		return logic.InstallRequest{}, logic.InstallExecution{}, err
	}
	// Retain the legacy Bootstrap Helm values only on an explicitly supplied root option.
	for idx := range options {
		option := &options[idx]
		if option.Identifie == installation.Spec.Artifact.Identifie && len(installation.Spec.InstallOptions.HelmValues) > 0 {
			values := maps.Clone(installation.Spec.InstallOptions.HelmValues)
			maps.Copy(values, option.HelmValues)
			option.HelmValues = values
		}
	}
	request := logic.InstallRequest{}
	if installation.Spec.Request != nil {
		data, err := json.Marshal(installation.Spec.Request)
		if err != nil {
			return logic.InstallRequest{}, logic.InstallExecution{}, err
		}
		if err := json.Unmarshal(data, &request); err != nil {
			return logic.InstallRequest{}, logic.InstallExecution{}, err
		}
	}
	request.Manager = installation.Spec.Manager.DeepCopy()
	request.Namespace = targetNamespace(installation)
	request.ReleaseName = installation.Spec.Target.ReleaseName
	request.RepoUrl = installation.Spec.Artifact.Source
	request.InstallOptions = options
	request.CRDApprovalDigest = installation.Spec.CRDApprovalDigest
	request.TargetUsername = ""
	request.BuyerConsoleUID = installation.Spec.BuyerConsoleUID
	request.ThirdpartyCDToken = cdToken
	request.RegistryAuth = registryAuth
	var sdk *k8s.Sdk
	if i.sdk != nil {
		scopedSDK := *i.sdk
		scopedSDK.Ctx = ctx
		sdk = &scopedSDK
	}
	resource := "bootstrapinstalls"
	if installation.Namespace != "" {
		resource = "installs"
	}
	reference, err := json.Marshal(addon.RecordReference{Resource: resource, Namespace: installation.Namespace, Name: installation.Name, UID: installation.UID})
	if err != nil {
		return logic.InstallRequest{}, logic.InstallExecution{}, err
	}
	execution := logic.InstallExecution{
		SDK: sdk, User: &logic.InstallUser{},
		TargetVersion:   installation.Spec.Artifact.Version,
		RootAnnotations: map[string]string{appliedConfigAnnotation: installConfigurationDigest(installation), addon.RecordAnnotation: string(reference)},
	}
	if ref := installation.Spec.UserRef; ref != nil {
		execution.User.Name, execution.User.UID = ref.Name, ref.UID
	}
	return request, execution, nil
}

func (i *zpkArtifactInstaller) Uninstall(ctx context.Context, installation *installationv1.BootstrapInstallation) error {
	current, err := i.Lookup(ctx, installation)
	if err != nil {
		return err
	}
	if current == nil || current.State == installedArtifactDeleting {
		return nil
	}
	sigClient, err := i.sdk.ToSigClient()
	if err != nil {
		return fmt.Errorf("创建 AppGroup 客户端: %w", err)
	}
	group := &appgroupv1.AppGroup{}
	group.Name = current.Name
	group.Namespace = current.Namespace
	if err := sigClient.Delete(ctx, group); err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("删除 AppGroup %s/%s: %w", current.Namespace, current.Name, err)
	}
	return nil
}

func normalizeIdentifie(value string) string {
	return strings.ReplaceAll(strings.ToLower(strings.TrimSpace(value)), "_", "-")
}

type authorizationError struct{ reason string }

func (e *authorizationError) Error() string { return e.reason }
func isAuthorizationError(err error) bool   { var auth *authorizationError; return errors.As(err, &auth) }

func (i *zpkArtifactInstaller) installCredentials(ctx context.Context, item *installationv1.BootstrapInstallation) (string, string, error) {
	if item.Spec.ThirdpartyCDTokenRef == nil && item.Spec.RegistryAuthRef == nil {
		return "", "", nil
	}
	c, err := i.sdk.ToSigClient()
	if err != nil {
		return "", "", err
	}
	cdToken, err := credentialValue(ctx, c, targetNamespace(item), item.Spec.ThirdpartyCDTokenRef)
	if err != nil {
		return "", "", err
	}
	registryAuth, err := credentialValue(ctx, c, targetNamespace(item), item.Spec.RegistryAuthRef)
	return cdToken, registryAuth, err
}

func credentialValue(ctx context.Context, reader client.Reader, namespace string, ref *corev1.SecretKeySelector) (string, error) {
	if ref == nil {
		return "", nil
	}
	if ref.Name == "" || ref.Key == "" {
		return "", &authorizationError{"凭据引用缺少 name 或 key"}
	}
	secret := &corev1.Secret{}
	if err := reader.Get(ctx, client.ObjectKey{Namespace: namespace, Name: ref.Name}, secret); err != nil {
		return "", &authorizationError{"安装凭据 Secret 不可用"}
	}
	value := secret.Data[ref.Key]
	if len(value) == 0 {
		return "", &authorizationError{"安装凭据 Secret 缺少指定数据"}
	}
	return string(value), nil
}

func safeSourceError(err error) error {
	var auth *logic.InstallAuthorizationError
	if errors.As(err, &auth) {
		return &authorizationError{auth.Error()}
	}
	if isAuthorizationError(err) {
		return err
	}
	return &authorizationError{"制品访问失败，请检查来源、购买权益和版本授权；详细原因见服务日志"}
}
