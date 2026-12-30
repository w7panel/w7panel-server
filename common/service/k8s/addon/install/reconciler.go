package install

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"time"

	addon "github.com/w7panel/w7panel/k8s/pkg/apis/addon/v1alpha1"
	installationv1 "github.com/w7panel/w7panel/k8s/pkg/apis/bootstrapinstallation/v1alpha1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
)

type InstallationReconciler struct {
	client.Client
	recordReader client.Reader
	Scheme       *runtime.Scheme
	installer    artifactInstaller
	kind         recordKind
	slots        *leaseSlots
}

const (
	updateCheckRetryInterval = time.Minute
	autoCheckInterval        = 30 * time.Minute
)

func (r *InstallationReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	result, err := r.reconcile(ctx, req)
	if errors.Is(err, errRecordConflict) {
		// Recompute from the latest declaration. Never replay a stale status or
		// retry the installer inline after a concurrent write.
		ctrl.LoggerFrom(ctx).V(1).Info("安装记录已变更，重新调度", "record", req.NamespacedName)
		return ctrl.Result{RequeueAfter: time.Second}, nil
	}
	return result, err
}

func (r *InstallationReconciler) reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	installation, err := r.loadRecord(ctx, req.NamespacedName)
	if err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if installation.Annotations[addon.MigrationHold] == "true" {
		return ctrl.Result{RequeueAfter: 30 * time.Second}, nil
	}
	if !installation.DeletionTimestamp.IsZero() {
		return r.reconcileDeletion(ctx, installation)
	}
	if !controllerutil.ContainsFinalizer(installation, installationv1.InstallationFinalizer) {
		base := installation.DeepCopy()
		controllerutil.AddFinalizer(installation, installationv1.InstallationFinalizer)
		return ctrl.Result{}, r.patchRecord(ctx, installation, base)
	}
	if err := validateInstallation(installation); err != nil {
		return ctrl.Result{}, r.updateStatus(ctx, installation, installationv1.BootstrapPhaseFailed, "BootstrapInstallation 配置无效: "+err.Error(), nil, true)
	}
	if installation.Spec.Enabled != nil && !*installation.Spec.Enabled {
		return r.reconcileEnabled(ctx, installation, false)
	}
	if installation.Status.SuspendedSpecDigest != "" {
		group, err := findArtifactGroup(ctx, r.liveReader(), installation)
		if err != nil {
			return ctrl.Result{}, err
		}
		if group != nil && group.DeletionTimestamp.IsZero() {
			return r.reconcileGroupEnabled(ctx, installation, group, true)
		}
		if group == nil {
			// The old application was removed while suspended. A fresh install
			// must not replay its saved resources into a replacement group.
			installation.Status.SuspendedSpecDigest = ""
			installation.Status.SuspendedHPAs, installation.Status.SuspendedPods = "", ""
			if err := r.writeRecordStatus(ctx, installation, nil); err != nil {
				return ctrl.Result{}, err
			}
		}
	}
	settings := installationSettings(installation)
	installed, err := r.installer.Lookup(ctx, installation)
	if err != nil {
		return ctrl.Result{}, err
	}
	if installed != nil {
		switch installed.State {
		case installedArtifactDeleting:
			r.releaseOperation(ctx, installation)
			return r.requeueWithStatus(ctx, installation, installationv1.BootstrapPhaseBlocked, "等待对应应用删除完成", 5*time.Second)
		case installedArtifactReady:
			r.releaseOperation(ctx, installation)
			result, err := r.reconcileReadyAppGroup(ctx, installation, installed, settings)
			if err == nil && result.IsZero() && installation.Status.Phase == installationv1.BootstrapPhaseReady {
				// An edit during an in-flight operation needs a second pass even for Manual.
				if installation.Status.Reason == "ConfigurationChanged" {
					result.RequeueAfter = time.Second
				} else if tracksLatest(installation) && installation.Status.Reason != "Resumed" {
					result.RequeueAfter = autoCheckInterval
				}
			}
			return result, err
		case installedArtifactFailed:
			return r.retryFailedAppGroup(ctx, installation, installed, settings)
		case installedArtifactJobsMissing:
			// The AppGroup still exists. Reapply in place even for an interrupted
			// first install, with a fresh execution ID and the usual slot limit.
			r.releaseOperation(ctx, installation)
			if installation.Status.ObservedGeneration != installation.Generation {
				installation.Status.RetryCount = 0
			}
			return r.reconcileAppGroupUpdate(ctx, installation, installed, settings, true)
		case installedArtifactInstalling:
			if installation.Status.Phase == installationv1.BootstrapPhaseFailed {
				// Keep the failure while the previous deployment could still finish.
				return ctrl.Result{RequeueAfter: updateCheckRetryInterval}, nil
			}
			if installation.Status.Phase == installationv1.BootstrapPhaseInstalling && installation.Status.OperationID != "" {
				return r.waitForAppGroup(ctx, installation, settings)
			}
			return r.waitForExistingAppGroup(ctx, installation, installed, settings)
		}
	}
	if installation.Status.Phase == installationv1.BootstrapPhaseInstalling && installation.Status.OperationID != "" {
		return r.waitForAppGroup(ctx, installation, settings)
	}

	if installation.Status.ObservedGeneration != installation.Generation {
		installation.Status.RetryCount = 0
	} else if installation.Status.Phase == installationv1.BootstrapPhaseFailed && installation.Status.RetryCount >= settings.MaxRetries {
		return ctrl.Result{}, nil
	}

	operation := operationID(installation)
	acquired, err := r.slots.acquire(ctx, bootstrapSlotScope, operation, settings.MaxConcurrent, settings.TimeoutPerArtifact)
	if err != nil {
		return ctrl.Result{}, err
	}
	if !acquired {
		return r.requeueWithStatus(ctx, installation, installationv1.BootstrapPhasePending, "等待可用安装并发槽", 5*time.Second)
	}

	now := metav1.Now()
	installation.Status.Phase = installationv1.BootstrapPhaseInstalling
	installation.Status.OperationID = operation
	installation.Status.InstallID = executionID()
	installation.Status.PendingConfigDigest = installConfigurationDigest(installation)
	installation.Status.ObservedGeneration = installation.Generation
	installation.Status.StartedAt = &now
	installation.Status.CompletedAt = nil
	installation.Status.Message = "已提交 ZPK 安装操作"
	if err := r.writeRecordStatus(ctx, installation, nil); err != nil {
		if !apierrors.IsConflict(err) {
			_ = r.slots.release(ctx, operation)
		}
		return ctrl.Result{}, err
	}
	installCtx, cancel := context.WithTimeout(ctx, settings.TimeoutPerArtifact)
	defer cancel()
	submitted := installation.Status.DeepCopy()
	if err := r.installer.Install(installCtx, installation); err != nil {
		_ = r.slots.release(ctx, operation)
		if errors.Is(err, errArtifactAlreadyExists) {
			return r.requeueWithStatus(ctx, installation, installationv1.BootstrapPhasePending, "已检测到对应应用，正在重新确认", time.Second)
		}
		if errors.Is(err, errArtifactDeleting) {
			return r.requeueWithStatus(ctx, installation, installationv1.BootstrapPhaseBlocked, "等待对应应用删除完成", 5*time.Second)
		}
		if isAuthorizationError(err) {
			return r.requeueWithStatus(ctx, installation, installationv1.BootstrapPhaseBlocked, err.Error(), time.Minute)
		}
		return r.retry(ctx, installation, settings, err)
	}
	if !reflect.DeepEqual(*submitted, installation.Status) {
		if err := r.writeRecordStatus(ctx, installation, nil); err != nil {
			return ctrl.Result{}, err
		}
	}
	slog.Info("Bootstrap 应用操作已提交", "installation", installation.Name, "application", installation.Spec.Artifact.Name, "operationID", operation)
	return ctrl.Result{RequeueAfter: 5 * time.Second}, nil
}

