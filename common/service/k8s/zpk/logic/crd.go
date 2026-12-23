package logic

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"

	helmservice "github.com/w7panel/w7panel/common/service/helm"
	"github.com/w7panel/w7panel/common/service/k8s"
	"github.com/w7panel/w7panel/common/service/k8s/appgroup"
	"github.com/w7panel/w7panel/common/service/k8s/zpk/logic/types"
	appv1 "github.com/w7panel/w7panel/k8s/pkg/apis/appgroup/v1alpha1"
	"helm.sh/helm/v3/pkg/chart"
	"helm.sh/helm/v3/pkg/storage/driver"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

type UpgradeCRDResult struct {
	Names         []string `json:"names"`
	ExistingNames []string `json:"existingNames,omitempty"`
	Digest        string   `json:"digest"`
	Upgrade       bool     `json:"upgrade,omitempty"`
}

// CRDApprovalRequiredError lets background addon controllers request explicit
// approval without exposing remote repository responses or applying CRDs.
type CRDApprovalRequiredError struct {
	Digest string
	Names  []string
}

func (e *CRDApprovalRequiredError) Error() string { return "CRD update requires precheck approval" }

func requireUpgradeCRDApproval(result UpgradeCRDResult, approvedDigest string) error {
	if len(result.Names) == 0 {
		return nil
	}
	if approvedDigest != "" && approvedDigest != result.Digest {
		return errors.New("CRDs changed since precheck; check the upgrade again")
	}
	if len(result.Names) > 0 && approvedDigest == "" {
		return &CRDApprovalRequiredError{Digest: result.Digest, Names: result.Names}
	}
	return nil
}

func validateRootInstallOption(pack *types.ManifestPackage, options []types.InstallOption) error {
	for _, option := range options {
		if option.Identifie == pack.Manifest.Application.Identifie {
			return nil
		}
	}
	return errors.New("root install option is missing")
}

func upgradeChartCRDs(ctx context.Context, sdk *k8s.Sdk, pack *types.ManifestPackage, apps types.Package) (UpgradeCRDResult, map[string]*unstructured.Unstructured, error) {
	if !pack.Manifest.IsHelm() && pack.HelmUrl == "" {
		return UpgradeCRDResult{Names: []string{}}, nil, nil
	}
	config := pack.Manifest.Platform.Helm
	if pack.HelmUrl != "" {
		config.ChartName, config.Repository, config.Version = pack.HelmUrl, "", ""
	}
	chart, err := LocateChartByHelmZpk(config.Repository, config.ChartName, pack.ZipUrl, config.Version)
	if err != nil {
		return UpgradeCRDResult{}, nil, err
	}
	assignments := helmSetAssignments(apps.Root, "", []string{"HELM_ATOMIC", "DOMAIN_URL"}, false)
	for _, child := range apps.Children {
		prefix := strings.ReplaceAll(child.Manifest.Application.Identifie, "_", "-") + "."
		assignments = append(assignments, helmSetAssignments(child, prefix, []string{"HELM_ATOMIC"}, true)...)
	}
	crds, err := upgradeCRDsFromChart(chart, assignments)
	if err != nil {
		return UpgradeCRDResult{}, nil, err
	}
	names, err := helmservice.ChangedCRDs(ctx, sdk, crds)
	if err != nil {
		return UpgradeCRDResult{}, nil, err
	}
	// Keep the CRD digest even without changes so Upgrade knows this Chart was checked.
	digest, err := helmservice.CRDDigest(crds)
	return UpgradeCRDResult{Names: names, Digest: digest}, crds, err
}

func upgradeCRDsFromChart(ch *chart.Chart, assignments []string) (map[string]*unstructured.Unstructured, error) {
	if err := helmservice.ProcessChartDependencies(ch, assignments, nil); err != nil {
		return nil, err
	}
	return helmservice.ChartCRDs(ch)
}

// CheckUpgradeCRDs resolves the same remote artifact that installation uses.
func CheckUpgradeCRDs(ctx context.Context, sdk *k8s.Sdk, panelToken string, params InstallRequest) (UpgradeCRDResult, error) {
	return checkChartCRDs(ctx, sdk, panelToken, params, true)
}

func CheckInstallCRDs(ctx context.Context, sdk *k8s.Sdk, panelToken string, params InstallRequest) (UpgradeCRDResult, error) {
	return checkChartCRDs(ctx, sdk, panelToken, params, false)
}

