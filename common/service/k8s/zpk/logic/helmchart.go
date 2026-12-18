package logic

import (
	"bytes"
	"context"
	stdjson "encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/samber/lo"
	"github.com/w7panel/w7panel/common/helper"
	helmservice "github.com/w7panel/w7panel/common/service/helm"
	"github.com/w7panel/w7panel/common/service/k8s/higress"
	"github.com/w7panel/w7panel/common/service/k8s/microapp"
	helm "github.com/w7panel/w7panel/common/service/k8s/zpk"
	"github.com/w7panel/w7panel/common/service/k8s/zpk/logic/types"
	zpktypes "github.com/w7panel/w7panel/common/service/k8s/zpk/logic/types"
	v1alpha1 "github.com/w7panel/w7panel/k8s/pkg/apis/appgroup/v1alpha1"
	"helm.sh/helm/v3/pkg/chart"
	"helm.sh/helm/v3/pkg/chart/loader"
	"helm.sh/helm/v3/pkg/cli"
	"helm.sh/helm/v3/pkg/cli/values"
	"helm.sh/helm/v3/pkg/getter"
	"helm.sh/helm/v3/pkg/registry"
	batchv1 "k8s.io/api/batch/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/serializer/json"
	yaml "sigs.k8s.io/yaml/goyaml.v3"
	// applyv1 "k8s.io/client-go/applyconfigurations/core/v1"
	// appsv1 "k8s.io/client-go/applyconfigurations/apps/v1"
)

func LocateChartByHelmZpk(repository, chartName, zipurl, version string) (*chart.Chart, error) {
	if repository == "" && chartName == "" {
		loader := helm.NewZipHelmChartLoader(zipurl)
		return loader.Load()
	} else {
		return LocateChartByHelm(repository, chartName, version)
	}
}

func LocateChartByHelm(respo, chartName, version string) (*chart.Chart, error) {
	client, err := registry.NewClient(registry.ClientOptPlainHTTP())
	if err != nil {
		return nil, err
	}
	return helmservice.LocateChart(respo, chartName, true, client, version)
}

type HelmChart struct {
	zpktypes.Package
	zpktypes.ShellType
}

func NewHelmChart(pack zpktypes.Package, shellType zpktypes.ShellType) *HelmChart {
	return &HelmChart{
		pack,
		shellType,
	}
}

func (h *HelmChart) toChartMetaYaml() ([]byte, error) {
	return yaml.Marshal(h.Package.PackageChartMetadata)
}

func (h *HelmChart) GetValues() (map[string]interface{}, error) {
	settings := cli.New()
	optValues := &values.Options{}
	for _, params := range h.Root.Manifest.Platform.StartParams {
		optValues.Values = append(optValues.Values, params.Name+"="+escapeHelmValue(params.ValuesText))
	}
	keys := make([]string, 0, len(h.Root.HelmValues))
	for key := range h.Root.HelmValues {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		optValues.Values = append(optValues.Values, key+"="+escapeHelmValue(h.Root.HelmValues[key]))
	}
	// for _, env := range h.Root.Manifest.Platform.Container.Env {
	// 	optValues.Values = append(optValues.Values, env.Name+"="+env.Value)
	// }

	for key, value := range h.Root.DomainGroupValues() {
		optValues.Values = append(optValues.Values, key+"="+escapeHelmValue(value))
	}
	provider := getter.All(settings)
	vals, err := optValues.MergeValues(provider)
	if err != nil {
		return nil, err
	}
	return vals, nil
}

// 废弃
func (h *HelmChart) ToHelmChart() (*chart.Chart, error) {

	if h.Package.IsHelm() {
		return h.helmChart()
	}
	_, chart, err := h.convertManifestToChart()
	return chart, err
}

func (h *HelmChart) ToHelmChartWithGroup() (*v1alpha1.AppGroup, *chart.Chart, error) {
	return h.convertManifestToChart()
}

func fillHelmSet(packageApp *types.PackageApp, childName string, ignore []string, fillfullName bool) string {
	set := ""
	for _, assignment := range helmSetAssignments(packageApp, childName, ignore, fillfullName) {
		set += " --set " + shellQuote(assignment)
	}
	return set
}

