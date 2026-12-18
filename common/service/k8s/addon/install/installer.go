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
	batchv1 "k8s.io/api/batch/v1"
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
	installedArtifactInstalling  installedArtifactState = "Installing"
	installedArtifactJobsMissing installedArtifactState = "JobsMissing"
	installedArtifactReady       installedArtifactState = "Ready"
	installedArtifactFailed      installedArtifactState = "Failed"
	installedArtifactDeleting    installedArtifactState = "Deleting"
)

var (
	errArtifactAlreadyExists = errors.New("artifact already exists")
	errArtifactDeleting      = errors.New("artifact is deleting")
)

type installedArtifact struct {
	ReleaseName string
	Name        string
	Namespace   string
	Identifie   string
	Version     string
	State       installedArtifactState
}

func (a *installedArtifact) reference() installationv1.ArtifactAppGroupStatus {
	return installationv1.ArtifactAppGroupStatus{Name: a.Name, Namespace: a.Namespace, ReleaseName: a.ReleaseName}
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
	return lookupArtifact(ctx, sigClient, installation)
}

func lookupArtifact(ctx context.Context, reader client.Reader, installation *installationv1.BootstrapInstallation) (*installedArtifact, error) {
	group, err := readArtifactGroup(ctx, reader, installation)
	if err != nil {
		return nil, err
	}
	if group == nil {
		return nil, nil
	}
	state := appGroupArtifactState(group)
	if state == installedArtifactInstalling && group.Status.Install.Phase == appgroupv1.StatusUnknown {
		missing, err := missingInstallJobs(ctx, reader, installation, group.Status.Install)
		if err != nil {
			return nil, err
		}
		if missing {
			state = installedArtifactJobsMissing
		}
	}
	namespace := group.Labels[appgroupv1.NamespaceLabel]
	return &installedArtifact{
		Name:        group.Name,
		Namespace:   namespace,
		ReleaseName: appgroupv1.LogicalName(namespace, group.Name),
		Identifie:   group.Spec.Identifie,
		Version:     group.Status.Install.Version,
		State:       state,
	}, nil
}

// A missing Job leaves deployment status unknown. Confirm every unfinished
// Job against the live API before resubmitting a failed attempt. A fresh
// attempt may still be between writing the AppGroup and creating its Job.
func missingInstallJobs(ctx context.Context, reader client.Reader, item *installationv1.BootstrapInstallation, status appgroupv1.InstallStatus) (bool, error) {
	st := item.Status
	switch st.Phase {
	case installationv1.BootstrapPhaseFailed:
		if st.ObservedGeneration == item.Generation {
			return false, nil
		}
	case installationv1.BootstrapPhasePending, installationv1.BootstrapPhaseBlocked:
		if st.ObservedGeneration == item.Generation && st.Reason != "ConfigurationChanged" {
			return false, nil
		}
	default:
		return false, nil
	}
	missing := false
	for _, deploy := range status.Items {
		for _, resource := range deploy.Resources {
			if !resource.IsWorkLoad() || resource.Phase == appgroupv1.StatusDeployed {
				continue
			}
			if resource.Kind != "Job" || resource.ApiVersion != "batch/v1" || resource.Phase != appgroupv1.StatusUnknown || resource.Name == "" {
				return false, nil
			}
			key := client.ObjectKey{Namespace: resource.Namespace, Name: resource.Name}
			if key.Namespace == "" {
				key.Namespace = targetNamespace(item)
			}
			if err := reader.Get(ctx, key, &batchv1.Job{}); !apierrors.IsNotFound(err) {
				return false, err
			}
			missing = true
		}
	}
	return missing, nil
}

// Only use the requested release before ZPK has resolved the actual instance.
func artifactGroupKey(item *installationv1.BootstrapInstallation) client.ObjectKey {
	ref := item.Status.AppGroup
	if ref.Name != "" {
		return client.ObjectKey{Name: ref.Name}
	}
	release := ref.ReleaseName
	if release == "" {
		release = item.Spec.Target.ReleaseName
	}
	return appgroupv1.ClusterKey(targetNamespace(item), release)
}

