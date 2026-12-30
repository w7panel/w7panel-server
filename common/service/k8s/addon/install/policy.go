package install

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/w7panel/w7panel/common/helper"

	installationv1 "github.com/w7panel/w7panel/k8s/pkg/apis/bootstrapinstallation/v1alpha1"
	"golang.org/x/mod/semver"
	"helm.sh/helm/v3/pkg/strvals"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/util/validation"
)

const (
	defaultMaxConcurrent int32 = 3
	defaultMaxRetries    int32 = 3
	bootstrapSlotScope         = "installations"
)

var defaultArtifactTimeout = 10 * time.Minute

type effectiveSettings struct {
	MaxConcurrent      int32
	MaxRetries         int32
	TimeoutPerArtifact time.Duration
}

func installationSettings(installation *installationv1.BootstrapInstallation) effectiveSettings {
	settings := effectiveSettings{MaxConcurrent: defaultMaxConcurrent, MaxRetries: defaultMaxRetries, TimeoutPerArtifact: defaultArtifactTimeout}
	strategy := installation.Spec.Strategy
	if strategy.MaxConcurrent > 0 {
		settings.MaxConcurrent = strategy.MaxConcurrent
	}
	if strategy.MaxRetries != nil {
		settings.MaxRetries = *strategy.MaxRetries
	}
	if strategy.TimeoutPerArtifact.Duration > 0 {
		settings.TimeoutPerArtifact = strategy.TimeoutPerArtifact.Duration
	}
	return settings
}

func effectiveArtifactType(value installationv1.ArtifactType) installationv1.ArtifactType {
	if value == "" {
		return installationv1.ArtifactTypeZPK
	}
	return value
}

func isLatestVersion(version string) bool {
	return strings.EqualFold(strings.TrimSpace(version), "latest")
}

func needsArtifactUpdate(targetVersion, installedVersion string) bool {
	targetVersion = strings.TrimSpace(targetVersion)
	return isLatestVersion(targetVersion) || compareVersions(targetVersion, installedVersion) != 0
}

// installConfigurationDigest excludes lifecycle controls so toggling enabled or
// changing retry policy does not reinstall an otherwise unchanged application.
func installConfigurationDigest(item *installationv1.BootstrapInstallation) string {
	spec := item.Spec.DeepCopy()
	spec.Enabled, spec.UpdatePolicy, spec.CRDApprovalDigest = nil, "", ""
	spec.Manager = nil
	spec.Strategy = installationv1.BootstrapStrategy{}
	spec.Artifact.Version = ""
	spec.Target = installationv1.ArtifactTarget{}
	if request := spec.Request; request != nil {
		request.Enabled, request.UpdatePolicy, request.Version = nil, "", ""
		request.Manager = nil
		request.MaxRetries, request.CRDApprovalDigest = 0, ""
		request.ReleaseName, request.Namespace = "", ""
	}
	// Keep the complete digest first so a saved pre-split digest still matches
	// an unchanged spec. The second identifies changes confined to scheduling.
	full := configurationHash(spec)
	if len(installationResources(item)) == 0 {
		return full
	}
	spec.Scheduling = nil
	if spec.Request != nil {
		spec.Request.Scheduling = nil
	}
	return full + ":" + configurationHash(spec)
}