func tracksLatest(item *installationv1.BootstrapInstallation) bool {
	version := item.Spec.Artifact.Version
	return (item.Spec.UpdatePolicy == "" || item.Spec.UpdatePolicy == "Auto") && (version == "" || isLatestVersion(version))
}

func (r *InstallationReconciler) reconcileReadyAppGroup(ctx context.Context, installation *installationv1.BootstrapInstallation, installed *installedArtifact, settings effectiveSettings) (ctrl.Result, error) {
	newGeneration := installation.Status.ObservedGeneration != installation.Generation
	configurationChanged := installation.Status.Reason == "ConfigurationChanged"
	current := installConfigurationDigest(installation)
	if digest := installation.Status.AppliedConfigDigest; digest != "" {
		configurationChanged = configurationChanged || !appliedConfigurationMatches(digest, current)
	} else {
		// Before the first successful submission, a changed declaration still needs applying.
		configurationChanged = configurationChanged || newGeneration
	}
	// A pure resume is not an update trigger, including Auto/latest. Keep the
	// reason for this observed generation so status events cannot submit it later.
	if !newGeneration && !configurationChanged && installation.Status.Reason == "Resumed" {
		return ctrl.Result{}, r.updateReadyStatus(ctx, installation, installed, "已恢复停用前的运行配置")
	}
	if newGeneration {
		installation.Status.RetryCount = 0
	}
	policy := installation.Spec.UpdatePolicy
	// Observing this generation consumes first adoption; later reconciles and
	// restarts follow the declared update policy without repeating migration hold.
	if newGeneration && installation.Annotations["addon.w7panel.com/adopt-generation"] == fmt.Sprint(installation.Generation) {
		return ctrl.Result{}, r.updateReadyStatus(ctx, installation, installed, "已接管现有应用，保持当前版本")
	}
	if installation.Status.Phase == installationv1.BootstrapPhaseInstalling {
		// A newer generation received while installing still needs its own application.
		installation.Status.Reason = ""
		if newGeneration {
			installation.Status.Reason = "ConfigurationChanged"
		}
		message := "AppGroup 安装完成"
		if installation.Status.InstalledVersion != "" {
			message = "AppGroup 更新完成"
		}
		if err := r.updateReadyStatus(ctx, installation, installed, message); err != nil {
			return ctrl.Result{}, err
		}
		return ctrl.Result{}, nil
	}
	if installation.Status.Reason == "UpdateTimedOut" && !newGeneration {
		installation.Status.Reason = ""
		return ctrl.Result{}, r.updateReadyStatus(ctx, installation, installed, "AppGroup 已完成部署")
	}
	// A declaration changing only quota does not need a release, download or Helm Job.
	// Explicit versions, retries and ordinary parameters retain their update path.
	version := installation.Spec.Artifact.Version
	if newGeneration && installation.Status.Phase == installationv1.BootstrapPhaseReady &&
		installation.Status.Reason != "VersionUpdatePending" && installation.Status.Reason != "ConfigurationChanged" &&
		(version == "" || compareVersions(version, installed.Version) == 0) &&
		quotaOnlyChange(installation.Status.AppliedConfigDigest, current) {
		if err := r.applyReadyQuota(ctx, installation, installed); err != nil {
			return ctrl.Result{}, err
		}
		installation.Status.AppliedConfigDigest = current
		installation.Status.Reason = ""
		return ctrl.Result{}, r.updateReadyStatus(ctx, installation, installed, "已更新应用组配额")
	}
	pendingUpdate := installation.Status.Reason == "VersionUpdatePending" || configurationChanged
	if !newGeneration && installation.Status.Phase == installationv1.BootstrapPhaseFailed && pendingUpdate && installation.Status.RetryCount >= settings.MaxRetries {
		return ctrl.Result{}, nil
	}
	if policy == "Manual" && !newGeneration && !pendingUpdate {
		return ctrl.Result{}, r.updateReadyStatus(ctx, installation, installed, "应用已安装，等待显式更新")
	}
	if !configurationChanged && !needsArtifactUpdate(installation.Spec.Artifact.Version, installed.Version) {
		if err := r.updateReadyStatus(ctx, installation, installed, fmt.Sprintf("当前已是指定版本 %q", installed.Version)); err != nil {
			return ctrl.Result{}, err
		}
		return ctrl.Result{}, nil
	}
	// Also coalesce already queued events and controller restarts after an unchanged check.
	st := installation.Status
	if !newGeneration && !pendingUpdate && tracksLatest(installation) && st.Phase == installationv1.BootstrapPhaseReady &&
		st.CompletedAt != nil && st.AvailableVersion != "" && st.InstalledVersion == installed.Version {
		if remaining := time.Until(st.CompletedAt.Add(autoCheckInterval)); remaining > 0 {
			return ctrl.Result{RequeueAfter: min(remaining, autoCheckInterval)}, nil
		}
	}
	return r.reconcileAppGroupUpdate(ctx, installation, installed, settings, configurationChanged)
}