func helmSetAssignments(packageApp *types.PackageApp, childName string, ignore []string, fillfullName bool) []string {
	assignments := []string{}
	for _, params := range packageApp.Manifest.Platform.StartParams {
		if lo.Contains(ignore, params.Name) {
			continue
		}
		assignments = append(assignments, childName+params.Name+"="+escapeHelmValue(params.ValuesText))
	}
	for _, env := range packageApp.Manifest.Platform.Container.Env {
		assignments = append(assignments, childName+env.Name+"="+escapeHelmValue(env.Value))
	}
	keys := make([]string, 0, len(packageApp.HelmValues))
	for key := range packageApp.HelmValues {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		assignments = append(assignments, childName+key+"="+escapeHelmValue(packageApp.HelmValues[key]))
	}

	if packageApp.PvcName != "" {
		assignments = append(assignments, childName+"PVC_NAME="+packageApp.PvcName)
	}

	assignments = append(assignments, "replicas="+strconv.Itoa(int(packageApp.Replicas)))
	if fillfullName {
		assignments = append(assignments, childName+"fullnameOverride="+packageApp.GetName())
	}
	domainValues := packageApp.DomainGroupValues()
	for _, key := range sortedDomainValueKeys(domainValues) {
		assignments = append(assignments, childName+key+"="+escapeHelmValue(domainValues[key]))
	}
	return assignments
}

