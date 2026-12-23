package logic

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"

	"github.com/w7panel/w7panel/common/helper"
	groupcontroller "github.com/w7panel/w7panel/common/service/k8s/appgroup"
	addon "github.com/w7panel/w7panel/k8s/pkg/apis/addon/v1alpha1"
	appgroup "github.com/w7panel/w7panel/k8s/pkg/apis/appgroup/v1alpha1"
	bootstrap "github.com/w7panel/w7panel/k8s/pkg/apis/bootstrapinstallation/v1alpha1"
	installapi "github.com/w7panel/w7panel/k8s/pkg/apis/zpkinstall/v1alpha1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// A failed first submission can be retried before the controller has observed
// the Install. Never release a migration or an already managed Install here.
func awaitingFirstCredentials(record *installapi.Install) bool {
	_, migrated := record.Annotations[addon.Group+"/migrated-from"]
	return record.Annotations[addon.MigrationHold] == "true" && !migrated &&
		record.Spec.RetryNonce != "" && record.Spec.RegistryAuthRef == nil && record.Spec.ThirdpartyCDTokenRef == nil &&
		record.Status.ObservedGeneration == 0 && !slices.Contains(record.Finalizers, addon.Finalizer)
}

// Use the same target as the Addon controller, including before its first receipt.
func checkInstallationTarget(namespace, groupName, release string, ref addon.AppGroupReference) error {
	if (ref.Namespace != "" && ref.Namespace != namespace) ||
		groupcontroller.InstallationGroupKey(namespace, release, ref).Name != groupName {
		return errors.New("安装声明与当前应用分组或归属空间不匹配")
	}
	return nil
}

// SaveInstall persists the requested installation. Only the Addon reconciler executes ZPK.
func SaveInstall(ctx context.Context, c client.Client, request InstallRequest, user addon.UserReference) (*installapi.Install, error) {
	request.ReleaseName = strings.ReplaceAll(strings.ToLower(request.ReleaseName), "_", "-")
	if len(validation.IsDNS1123Label(request.ReleaseName)) != 0 {
		return nil, errors.New("安装名称必须是合法的 DNS 标签，最多 63 个字符")
	}
	target := appgroup.ClusterKey(request.Namespace, request.ReleaseName)
	if err := appgroup.ValidateGroupLabel(target.Name); err != nil {
		return nil, err
	}
	if user.Name == "" || user.UID == "" {
		return nil, errors.New("安装用户身份不完整")
	}
	name := request.ReleaseName
	group := &appgroup.AppGroup{}
	err := c.Get(ctx, target, group)
	if err != nil && !apierrors.IsNotFound(err) {
		return nil, err
	}
	if err == nil {
		if err := group.CheckNamespace(request.Namespace); err != nil {
			return nil, err
		}
	}
	var source *addon.RecordReference
	if err == nil && group.Annotations[addon.RecordAnnotation] != "" {
		source = &addon.RecordReference{}
		if json.Unmarshal([]byte(group.Annotations[addon.RecordAnnotation]), source) != nil || source.Resource != "installs" || source.Namespace != request.Namespace || source.Name == "" || source.UID == "" {
			return nil, errors.New("该应用不由当前命名空间的 Install 管理，请通过原安装声明更新")
		}
		name = source.Name
	}
	record := &installapi.Install{}
	err = c.Get(ctx, client.ObjectKey{Namespace: request.Namespace, Name: name}, record)
	fresh := apierrors.IsNotFound(err)
	if err != nil && !fresh {
		return nil, err
	}
	if source != nil && (fresh || record.UID != source.UID) {
		return nil, errors.New("应用关联的安装记录已变化")
	}
	if !fresh {
		if group.Name != "" && source == nil && record.Status.AppGroup.Name == "" {
			return nil, errors.New("无法确认同名安装声明的应用分组")
		}
		if err := checkInstallationTarget(request.Namespace, target.Name, record.Spec.ReleaseName, record.Status.AppGroup); err != nil {
			return nil, err
		}
		if !record.DeletionTimestamp.IsZero() {
			return nil, errors.New("安装记录正在删除")
		}
		if record.Spec.UserRef == nil || *record.Spec.UserRef != user || record.Spec.BuyerConsoleUID != request.BuyerConsoleUID {
			return nil, errors.New("不能覆盖其他用户或购买身份的安装记录")
		}
	}
	data, err := json.Marshal(request)
	if err != nil {
		return nil, err
	}
	var spec installapi.ZpkInstallSpec
	if err := json.Unmarshal(data, &spec); err != nil {
		return nil, err
	}
	spec.UserRef = &user
	spec.UpdatePolicy = "Manual"
	spec.RetryNonce = helper.RandomString(12)
	enabled := true
	spec.Enabled = &enabled
	if !fresh {
		if record.Spec.RepoURL != request.RepoUrl {
			return nil, errors.New("安装记录的制品来源不能修改")
		}
		spec.Scheduling = record.Spec.Scheduling.DeepCopy()
		spec.ReleaseName = record.Spec.ReleaseName
		spec.MaxRetries = record.Spec.MaxRetries
		spec.Version = record.Spec.Version
		spec.UpdatePolicy = record.Spec.UpdatePolicy
	}
	// A new Secret needs the declaration UID. Preparing it is not a request
	// to suspend an existing application with the same release name.
	needsSecret := request.RegistryAuth != "" || request.ThirdpartyCDToken != ""
	if fresh {
		record = &installapi.Install{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: request.Namespace}, Spec: spec}
		if needsSecret {
			record.Annotations = map[string]string{addon.MigrationHold: "true"}
		}
		if err := c.Create(ctx, record); err != nil {
			return nil, err
		}
		if !needsSecret {
			return record, nil
		}
	}
	oldSpec := record.Spec
	waiting := awaitingFirstCredentials(record)
	if waiting && !needsSecret {
		return nil, errors.New("安装凭据尚未保存，请重新提交凭据")
	}
	if !fresh {
		spec.RegistryAuthRef, spec.ThirdpartyCDTokenRef = oldSpec.RegistryAuthRef, oldSpec.ThirdpartyCDTokenRef
	}
	var credential *corev1.Secret
	if needsSecret {
		credential = &corev1.Secret{ObjectMeta: metav1.ObjectMeta{
			GenerateName: "addon-install-", Namespace: request.Namespace,
			OwnerReferences: []metav1.OwnerReference{{APIVersion: "addon.w7panel.com/v1alpha1", Kind: "Install", Name: record.Name, UID: record.UID}},
		}, Type: corev1.SecretTypeOpaque, Data: map[string][]byte{}}
		if request.RegistryAuth != "" {
			credential.Data["registryAuth"] = []byte(request.RegistryAuth)
		}
		if request.ThirdpartyCDToken != "" {
			credential.Data["thirdpartyCDToken"] = []byte(request.ThirdpartyCDToken)
		}
		if err := c.Create(ctx, credential); err != nil {
			return nil, err
		}
		if request.RegistryAuth != "" {
			spec.RegistryAuthRef = &corev1.SecretKeySelector{LocalObjectReference: corev1.LocalObjectReference{Name: credential.Name}, Key: "registryAuth"}
		}
		if request.ThirdpartyCDToken != "" {
			spec.ThirdpartyCDTokenRef = &corev1.SecretKeySelector{LocalObjectReference: corev1.LocalObjectReference{Name: credential.Name}, Key: "thirdpartyCDToken"}
		}
	}
	// Retry metadata-only conflicts from the Addon controller adding its finalizer.
	// Concurrent changes to installation intent must not be overwritten.
	err = retry.RetryOnConflict(retry.DefaultRetry, func() error {
		current := &installapi.Install{}
		if err := c.Get(ctx, client.ObjectKeyFromObject(record), current); err != nil {
			return err
		}
		if current.UID != record.UID || !current.DeletionTimestamp.IsZero() || !reflect.DeepEqual(current.Spec, oldSpec) {
			return errors.New("安装配置已变化，请重新提交")
		}
		if err := checkInstallationTarget(request.Namespace, target.Name, current.Spec.ReleaseName, current.Status.AppGroup); err != nil {
			return err
		}
		// Recheck after each conflict so a concurrent migration stays frozen.
		if waiting && awaitingFirstCredentials(current) {
			delete(current.Annotations, addon.MigrationHold)
		}
		current.Spec = spec
		if err := c.Update(ctx, current); err != nil {
			return err
		}
		record = current
		return nil
	})
	if err != nil {
		// An API timeout may follow an accepted update. Retain the owned Secret so
		// an installation already accepted by Kubernetes still has its credentials.
		return nil, err
	}

	return record, nil
}