// reconcileAppGroupUpdate submits updates for ready applications and explicit
// corrections to failed applications without uninstalling the existing release.
func (r *InstallationReconciler) reconcileAppGroupUpdate(ctx context.Context, installation *installationv1.BootstrapInstallation, installed *installedArtifact, settings effectiveSettings, configurationChanged bool) (ctrl.Result, error) {
	operation := operationID(installation)
	acquired, err := r.slots.acquire(ctx, bootstrapSlotScope, operation, settings.MaxConcurrent, settings.TimeoutPerArtifact)
	if err != nil {
		return ctrl.Result{}, err
	}
	if !acquired {
		return r.requeueWithStatus(ctx, installation, installationv1.BootstrapPhasePending, "等待可用更新并发槽", 5*time.Second)
	}

	now := metav1.Now()
	installation.Status.Phase = installationv1.BootstrapPhaseInstalling
	installation.Status.OperationID = operation
	installation.Status.InstallID = executionID()
	installation.Status.PendingConfigDigest = installConfigurationDigest(installation)
	installation.Status.ObservedGeneration = installation.Generation
	installation.Status.InstalledVersion = installed.Version
	installation.Status.AppGroup = installed.reference()
	installation.Status.StartedAt = &now
	installation.Status.CompletedAt = nil
	installation.Status.Message = fmt.Sprintf("正在更新 AppGroup，当前版本 %q", installed.Version)
	if configurationChanged {
		installation.Status.Reason = "ConfigurationChanged"
	} else {
		installation.Status.Reason = "VersionUpdatePending"
	}
	if err := r.writeRecordStatus(ctx, installation, nil); err != nil {
		if !apierrors.IsConflict(err) {
			_ = r.slots.release(ctx, operation)
		}
		return ctrl.Result{}, err
	}

	upgradeCtx, cancel := context.WithTimeout(ctx, settings.TimeoutPerArtifact)
	defer cancel()
	update, err := r.installer.Upgrade(upgradeCtx, installation, configurationChanged)
	if err != nil {
		_ = r.slots.release(ctx, operation)
		if isAuthorizationError(err) {
			return r.requeueWithStatus(ctx, installation, installationv1.BootstrapPhaseBlocked, err.Error(), time.Minute)
		}
		return r.retry(ctx, installation, settings, fmt.Errorf("更新 AppGroup: %w", err))
	}
	if update == nil {
		r.releaseOperation(ctx, installation)
		return r.requeueWithStatus(ctx, installation, installationv1.BootstrapPhaseReady, "ZPK 未返回更新结果", updateCheckRetryInterval)
	}
	installation.Status.AvailableVersion = update.Version
	if update.Unchanged {
		installation.Status.Reason = ""
		r.releaseOperation(ctx, installation)
		return ctrl.Result{}, r.updateReadyStatus(ctx, installation, installed, fmt.Sprintf("当前已是可用版本 %q", installed.Version))
	}
	installation.Status.Message = fmt.Sprintf("正在将 AppGroup 从版本 %q 更新到 %q", installed.Version, update.Version)
	if err := r.writeRecordStatus(ctx, installation, nil); err != nil {
		return ctrl.Result{}, err
	}
	slog.Info("Bootstrap 应用更新已提交", "installation", installation.Name, "application", installation.Spec.Artifact.Name,
		"currentVersion", installed.Version, "targetVersion", update.Version, "operationID", operation)
	return ctrl.Result{RequeueAfter: 5 * time.Second}, nil
}