func sortedDomainValueKeys(values map[string]string) []string {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

// escapeHelmValue keeps one literal value through Helm strvals parsing.
func escapeHelmValue(value string) string {
	return strings.NewReplacer("\\", "\\\\", ",", "\\,", "{", "\\{", "}", "\\}").Replace(value)
}

func shellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "'\"'\"'") + "'"
}
func toHelmInstallJob(packageApp *types.PackageApp, children []*types.PackageApp) *batchv1.Job {
	// releaseName := packageApp.GetReleaseName()
	releaseName := packageApp.GetReleaseName()
	// if !packageApp.IsHelm() {
	// packageApp.Manifest.Platform.Helm.ChartName = packageApp.HelmUrl
	// }
	if packageApp.HelmUrl != "" {
		packageApp.Manifest.Platform.Helm.ChartName = packageApp.HelmUrl //统一使用新的helmUrl
		packageApp.Manifest.Platform.Helm.Repository = ""                //
		packageApp.Manifest.Platform.Helm.Version = ""                   //

	}
	helmConfig := packageApp.Manifest.Platform.Helm
	labels := packageApp.GetLabels()
	repo, version := helper.SelfImageInfo()
	// anno := packageApp.GetAnnotations()
	panelAccessToken := ""
	panelToken := ""
	if packageApp.K8sToken != nil {
		panelToken = packageApp.K8sToken.GetToken()
		replace, err := microapp.NewMicroAppReplace(panelToken)
		if err == nil {
			accessToken, err := replace.GetAccessToken(context.Background())
			if err == nil {
				panelAccessToken = accessToken
			}
		}
	}

	shellCmd := "/ko-app/w7panel helmgo --chartName=" + shellQuote(helmConfig.ChartName) + " --namespace=" + shellQuote(packageApp.Namespace) + " --repository=" + shellQuote(helmConfig.Repository) + " --zipUrl=" + shellQuote(packageApp.ZipUrl) + " --releaseName=" + shellQuote(releaseName)
	if packageApp.ChartApprovalDigest != "" {
		shellCmd += " --chartApprovalDigest=" + shellQuote(packageApp.ChartApprovalDigest)
	}
	autoSSLHosts := packageApp.AutoSSLHosts()
	for _, child := range children {
		autoSSLHosts = append(autoSSLHosts, child.AutoSSLHosts()...)
	}
	if len(autoSSLHosts) > 0 {
		shellCmd += " --auto-ssl-hosts=" + shellQuote(strings.Join(autoSSLHosts, ","))
	}
	if len(packageApp.IngressDNSGrants) > 0 {
		// HelmGrant only contains strings, so marshaling cannot fail.
		grants, _ := stdjson.Marshal(packageApp.IngressDNSGrants)
		shellCmd += " --ingress-dns-grants=" + shellQuote(string(grants))
	}
	setArg := func(key, value string) { shellCmd += " --set " + shellQuote(key+"="+value) }
	setArg("global.panel.image", helper.SelfImage())
	setArg("global.panel.thirdPartyCDToken", packageApp.ThirdpartyCDToken)
	setArg("global.panel.installId", packageApp.InstallId)
	setArg("global.panel.panelAccessToken", panelAccessToken)
	setArg("global.panel.innerUrl", helper.PanelInnerUrl())
	setArg("global.panel.panelToken", panelToken)
	setArg("global.panel.panelRealToken", packageApp.RealToken)
	setArg("global.panel.serviceAccountName", packageApp.ServiceAccountName)
	setArg("global.panel.userName", packageApp.UserName)
	setArg("global.panel.imageRepo", repo)
	setArg("global.panel.version", version)
	setArg("global.panel.panelUrl", packageApp.PanelUrl)
	domainURL := packageApp.IngressHost
	domainParam := packageApp.GetKey("DOMAIN_URL")
	if strings.TrimSpace(domainParam.ModuleName) != "" {
		domainURL = domainParam.ValuesText
	}
	setArg("DOMAIN_URL", domainURL)
	atomic := false
	set := fillHelmSet(packageApp, "", []string{"HELM_ATOMIC", "DOMAIN_URL"}, false) //pvc 站点管理 会新建一个名字出来

	// Both Helm and native artifacts can declare child installation options.
	for _, child := range children {
		cname := strings.ReplaceAll(child.Manifest.Application.Identifie, "_", "-")
		// Child values have their own prefix; preserve their resolved domain.
		set += fillHelmSet(child, cname+".", []string{"HELM_ATOMIC"}, true)
	}
	if !packageApp.IsHelm() {

		if packageApp.IngressHost != "" {
			setArg("ingressHost", packageApp.IngressHost)
			// shellCmd += " --set DOMAIN_URL=" + (packageApp.IngressHost)
		}
		if packageApp.IngressClassName != "" {
			setArg("ingressClassName", packageApp.IngressClassName)
		}
		if packageApp.IngressForceHttps {
			setArg("ingressForceHttps", helper.BoolToString(packageApp.IngressForceHttps))
		}

		if packageApp.IngressSeletorName != "" {
			setArg("ingressSelectorName", packageApp.IngressSeletorName)
		}
		// if packageApp.GetVolumeMounts() != nil && len(packageApp.GetVolumeMounts()) > 0 {
		// 	jsonstr, err := helper.ToJson(packageApp.GetVolumeMounts())
		// 	if err != nil {
		// 		slog.Error("helm install job", "error", err)
		// 	} else {
		// 		shellCmd += " --set-json 'volumeMounts=" + jsonstr + "'"
		// 	}
		// }
		// if packageApp.GetVolumes() != nil && len(packageApp.GetVolumes()) > 0 {
		// 	jsonstr, err := helper.ToJson(packageApp.GetVolumes())
		// 	if err != nil {
		// 		slog.Error("helm install job", "error", err)
		// 	} else {
		// 		shellCmd += " --set-json 'volumes=" + jsonstr + "'"
		// 	}
		// }
		setArg("backend_identifier", packageApp.GetName())
		setArg("backend_identifie", packageApp.GetName())
	}

	for _, env := range packageApp.Manifest.Platform.Container.Env {
		if (env.Name == "HELM_ATOMIC") && env.Value == "true" {
			atomic = true
		}
	}

	if atomic {
		shellCmd += " --atomic"
	}
	labelstr := ""
	for k, v := range labels {
		labelstr += " --labels " + k + "='" + v + "'"
	}
	annostr := ""
	// for k, v := range anno {
	// 	// 注解字段异常导致安装失败
	// 	// if v == "" || k == "" {
	// 	// 	continue
	// 	// }
	// 	if k == "w7.cc/shells" { //临时处理
	// 		continue
	// 	}
	// 	// annostr += " --anno " + k + "=\"" + v + "\"" //helm 安装anno
	// }
	if len(set) > 0 {
		shellCmd += set
	}
	if len(labelstr) > 0 {
		shellCmd += labelstr
	}
	if len(annostr) > 0 {
		shellCmd += annostr
	}
	if len(helmConfig.Version) > 0 {
		shellCmd += " --version=" + shellQuote(helmConfig.Version)
	}
	shell := &types.Shell{
		Title: "helm安装" + packageApp.GetTitle(),
		Type:  "helm",
		Shell: shellCmd,
	}
	slog.Debug("helm install job created", "releaseName", releaseName)
	job := helm.ToHelmShellJob(packageApp, shell)
	return job
}

// +Declared
func (h *HelmChart) helmChart() (*chart.Chart, error) {
	helmConfig := h.Package.GetHelm()
	if helmConfig.Repository == "" && helmConfig.ChartName == "" {
		loader := helm.NewZipHelmChartLoader(h.Package.Root.ZipUrl)
		return loader.Load()
	} else {
		client, err := registry.NewClient(registry.ClientOptPlainHTTP())
		if err != nil {
			return nil, err
		}
		return helmservice.LocateChart(helmConfig.Repository, helmConfig.ChartName, true, client, helmConfig.Version)
	}
}