func checkChartCRDs(ctx context.Context, sdk *k8s.Sdk, panelToken string, params InstallRequest, upgrade bool) (UpgradeCRDResult, error) {
	params.IngressHost = normalizeInstallIngressHost(params.IngressHost)
	params.ReleaseName = strings.ReplaceAll(strings.ToLower(params.ReleaseName), "_", "-")
	var currentVersion string
	if upgrade {
		group, err := appGroupForUpgrade(sdk, params.Namespace, params.ReleaseName)
		if err != nil {
			return UpgradeCRDResult{}, err
		}
		currentVersion = group.Status.Install.Version
	}
	repo := NewRepo(params.RepoUrl, params.ThirdpartyCDToken, "")
	repo.SetRegistryAuth(params.RegistryAuth)
	repo.SetDomain(installRequestDomain(params))
	repo.SetPanelToken(panelToken)
	repo.SetAppIdentify(appv1.ClusterName(params.Namespace, params.ReleaseName))
	repo.SetReinstall(params.Reinstall)
	repo.SetUpgrade(upgrade)
	repo.SetCurVersion(currentVersion)
	pack, err := repo.Load()
	if err != nil {
		return UpgradeCRDResult{}, err
	}
	if !upgrade && pack.Manifest.IsOnce() {
		name := strings.ToLower(strings.ReplaceAll(pack.Manifest.Application.Identifie, "_", "-"))
		version, installed, err := installedHelmVersion(sdk, name, params.Namespace)
		if err != nil {
			return UpgradeCRDResult{}, err
		}
		if installed {
			upgrade = true
			repo.SetUpgrade(true)
			repo.SetCurVersion(version)
			pack, err = repo.Load()
			if err != nil {
				return UpgradeCRDResult{}, err
			}
		}
	}
	if !upgrade && !pack.Manifest.IsHelm() && pack.HelmUrl == "" {
		return UpgradeCRDResult{Names: []string{}}, nil
	}
	if err := validateRootInstallOption(pack, params.InstallOptions); err != nil {
		return UpgradeCRDResult{}, err
	}
	if err := prepareInstallDomainGroups(pack, &params); err != nil {
		return UpgradeCRDResult{}, err
	}
	releaseName := params.ReleaseName
	if pack.Manifest.IsOnce() {
		releaseName = strings.ToLower(strings.ReplaceAll(pack.Manifest.Application.Identifie, "_", "-"))
	}
	if repo.IsConsole {
		preinstall, err := repo.PreInstall(params.ReleaseName)
		if err != nil {
			return UpgradeCRDResult{}, err
		}
		releaseName = preinstall.ReleaseName
		pack.ZipUrl = preinstall.ZipURL
	} else if params.IsTrandition {
		pack.ZipUrl = params.ZipUrl
	}
	namespace := params.Namespace
	if pack.Manifest.IsHelm() && pack.Manifest.GetHelmNamespce() != "" {
		namespace = pack.Manifest.GetHelmNamespce()
	}
	primaryDomain := primaryInstallDomain(pack.Manifest.Application.Identifie, params)
	apps := types.NewPackage(pack, params.InstallOptions, releaseName, "crd-check", namespace,
		primaryDomain.Host, params.IngressSeletorName, params.IngressClassName)
	result, crds, err := upgradeChartCRDs(ctx, sdk, pack, apps)
	result.Upgrade = upgrade
	if err != nil || upgrade || len(crds) == 0 {
		return result, err
	}
	result.Names, err = helmservice.MissingCRDs(ctx, sdk, crds)
	if err == nil {
		result.ExistingNames = existingCRDNames(crds, result.Names)
	}
	return result, err
}

func installedHelmVersion(sdk *k8s.Sdk, name, namespace string) (string, bool, error) {
	secrets, err := sdk.ClientSet.CoreV1().Secrets(namespace).List(context.Background(), metav1.ListOptions{LabelSelector: "owner=helm,name=" + name})
	if apierrors.IsNotFound(err) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	if len(secrets.Items) == 0 {
		return "", false, nil
	}
	release, err := helmservice.NewHelm(sdk).Info(name, namespace)
	if errors.Is(err, driver.ErrReleaseNotFound) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	if release.Chart == nil || release.Chart.Metadata == nil {
		return "", true, nil
	}
	return release.Chart.Metadata.Version, true, nil
}

func existingCRDNames(crds map[string]*unstructured.Unstructured, missing []string) []string {
	missingSet := make(map[string]bool, len(missing))
	for _, name := range missing {
		missingSet[name] = true
	}
	existing := make([]string, 0, len(crds)-len(missing))
	for name := range crds {
		if !missingSet[name] {
			existing = append(existing, name)
		}
	}
	sort.Strings(existing)
	return existing
}

func appGroupForUpgrade(sdk *k8s.Sdk, namespace, name string) (*appv1.AppGroup, error) {
	group, err := appgroup.GetAppgroupUseSdk(name, namespace, sdk)
	if err != nil {
		return nil, fmt.Errorf("application %s is not installed: %w", name, err)
	}
	return group, nil
}