func (r *InstallationReconciler) updateReadyStatus(ctx context.Context, installation *installationv1.BootstrapInstallation, installed *installedArtifact, message string) error {
	base := installation.DeepCopy()
	// Never attribute a newer spec to an operation that started on an older generation.
	if installation.Status.Phase == installationv1.BootstrapPhaseInstalling && installation.Status.PendingConfigDigest != "" {
		installation.Status.AppliedConfigDigest = installation.Status.PendingConfigDigest
	}
	installation.Status.PendingConfigDigest = ""
	installation.Status.Phase = installationv1.BootstrapPhaseReady
	installation.Status.ObservedGeneration = installation.Generation
	installation.Status.InstalledVersion = installed.Version
	installation.Status.AppGroup = installed.reference()
	installation.Status.OperationID = ""
	installation.Status.RetryCount = 0
	installation.Status.Message = message
	installation.Status.StartedAt = nil
	if base.Status.Phase != installationv1.BootstrapPhaseReady || installation.Status.CompletedAt == nil || base.Status.InstalledVersion != installed.Version {
		now := metav1.Now()
		installation.Status.CompletedAt = &now
	}
	if reflect.DeepEqual(base.Status, installation.Status) {
		return nil
	}
	return r.writeRecordStatus(ctx, installation, nil)
}