func (h *HelmChart) convertManifestToChart() (*v1alpha1.AppGroup, *chart.Chart, error) {
	var files []*loader.BufferedFile
	chartYaml, err := h.toChartMetaYaml()
	if err != nil {
		return nil, nil, err
	}
	files = append(files, &loader.BufferedFile{Name: "Chart.yaml", Data: []byte(chartYaml)})
	deployItems := []v1alpha1.DeployItem{}
	//root app
	root := h.Root
	root.AppGroupInstallResult = &v1alpha1.DeployItem{
		ResourceList: make([]v1alpha1.ResourceInfo, 0),
		DeployStatus: v1alpha1.StatusDeploying,
		Title:        root.GetTitle(),
		Identifie:    root.Identifie,
	}
	convertFiles, err := h.toBufferFiles(root)
	if err != nil {
		return nil, nil, err
	}
	files = append(files, convertFiles...)
	deployItems = append(deployItems, *root.AppGroupInstallResult)
	// }

	// 子应用

	if root.Parent == nil {
		for _, packageApp := range h.Children {
			if packageApp.IsHelm() {
				// continue
			}
			packageApp.AppGroupInstallResult = &v1alpha1.DeployItem{
				ResourceList: make([]v1alpha1.ResourceInfo, 0),
				DeployStatus: v1alpha1.StatusDeploying,
				Title:        packageApp.GetTitle(),
				Identifie:    packageApp.Identifie,
			}
			convertFiles, err := h.toBufferFiles(packageApp)
			if err != nil {
				return nil, nil, err
			}

			files = append(files, convertFiles...)
			deployItems = append(deployItems, *packageApp.AppGroupInstallResult)
		}
	}

	group := helm.ToAppGroup(h.Root, deployItems)
	// if root.Parent != nil {
	// 	group.Labels["w7.cc/parent"] = parent.GetName()
	// }

	chart, err := loader.LoadFiles(files)
	if err != nil {
		return nil, nil, err
	}
	return group, chart, nil
}

func (h *HelmChart) convertToYaml(obj runtime.Object, filename string) (*loader.BufferedFile, error) {
	yaml, err := h.toYaml(obj)
	if err != nil {
		return nil, err
	}
	return &loader.BufferedFile{Name: filepath.Join("templates", filename), Data: yaml}, nil
}

func (h *HelmChart) appendResourceInfo(packageApp *zpktypes.PackageApp, obj runtime.Object, status string) {
	if status == "" {
		status = v1alpha1.StatusDeploying
	}
	resourceInfo := v1alpha1.ResourceInfo{
		Name:         obj.DeepCopyObject().(metav1.Object).GetName(),
		Namespace:    packageApp.Namespace,
		Kind:         obj.GetObjectKind().GroupVersionKind().Kind,
		ApiVersion:   obj.GetObjectKind().GroupVersionKind().GroupVersion().String(),
		DeployStatus: status,
		DeployTitle:  obj.DeepCopyObject().(metav1.Object).GetAnnotations()["w7.cc/deploy-title"],
	}
	packageApp.AppGroupInstallResult.ResourceList = append(packageApp.AppGroupInstallResult.ResourceList, resourceInfo)
}