func configurationHash(spec *installationv1.BootstrapInstallationSpec) string {
	// The typed installation spec contains only JSON-compatible API fields.
	data, _ := json.Marshal(struct {
		Spec    *installationv1.BootstrapInstallationSpec `json:"spec"`
		Request interface{}                               `json:"request,omitempty"`
	}{Spec: spec, Request: spec.Request})
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func appliedConfigurationMatches(applied, current string) bool {
	full, _, _ := strings.Cut(current, ":")
	return applied == current || applied == full
}

func quotaOnlyChange(applied, current string) bool {
	_, next, split := strings.Cut(current, ":")
	if !split || appliedConfigurationMatches(applied, current) {
		return false
	}
	_, previous, split := strings.Cut(applied, ":")
	if !split {
		previous = applied
	}
	return previous == next
}

// suspensionSpecDigest includes the requested version, unlike the configuration
// digest used to distinguish parameter updates from version checks.
func suspensionSpecDigest(item *installationv1.BootstrapInstallation) string {
	data, _ := json.Marshal([]string{installConfigurationDigest(item), item.Spec.Artifact.Version})
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func operationID(installation *installationv1.BootstrapInstallation) string {
	sum := sha256.Sum256([]byte(installation.UID))
	return hex.EncodeToString(sum[:16])
}

// executionID identifies one submitted attempt, including successive latest updates.
func executionID() string { return helper.RandomString(12) }

// targetNamespace keeps namespaced records authoritative and defaults cluster declarations.
func targetNamespace(installation *installationv1.BootstrapInstallation) string {
	if installation.Namespace != "" {
		return installation.Namespace
	}
	if installation.Spec.Target.Namespace != "" {
		return installation.Spec.Target.Namespace
	}
	return "default"
}

// Namespaced Install keeps its quota in Request, included once in the configuration digest.
func installationResources(item *installationv1.BootstrapInstallation) corev1.ResourceList {
	scheduling := item.Spec.Scheduling
	if item.Spec.Request != nil {
		scheduling = item.Spec.Request.Scheduling
	}
	if scheduling == nil {
		return nil
	}
	return scheduling.ResourceLimits.Resources
}

func validateInstallation(installation *installationv1.BootstrapInstallation) error {
	if errs := validation.IsValidLabelValue(installation.Name); len(errs) > 0 {
		return fmt.Errorf("Installation 名称不能作为标签值: %s", strings.Join(errs, ", "))
	}
	if policy := installation.Spec.UpdatePolicy; policy != "" && policy != "Manual" && policy != "Auto" && policy != "Pinned" {
		return errors.New("updatePolicy 必须为 Manual、Auto 或 Pinned")
	}
	if installation.Spec.UpdatePolicy == "Pinned" && (installation.Spec.Artifact.Version == "" || isLatestVersion(installation.Spec.Artifact.Version)) {
		return errors.New("Pinned 策略必须指定固定 version")
	}
	if ref := installation.Spec.UserRef; ref != nil && (ref.Name == "" || ref.UID == "") {
		return errors.New("userRef 必须包含 name 和 uid")
	}
	for name, quantity := range installationResources(installation) {
		if quantity.Sign() < 0 {
			return fmt.Errorf("spec.scheduling.resourceLimits.resources[%s] 不能为负数", name)
		}
	}
	strategy := installation.Spec.Strategy
	settings := installationSettings(installation)
	if strategy.MaxConcurrent < 0 || (strategy.MaxRetries != nil && *strategy.MaxRetries < 0) || strategy.TimeoutPerArtifact.Duration < 0 {
		return errors.New("strategy 中的数值不能为负数")
	}
	if settings.MaxConcurrent > 50 {
		return errors.New("strategy.maxConcurrent 不能大于 50")
	}
	artifact := installation.Spec.Artifact
	if artifact.Name == "" || (artifact.Identifie == "" && installation.Namespace == "") || artifact.Source == "" || installation.Spec.Target.ReleaseName == "" {
		return errors.New("spec.artifact 的 name、identifie、source 以及 spec.target 的 releaseName 均为必填项")
	}
	if effectiveArtifactType(artifact.Type) != installationv1.ArtifactTypeZPK {
		return fmt.Errorf("spec.artifact.type %q 当前不支持，仅 ZPK 执行器已启用", artifact.Type)
	}
	if errs := validation.IsDNS1123Label(artifact.Name); len(errs) > 0 {
		return fmt.Errorf("spec.artifact.name 无效: %s", strings.Join(errs, ", "))
	}
	if errs := validation.IsDNS1123Label(targetNamespace(installation)); len(errs) > 0 {
		return fmt.Errorf("spec.target.namespace 无效: %s", strings.Join(errs, ", "))
	}
	if errs := validation.IsDNS1123Subdomain(installation.Spec.Target.ReleaseName); len(errs) > 0 || len(installation.Spec.Target.ReleaseName) > 53 {
		return fmt.Errorf("spec.target.releaseName 必须是最长 53 字符的 DNS 子域名: %s", strings.Join(errs, ", "))
	}
	if errs := validation.IsValidLabelValue(normalizeIdentifie(artifact.Identifie)); artifact.Identifie != "" && len(errs) > 0 {
		return fmt.Errorf("spec.artifact.identifie 无效: %s", strings.Join(errs, ", "))
	}
	var sourceErr error
	if installation.Namespace == "" {
		sourceErr = validateSource(artifact.Source)
	} else {
		parsed, err := url.Parse(artifact.Source)
		if err != nil {
			sourceErr = err
		} else if parsed.User != nil || parsed.Host == "" || (parsed.Scheme != "https" && parsed.Scheme != "deploy") {
			sourceErr = errors.New("Install source 必须为 HTTPS 或 deploy 地址，且不能包含用户名密码")
		}
	}
	if err := sourceErr; err != nil {
		return fmt.Errorf("spec.artifact.source 无效: %w", err)
	}
	if err := validateHelmValues(installation.Spec.InstallOptions.HelmValues); err != nil {
		return fmt.Errorf("spec.installOptions.helmValues: %w", err)
	}
	return nil
}

func validateHelmValues(values map[string]string) error {
	if len(values) > 100 {
		return errors.New("最多允许 100 个参数")
	}
	for key, value := range values {
		if strings.TrimSpace(key) == "" {
			return errors.New("参数名不能为空")
		}
		if len(key) > 253 || len(value) > 4096 {
			return fmt.Errorf("参数 %q 的名称或值过长", key)
		}
		if err := strvals.ParseInto(key+"="+value, map[string]interface{}{}); err != nil {
			return fmt.Errorf("参数 %q 无效: %w", key, err)
		}
	}
	return nil
}

func validateSource(source string) error {
	parsed, err := url.Parse(source)
	if err != nil {
		return err
	}
	if parsed.Scheme != "https" {
		return errors.New("仅支持 HTTPS ZPK source")
	}
	if parsed.User != nil {
		return errors.New("source 不能包含用户名或密码")
	}
	for key := range parsed.Query() {
		normalized := strings.ToLower(key)
		if strings.Contains(normalized, "token") || strings.Contains(normalized, "password") || strings.Contains(normalized, "secret") || strings.Contains(normalized, "auth") {
			return errors.New("source 不能在查询参数中包含凭据")
		}
	}
	if parsed.Hostname() == "" {
		return errors.New("source 缺少主机名")
	}
	allowed := map[string]struct{}{"zpk.w7.cc": {}, "zpk.fan.b2.sz.w7.com": {}}
	for _, host := range strings.Split(os.Getenv("BOOTSTRAP_ALLOWED_SOURCE_HOSTS"), ",") {
		if host = strings.ToLower(strings.TrimSpace(host)); host != "" {
			allowed[host] = struct{}{}
		}
	}
	if _, ok := allowed[strings.ToLower(parsed.Hostname())]; !ok {
		return fmt.Errorf("主机 %q 不在允许列表", parsed.Hostname())
	}
	return nil
}

func compareVersions(left, right string) int {
	leftSemver, rightSemver := normalizeSemver(left), normalizeSemver(right)
	if semver.IsValid(leftSemver) && semver.IsValid(rightSemver) {
		return semver.Compare(leftSemver, rightSemver)
	}
	return strings.Compare(left, right)
}

func normalizeSemver(version string) string {
	version = strings.TrimSpace(version)
	if version != "" && !strings.HasPrefix(version, "v") {
		return "v" + version
	}
	return version
}