func (r *InstallationReconciler) retryFailedAppGroup(ctx context.Context, installation *installationv1.BootstrapInstallation, installed *installedArtifact, settings effectiveSettings) (ctrl.Result, error) {
	r.releaseOperation(ctx, installation)
	newGeneration := installation.Status.ObservedGeneration != installation.Generation
	if !newGeneration && installation.Status.Reason == "Resumed" {
		return ctrl.Result{}, r.updateStatus(ctx, installation, installationv1.BootstrapPhaseFailed, "已恢复运行配置，应用尚未就绪，请检查工作负载", installed, true)
	}
	if newGeneration {
		// Reapply a corrected declaration even when the failed release already
		// has the requested version; preserve the existing application.
		installation.Status.RetryCount = 0
		return r.reconcileAppGroupUpdate(ctx, installation, installed, settings, true)
	}
	if installation.Status.InstalledVersion != "" {
		// Retry submission errors using the same generation's remaining budget.
		pending := installation.Status.Phase == installationv1.BootstrapPhasePending || installation.Status.Phase == installationv1.BootstrapPhaseBlocked
		configurationChanged := installation.Status.Reason == "ConfigurationChanged"
		if pending && (configurationChanged || installation.Status.Reason == "VersionUpdatePending") {
			return r.reconcileAppGroupUpdate(ctx, installation, installed, settings, configurationChanged)
		}
		return ctrl.Result{}, r.updateStatus(ctx, installation, installationv1.BootstrapPhaseFailed, "更新失败，保留现有应用供检查或恢复", installed, true)
	}
	cause := errors.New("AppGroup 安装失败")
	if installation.Status.RetryCount >= settings.MaxRetries {
		return ctrl.Result{}, r.updateStatus(ctx, installation, installationv1.BootstrapPhaseFailed, cause.Error(), nil, true)
	}
	if err := r.installer.Uninstall(ctx, installation); err != nil {
		return ctrl.Result{}, fmt.Errorf("清理失败的 AppGroup 以便重试: %w", err)
	}
	return r.retry(ctx, installation, settings, cause)
}

func (r *InstallationReconciler) releaseOperation(ctx context.Context, installation *installationv1.BootstrapInstallation) {
	if installation.Status.OperationID != "" && r.slots != nil {
		_ = r.slots.release(ctx, installation.Status.OperationID)
	}
}

func (r *InstallationReconciler) reconcileDeletion(ctx context.Context, installation *installationv1.BootstrapInstallation) (ctrl.Result, error) {
	if !controllerutil.ContainsFinalizer(installation, installationv1.InstallationFinalizer) {
		return ctrl.Result{}, nil
	}
	if err := r.installer.Uninstall(ctx, installation); err != nil {
		return ctrl.Result{RequeueAfter: 30 * time.Second}, err
	}
	current, err := r.installer.Lookup(ctx, installation)
	if err != nil {
		return ctrl.Result{}, err
	}
	if current != nil {
		return ctrl.Result{RequeueAfter: 5 * time.Second}, nil
	}
	if installation.Status.OperationID != "" && r.slots != nil {
		if err := r.slots.release(ctx, installation.Status.OperationID); err != nil {
			return ctrl.Result{RequeueAfter: 5 * time.Second}, fmt.Errorf("释放 Bootstrap 安装并发槽: %w", err)
		}
	}
	base := installation.DeepCopy()
	controllerutil.RemoveFinalizer(installation, installationv1.InstallationFinalizer)
	return ctrl.Result{}, r.patchRecord(ctx, installation, base)
}

func (r *InstallationReconciler) waitForAppGroup(ctx context.Context, installation *installationv1.BootstrapInstallation, settings effectiveSettings) (ctrl.Result, error) {
	if installation.Status.StartedAt != nil && time.Since(installation.Status.StartedAt.Time) > settings.TimeoutPerArtifact {
		_ = r.slots.release(ctx, installation.Status.OperationID)
		if installation.Status.InstalledVersion != "" {
			installation.Status.Reason = "UpdateTimedOut"
			return ctrl.Result{RequeueAfter: 30 * time.Second}, r.updateStatus(ctx, installation, installationv1.BootstrapPhaseFailed, "更新超时，保留现有应用供检查或恢复", nil, true)
		}
		if installation.Status.RetryCount < settings.MaxRetries {
			if err := r.installer.Uninstall(ctx, installation); err != nil {
				return ctrl.Result{}, fmt.Errorf("清理超时的 AppGroup 以便重试: %w", err)
			}
		}
		return r.retry(ctx, installation, settings, fmt.Errorf("等待 AppGroup 部署完成超过 %s", settings.TimeoutPerArtifact))
	}
	_, err := r.slots.acquire(ctx, bootstrapSlotScope, installation.Status.OperationID, settings.MaxConcurrent, settings.TimeoutPerArtifact)
	return ctrl.Result{RequeueAfter: 5 * time.Second}, err
}