func readArtifactGroup(ctx context.Context, reader client.Reader, item *installationv1.BootstrapInstallation) (*appgroupv1.AppGroup, error) {
	group := &appgroupv1.AppGroup{}
	if err := reader.Get(ctx, artifactGroupKey(item), group); err != nil {
		return nil, client.IgnoreNotFound(err)
	}
	if err := group.CheckNamespace(targetNamespace(item)); err != nil {
		return nil, err
	}
	return group, nil
}

func findArtifactGroup(ctx context.Context, reader client.Reader, item *installationv1.BootstrapInstallation) (*appgroupv1.AppGroup, error) {
	group, err := readArtifactGroup(ctx, reader, item)
	if err != nil || group == nil {
		return nil, err
	}
	return group.LogicalCopy(), nil
}

func appGroupArtifactState(group *appgroupv1.AppGroup) installedArtifactState {
	switch {
	case !group.DeletionTimestamp.IsZero():
		return installedArtifactDeleting
	case group.Status.Install.Phase == appgroupv1.StatusFailed || group.Status.Install.ComputeDeployIsFailed():
		return installedArtifactFailed
	// Deployment completion is independent of runtime workload readiness.
	case group.Status.Install.Phase == appgroupv1.StatusDeployed:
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
	target.Spec.Target.ReleaseName = current.ReleaseName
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
		installation.Status.AppGroup = installationv1.ArtifactAppGroupStatus{ReleaseName: result.ReleaseName, Namespace: result.Namespace}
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
	if err := sigClient.Get(ctx, appgroupv1.ClusterKey(result.Namespace, result.ReleaseName), group); err != nil {
		return err
	}
	if err := group.CheckNamespace(result.Namespace); err != nil {
		return err
	}
	installation.Status.AppGroup.Name = group.Name
	if !newInstall && group.Spec.Source != "addon" {
		return nil
	}
	base := group.DeepCopy()
	group.Spec.Source = "addon"
	if group.Spec.Addon == nil {
		group.Spec.Addon = &appgroupv1.AddonInfo{
			Type: group.Labels[appgroupv1.AddonTypeLabel], Name: group.Spec.Identifie,
			Title: group.Spec.Info.Title, Description: group.Spec.Info.Description, IconURL: group.Spec.Info.Icon,
		}
	}
	group.Spec.Addon.RepoURL = installation.Spec.Artifact.Source
	return sigClient.Patch(ctx, group, client.MergeFromWithOptions(base, client.MergeFromWithOptimisticLock{}))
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
	reference, err := json.Marshal(recordReference(installation))
	if err != nil {
		return logic.InstallRequest{}, logic.InstallExecution{}, err
	}
	execution := logic.InstallExecution{
		SDK: sdk, User: &logic.InstallUser{},
		TargetVersion:   installation.Spec.Artifact.Version,
		RootAnnotations: map[string]string{addon.RecordAnnotation: string(reference)},
	}
	if spec := installation.Spec.Request; spec != nil && spec.Scheduling != nil {
		execution.AppGroupResources = spec.Scheduling.ResourceLimits.Resources.DeepCopy()
	}
	if ref := installation.Spec.UserRef; ref != nil {
		execution.User.Name, execution.User.UID = ref.Name, ref.UID
	}
	return request, execution, nil
}

func (i *zpkArtifactInstaller) Uninstall(ctx context.Context, installation *installationv1.BootstrapInstallation) error {
	sigClient, err := i.sdk.ToSigClient()
	if err != nil {
		return fmt.Errorf("创建 AppGroup 客户端: %w", err)
	}
	return uninstallArtifactGroup(ctx, sigClient, installation)
}

func uninstallArtifactGroup(ctx context.Context, c client.Client, installation *installationv1.BootstrapInstallation) error {
	group, err := readArtifactGroup(ctx, c, installation)
	if err != nil {
		return err
	}
	if group == nil || !group.DeletionTimestamp.IsZero() {
		return nil
	}
	if err := c.Delete(ctx, group, client.Preconditions{UID: &group.UID}); err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("删除 AppGroup %s: %w", group.Name, err)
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