func (h2 *HelmChart) toBufferFiles(packageApp *zpktypes.PackageApp) ([]*loader.BufferedFile, error) {

	var files []*loader.BufferedFile

	for _, ing := range packageApp.Manifest.Platform.Ingress {
		ing.ReplaceSvcName(packageApp)
	}
	if h2.ShellType == zpktypes.ShellUpgrade {
		packageApp.InstallOption.IsUpgrade = true
	}

	shellfile, err := h2.convertJob(packageApp, h2.ShellType, true)
	if err == nil {
		files = append(files, shellfile)

	}

	if packageApp.RequireBuildImage() {
		buildJob := helm.ToBuildJob(packageApp, packageApp, string(h2.ShellType))
		if buildJob == nil {
			return nil, errors.New("agent 未启动成功，稍后重试")
		}
		file, err := h2.convertToYaml(buildJob, packageApp.Identifie+"-buildjob.yaml")
		if err != nil {
			return nil, err
		}
		files = append(files, file)
		h2.appendResourceInfo(packageApp, buildJob, "")
	}
	// if packageApp.SupportMicroApp() {
	// 	microapp := helm.ToMicroApp(packageApp)
	// 	file, err := h2.convertToYaml(microapp, packageApp.Identifie+"-microapp.yaml")
	// 	if err != nil {
	// 		return nil, err
	// 	}
	// 	files = append(files, file)
	// }

	deployment := helm.ToDeployment(packageApp)
	file, err := h2.convertToYaml(deployment, packageApp.Identifie+"-deployment.yaml")
	if err != nil {
		return nil, err
	}
	files = append(files, file)
	h2.appendResourceInfo(packageApp, deployment, "")
	service := helm.ToService(packageApp)
	file, err = h2.convertToYaml(service, packageApp.Identifie+"-service.yaml")
	if err != nil {
		return nil, err
	}
	files = append(files, file)
	// h2.appendResourceInfo(packageApp, service)
	if len(packageApp.GetServiceLbPort()) > 0 {
		serviceLb := helm.ToLoadBalancerService(packageApp)
		file, err = h2.convertToYaml(serviceLb, packageApp.Identifie+"-service-lb.yaml")
		if err != nil {
			return nil, err
		}
		files = append(files, file)
		// h2.appendResourceInfo(packageApp, serviceLb)
	}

	if packageApp.IngressHost != "" && higress.NeedCheckBeian() {
		// h2.convertJob()
		job := helm.ToBeianCheckJob(packageApp, packageApp.IngressHost)
		file, err := h2.convertToYaml(job, packageApp.Identifie+"-beiancheckjob.yaml")
		if err != nil {
			return nil, err
		}
		files = append(files, file)
		h2.appendResourceInfo(packageApp, job, "")
	}

	ingresses := helm.ToIngresses(packageApp)
	for key, ingress := range ingresses {
		for _, rule := range ingress.Spec.Rules {
			if rule.HTTP == nil {
				continue
			}
			for _, path := range rule.HTTP.Paths {
				backend := path.Backend.Service
				if backend == nil || (backend.Port.Name == "" && backend.Port.Number <= 0) {
					return nil, fmt.Errorf("应用 %s 的 Ingress %s 缺少后端端口", packageApp.Identifie, ingress.Name)
				}
			}
		}
		keyStr := strconv.Itoa(key)
		file, err = h2.convertToYaml(&ingress, packageApp.Identifie+"-"+keyStr+"-ingress.yaml")
		if err != nil {
			return nil, err
		}
		files = append(files, file)
		if key == 0 { //只返回第一个ingress的resourceinfo
			h2.appendResourceInfo(packageApp, &ingress, v1alpha1.StatusDeployed) //域名暂不考虑解析状态， 否则应用长时间处于部署中状态
			continue
		}
		// h2.appendResourceInfo(packageApp, &ingress)
	}

	return files, nil

}

func (h *HelmChart) toYaml(obj runtime.Object) ([]byte, error) {
	s := json.NewYAMLSerializer(json.DefaultMetaFactory, nil, nil)
	buf := bytes.NewBuffer([]byte{})
	if err := s.Encode(obj, buf); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func (h *HelmChart) toAppGroup(installResult []v1alpha1.DeployItem) *v1alpha1.AppGroup {
	return helm.ToAppGroup(h.Root, installResult)

}

func (h2 *HelmChart) convertJob(packageApp *types.PackageApp, shellType zpktypes.ShellType, appendResource bool) (*loader.BufferedFile, error) {
	shellJob := helm.ToShellJob2(packageApp, packageApp, string(shellType))
	if shellJob != nil {
		if shellType == zpktypes.ShellRequireInstall { //安装前执行安装crd or other
			// shellJob.Annotations["helm.sh/hook"] = "pre-install, pre-upgrade"
		}
		if shellType == zpktypes.ShellUninstall {
			shellJob.Annotations["helm.sh/hook"] = "post-delete"
		}

		shellJob.Annotations["helm.sh/resource-policy"] = "keep"
		// shellJob.Annotations["helm.sh/hook-delete-policy"] = "before-hook-creation"
		file, err := h2.convertToYaml(shellJob, packageApp.Identifie+"-"+string(shellType)+"job.yaml")
		if err != nil {
			return nil, err
		}
		if appendResource {
			h2.appendResourceInfo(packageApp, shellJob, "")
		}
		// files = append(files, file)
		return file, nil
	}
	return nil, errors.New("no shell job")
}