// DeleteApplication deletes the source declaration so Addon cannot reinstall it.
// Applications without a source declaration are deleted directly.
func DeleteApplication(ctx context.Context, c client.Client, group *appgroup.AppGroup) error {
	raw := group.Annotations[addon.RecordAnnotation]
	if raw == "" {
		return c.Delete(ctx, group.ClusterCopy(), client.Preconditions{UID: &group.UID})
	}
	var ref addon.RecordReference
	if json.Unmarshal([]byte(raw), &ref) != nil || ref.Name == "" || ref.UID == "" {
		return errors.New("应用的 Addon 来源记录无效")
	}
	var record client.Object
	switch ref.Resource {
	case "installs":
		if ref.Namespace != group.Namespace {
			return errors.New("应用的 Install 命名空间不匹配")
		}
		record = &installapi.Install{}
	case "bootstrapinstalls":
		if ref.Namespace != "" {
			return errors.New("BootstrapInstall 不应包含命名空间")
		}
		record = &bootstrap.BootstrapInstallation{}
	default:
		return errors.New("不支持的 Addon 来源记录")
	}
	if err := c.Get(ctx, client.ObjectKey{Namespace: ref.Namespace, Name: ref.Name}, record); err != nil {
		if apierrors.IsNotFound(err) {
			return c.Delete(ctx, group.ClusterCopy(), client.Preconditions{UID: &group.UID})
		}
		return err
	}
	if record.GetUID() != ref.UID {
		return errors.New("Addon 来源记录 UID 已变化，不能删除")
	}
	var release string
	var receipt addon.AppGroupReference
	switch r := record.(type) {
	case *installapi.Install:
		release, receipt = r.Spec.ReleaseName, r.Status.AppGroup
	case *bootstrap.BootstrapInstallation:
		namespace := r.Spec.Target.Namespace
		if namespace == "" {
			namespace = metav1.NamespaceDefault
		}
		if namespace != group.Namespace {
			return errors.New("应用的 BootstrapInstall 目标空间不匹配")
		}
		release, receipt = r.Spec.Target.ReleaseName, r.Status.AppGroup
	}
	if err := checkInstallationTarget(group.Namespace, group.GroupName(), release, receipt); err != nil {
		return err
	}
	version := record.GetResourceVersion()
	return c.Delete(ctx, record, client.Preconditions{UID: &ref.UID, ResourceVersion: &version})
}