func (r *InstallationReconciler) waitForExistingAppGroup(ctx context.Context, installation *installationv1.BootstrapInstallation, installed *installedArtifact, settings effectiveSettings) (ctrl.Result, error) {
	if installation.Status.StartedAt != nil && time.Since(installation.Status.StartedAt.Time) > settings.TimeoutPerArtifact {
		if installation.Status.InstalledVersion != "" {
			installation.Status.Reason = "UpdateTimedOut"
			return ctrl.Result{RequeueAfter: 30 * time.Second}, r.updateStatus(ctx, installation, installationv1.BootstrapPhaseFailed, "更新超时，保留现有应用供检查或恢复", nil, true)
		}
		if installed != nil && installation.Status.RetryCount < settings.MaxRetries {
			if err := r.installer.Uninstall(ctx, installation); err != nil {
				return ctrl.Result{}, fmt.Errorf("清理超时的已有 AppGroup 以便重试: %w", err)
			}
		}
		return r.retry(ctx, installation, settings, fmt.Errorf("等待已有 AppGroup 部署完成超过 %s", settings.TimeoutPerArtifact))
	}
	base := installation.DeepCopy()
	installation.Status.Phase = installationv1.BootstrapPhaseInstalling
	installation.Status.Message = "等待已有 AppGroup 安装完成"
	if base.Status.Phase != installationv1.BootstrapPhaseInstalling || installation.Status.StartedAt == nil {
		now := metav1.Now()
		installation.Status.StartedAt = &now
		installation.Status.CompletedAt = nil
	}
	if !reflect.DeepEqual(base.Status, installation.Status) {
		if err := r.writeRecordStatus(ctx, installation, base); err != nil {
			return ctrl.Result{}, err
		}
	}
	return ctrl.Result{RequeueAfter: 5 * time.Second}, nil
}

func (r *InstallationReconciler) retry(ctx context.Context, installation *installationv1.BootstrapInstallation, settings effectiveSettings, cause error) (ctrl.Result, error) {
	base := installation.DeepCopy()
	installation.Status.PendingConfigDigest = ""
	installation.Status.Message = cause.Error()
	installation.Status.StartedAt = nil
	if installation.Status.RetryCount >= settings.MaxRetries {
		installation.Status.Phase = installationv1.BootstrapPhaseFailed
		now := metav1.Now()
		installation.Status.CompletedAt = &now
	} else {
		installation.Status.RetryCount++
		installation.Status.Phase = installationv1.BootstrapPhasePending
		installation.Status.CompletedAt = nil
	}
	if err := r.writeRecordStatus(ctx, installation, base); err != nil {
		return ctrl.Result{}, err
	}
	if installation.Status.Phase == installationv1.BootstrapPhaseFailed {
		slog.Error("Bootstrap 应用执行失败", "installation", installation.Name, "application", installation.Spec.Artifact.Name, "error", cause)
		return ctrl.Result{RequeueAfter: 30 * time.Second}, nil
	}
	delay := time.Duration(1<<min(installation.Status.RetryCount, 6)) * time.Second
	return ctrl.Result{RequeueAfter: delay}, nil
}

func (r *InstallationReconciler) updateStatus(ctx context.Context, installation *installationv1.BootstrapInstallation, phase installationv1.BootstrapPhase, message string, installed *installedArtifact, complete bool) error {
	base := installation.DeepCopy()
	installation.Status.PendingConfigDigest = ""
	installation.Status.Phase = phase
	installation.Status.Message = message
	if installed != nil {
		installation.Status.InstalledVersion = installed.Version
		installation.Status.AppGroup = installed.reference()
	}
	if complete && (base.Status.Phase != phase || installation.Status.CompletedAt == nil) {
		now := metav1.Now()
		installation.Status.CompletedAt = &now
	}
	if reflect.DeepEqual(base.Status, installation.Status) {
		return nil
	}
	return r.writeRecordStatus(ctx, installation, nil)
}

func (r *InstallationReconciler) requeueWithStatus(ctx context.Context, installation *installationv1.BootstrapInstallation, phase installationv1.BootstrapPhase, message string, after time.Duration) (ctrl.Result, error) {
	if err := r.updateStatus(ctx, installation, phase, message, nil, false); err != nil {
		return ctrl.Result{}, err
	}
	return ctrl.Result{RequeueAfter: after}, nil
}
