package logic

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"strings"

	"github.com/barkimedes/go-deepcopy"
	"github.com/w7panel/w7panel/common/helper"
	"github.com/w7panel/w7panel/common/service/console"
	"github.com/w7panel/w7panel/common/service/k8s/microapp"
	"github.com/w7panel/w7panel/common/service/k8s/zpk/logic/types"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/util/yaml"
)

type repo struct {
	cloudAccessToken string
	registryAuth     string
	repoUrl          string
	token            string
	panelToken       string
	scheme           string
	IsConsole        bool `json:"is_console"` //是否需要从console
	baseConsoleUrl   string
	upgrade          bool // 是否升级包
	checkUpgrade     bool // 是否升级包
	curVersion       string
	domain           string
	appIdentify      string
	reinstall        bool
	runtimeContext   bool
	targetVersion    string
	// loadInnerDepends bool   `json:"load_inner_depends"` // 是否加载内部依赖
}

type RemoteHTTPError struct {
	StatusCode int
	Body       []byte
}

func (e *RemoteHTTPError) Error() string { return string(e.Body) }

const (
	ArtifactInstallConflictDomainMismatch    = "domain_mismatch"
	ArtifactInstallConflictAppIdentifyExists = "app_identify_exists"
	pvcNameStartParamName                    = "PVC_NAME"
)

type ArtifactInstallConflictError struct {
	Reason        string `json:"conflict_reason"`
	Domain        string `json:"domain"`
	PanelURL      string `json:"panel_url"`
	PanelDeviceSN string `json:"panel_device_sn"`
	AppIdentify   string `json:"app_identify"`
	Title         string `json:"title,omitempty"`
	HTML          string `json:"html,omitempty"`
}

func (e *ArtifactInstallConflictError) Error() string {
	return "artifact install binding conflict"
}

type artifactInstallConflictResponse struct {
	Code  int                           `json:"code"`
	Error string                        `json:"error"`
	Data  *ArtifactInstallConflictError `json:"data"`
}

func NewRepo(repoUrl, token, baseConsoleUrl string) *repo {
	return &repo{
		repoUrl:        repoUrl,
		token:          token,
		baseConsoleUrl: "https://console.w7.cc/api/thirdparty-cd/k8s-offline/",
	}
}

func LoadPackage(url string) (*types.ManifestPackage, error) {
	// slog.Info("load package from %v", url)
	return NewRepo(url, "", "").Load()

}

func LoadPackage2(uri string, token string, checkUpgrade bool) (*types.ManifestPackage, error) {
	//获取source scheme
	scheme := getSourceUri(uri)
	if scheme == "" {
		return nil, errors.New("uri is not valid")
	}
	repo := NewRepo(uri, token, "")
	repo.SetCheckUpgrade(checkUpgrade)
	return repo.Load()

}
func LoadPackageWithPanelToken(uri string, token string, checkUpgrade bool, panelToken string, curVersion, appIdentify string) (*types.ManifestPackage, error) {
	//获取source scheme
	scheme := getSourceUri(uri)
	if scheme == "" {
		return nil, errors.New("uri is not valid")
	}
	repo := NewRepo(uri, token, "")
	repo.SetCheckUpgrade(checkUpgrade)
	repo.SetUpgrade(checkUpgrade)
	repo.SetPanelToken(panelToken)
	repo.SetAppIdentify(appIdentify)
	if curVersion != "" {
		repo.SetCurVersion(curVersion)
	}
	return repo.Load()

}

func (self *repo) SetUpgrade(upgrade bool) string {
	self.upgrade = upgrade
	return self.repoUrl
}

func (self *repo) SetCheckUpgrade(upgrade bool) string {
	self.checkUpgrade = upgrade
	return self.repoUrl
}

// SetCloudAccessToken supplies a resolved buyer credential without a browser session.
func (self *repo) SetCloudAccessToken(token string) { self.cloudAccessToken = token }

func (self *repo) SetPanelToken(token string) {
	self.panelToken = token
}

func (self *repo) SetCurVersion(version string) {
	self.curVersion = version
}

func (self *repo) SetTargetVersion(version string) {
	version = strings.TrimSpace(version)
	if strings.EqualFold(version, "latest") {
		version = ""
	}
	self.targetVersion = version
}

func (self *repo) SetDomain(domain string) {
	self.domain = domain
}

func (self *repo) SetAppIdentify(appIdentify string) {
	self.appIdentify = appIdentify
}

func (self *repo) SetReinstall(reinstall bool) {
	self.reinstall = reinstall
}

func (self *repo) SetRuntimeContext(runtimeContext bool) {
	self.runtimeContext = runtimeContext
}

func (self *repo) getConsoleUrl() string {
	return self.baseConsoleUrl + "config2?url=" + self.repoUrl
}

func (self *repo) loadPackageFromConsole(ctx context.Context) (*types.ManifestPackage, error) {
	self.IsConsole = true
	consoleUrl := self.getConsoleUrl()
	token := self.token
	return self.loadPackageByHttp(ctx, consoleUrl, token, true)
}
func (self *repo) Load() (*types.ManifestPackage, error) {
	return self.LoadContext(context.Background())
}

func (self *repo) LoadContext(ctx context.Context) (*types.ManifestPackage, error) {
	scheme := getSourceUri(self.repoUrl)
	if scheme == "" {
		return nil, errors.New("uri is not valid")
	}

	if scheme == "oci" {
		return nil, errors.New("当前 ZPK 加载器尚不支持 OCI source")
	}
	if scheme == "http" || scheme == "https" {
		return self.loadPackageByHttp(ctx, self.repoUrl, self.token, true)
	} else if scheme == "memory" {
		return self.loadPackageByHelmMemory(self.repoUrl)
	} else {
		return self.loadPackageFromConsole(ctx)
	}

}

func (self *repo) loadPackageByHelmMemory(uri string) (*types.ManifestPackage, error) {
	// 发送http请求 从uri获取json 数据

	kv := NewManifestSingleton()
	host, err := getSourceHost(uri)
	if err != nil {
		return nil, err
	}
	manifset, ok := kv.Get(host)
	if !ok {
		return nil, errors.New("not found")
	}
	m := *manifset
	p := &types.ManifestPackage{
		Manifest: m,
		// Title :    manifest.Application.Name,
		// Identifie: manifest.Application.Identifie,
		ZpkUrl: self.repoUrl,
		ZipUrl: "",
		Version: types.Version{
			Name: m.Platform.Helm.Version,
		},

		ConsoleReleaseName: "",
	}
	p.RequireInstall = true
	return p, nil
}

func (self *repo) PreInstall(releaseName string) (*console.PreInstall, error) {
	if !self.IsConsole {
		return nil, errors.New("not console url")
	}
	consoleClient := console.NewConsoleCdClient(self.token)
	return consoleClient.PreInstall(self.repoUrl, releaseName)

}

func (self *repo) FreshChartURLs(releaseName string) (string, string, error) {
	if self.IsConsole {
		preinstall, err := self.PreInstall(releaseName)
		if err != nil {
			return "", "", err
		}
		return preinstall.ZipURL, "", nil
	}
	pack, err := self.Load()
	if err != nil {
		return "", "", err
	}
	return pack.ZipUrl, pack.HelmUrl, nil
}

func (self *repo) loadPackageByHttp(ctx context.Context, uri string, token string, isParent bool) (*types.ManifestPackage, error) {
	// 发送http请求 从uri获取json 数据
	requestURI := helper.RemoveQueryParam(uri, "reinstall")
	requestURI = helper.RemoveQueryParam(requestURI, "notice_format")
	// Advertise support explicitly; older ZPK servers ignore this query parameter.
	req := helper.RetryHttpClient().R().SetContext(ctx).SetAuthToken(token).SetQueryParam("notice_format", "html")
	if self.cloudAccessToken != "" {
		req.SetHeader("X-Cloud-AccessToken", self.cloudAccessToken)
	} else if self.panelToken != "" {
		microapp.SetCloudAccessTokenHeader(req, self.panelToken)
	}
	if self.upgrade {
		req.SetQueryParam("is_upgrade", "1")
	}
	if self.checkUpgrade {
		req.SetQueryParam("check_upgrade", "1")
	}
	if self.curVersion != "" {
		req.SetQueryParam("cur_version", self.curVersion)
	}
	if self.targetVersion != "" {
		req.SetQueryParam("version", self.targetVersion)
	}
	if self.domain != "" {
		req.SetQueryParam("domain", self.domain)
	}
	if self.appIdentify != "" {
		req.SetQueryParam("app_identify", self.appIdentify)
	}
	if self.reinstall {
		req.SetQueryParam("reinstall", "true")
	}
	if self.runtimeContext {
		req.SetQueryParam("runtime_context", "true")
	}
	resp, err := req.Get(requestURI)
	if err != nil {
		return nil, err
	}

	if resp.StatusCode() == http.StatusUnauthorized && resp.Header().Get("WWW-Authenticate") != "" {
		// Credentials belong only to the original source; never pass them to remote dependencies.
		source, sourceErr := url.Parse(self.repoUrl)
		target, targetErr := url.Parse(requestURI)
		auth := ""
		if sourceErr == nil && targetErr == nil && source.Scheme == target.Scheme && strings.EqualFold(source.Host, target.Host) {
			auth = self.registryAuth
		}
		bearer, err := registryBearer(ctx, requestURI, resp.Header().Get("WWW-Authenticate"), auth)
		if err != nil {
			return nil, err
		}
		resp, err = req.SetAuthToken(bearer).Get(requestURI)
		if err != nil {
			return nil, err
		}
	}
	if resp.StatusCode() != http.StatusOK {
		if conflictErr := parseArtifactInstallConflictError(resp.Body()); conflictErr != nil {
			return nil, conflictErr
		}
		return nil, &RemoteHTTPError{StatusCode: resp.StatusCode(), Body: resp.Body()}
	}

	body := resp.Body()
	// if err != nil {
	// 	return nil, err
	// }
	// 解析json 数据
	var zpkInfo types.ZpkInfo
	if err := json.Unmarshal(body, &zpkInfo); err != nil {
		return nil, err
	}
	if self.runtimeContext {
		return &types.ManifestPackage{
			ZpkUrl:        self.repoUrl,
			Title:         zpkInfo.Data.Title,
			DynamicValues: zpkInfo.Data.DynamicValues,
		}, nil
	}
	manifestStr := zpkInfo.Data.Manifest

	manifestJson, err := yaml.ToJSON([]byte(manifestStr))
	if err != nil {
		return nil, err
	}
	var manifest types.Manifest
	err = json.Unmarshal(manifestJson, &manifest)
	if err != nil {
		slog.Error("UnmarshalManifestErr", "err", err, "manifestStr", manifestStr)
		return nil, err
	}
	manifest.GenVolumesName(make(map[string]string))
	if self.IsConsole {
		// Console config2 can serve legacy manifests directly, without the
		// format conversion performed by the ZPK service. Explicit current
		// parameters (including an empty array) remain authoritative.
		if manifest.Platform.StartParams == nil {
			manifest.Platform.StartParams = manifest.Platform.Container.StartParams
		}
		if manifest.Platform.Containers == nil {
			ports := make([]corev1.ContainerPort, 0, len(manifest.Platform.Container.Ports))
			for _, port := range manifest.Platform.Container.Ports {
				protocol := corev1.Protocol(port.Protocol)
				if protocol == "" {
					protocol = corev1.ProtocolTCP
				}
				ports = append(ports, corev1.ContainerPort{Name: port.Name, ContainerPort: int32(port.Port), Protocol: protocol})
			}
			if len(ports) == 0 && manifest.Platform.Container.ContainerPort > 0 {
				ports = append(ports, corev1.ContainerPort{ContainerPort: int32(manifest.Platform.Container.ContainerPort), Protocol: corev1.ProtocolTCP})
			}
			if len(ports) > 0 {
				manifest.Platform.Containers = []types.ManifestContainer{{Container: corev1.Container{Ports: ports}}}
			}
		}
		manifest.AppendDomainStartParams()
	}
	zpkURL := zpkInfo.Data.InfoURL
	if zpkURL == "" {
		zpkURL = self.repoUrl
	}
	// manifest.Application.Identifie = strings.ToLower(manifest.Application.Identifie)
	p := &types.ManifestPackage{
		Manifest: manifest,
		// Title :    manifest.Application.Name,
		// Identifie: manifest.Application.Identifie,
		HelmUrl:            zpkInfo.Data.HelmUrl,
		ZpkUrl:             zpkURL,
		DynamicValues:      zpkInfo.Data.DynamicValues,
		ZipUrl:             zpkInfo.Data.ZipURL,
		OciUrl:             zpkInfo.Data.OciURL,
		WebZipUrl:          zpkInfo.Data.WebZipURL,
		Version:            zpkInfo.Data.Version,
		ConsoleReleaseName: zpkInfo.Data.ReleaseName,
		DeployItems:        zpkInfo.Data.DeployItems,
		IconUrl:            zpkInfo.Data.IconUrl,
		Ticket:             zpkInfo.Data.Ticket,
		InstallFormulas:    zpkInfo.Data.InstallFormulas,
		SupportCluster:     zpkInfo.Data.SupportCluster,
	}

	uri2, err := parseUri(self.repoUrl)
	if err != nil {
		slog.Warn("parseUri", "err", err)
	}
	// 如果是http 或者 https 并且不是父包 则认为是子包 需要加载父包
	if uri2.Scheme == "http" || uri2.Scheme == "https" && isParent {
		path := uri2.Path
		splitPath := strings.Split(path, "/")
		defaultLen := 4
		isNewZpk := strings.Contains(path, "/zpk/respo")
		if isNewZpk {
			defaultLen = 5
		}
		if len(splitPath) > defaultLen {
			//p.Manifest.Application.Identifie = splitPath[len(splitPath)-2]
			rootIdentifie := splitPath[3]
			if isNewZpk {
				rootIdentifie = splitPath[4]
			}
			ldurl := uri2.Scheme + "://" + uri2.Host + "/respo/info/" + rootIdentifie
			if isNewZpk {
				ldurl = uri2.Scheme + "://" + uri2.Host + "/zpk/respo/info/" + rootIdentifie
			}
			parent, err := self.loadPackageByHttp(ctx, ldurl, self.token, false)
			if err != nil {
				slog.Error("LoadParentErr", "err", err)
			}
			p.RequireInstall = true
			if parent != nil {
				p.Manifest.Application.Icon = parent.Manifest.Application.Icon
				p.Parent = parent
				p.RequireParentReleaseName = true
			}
			// if isParent {
			// 	_ = self.LoadDependsByPackage(p)
			// }
			// return p, nil
		}
	}
	if isParent {
		p.RequireInstall = true
	}
	if isParent && p.HelmUrl == "" && (!self.IsConsole || len(p.InstallFormulas) == 0) { //旧版才加载子应用
		_ = self.LoadDependsByPackage(ctx, p)
	}
	// Console responses without formulas still use the loaded legacy dependencies.
	if p.Children == nil || len(p.InstallFormulas) > 0 || !self.IsConsole {
		p.Children = make(map[string]*types.ManifestPackage)
	}
	// LoadDependsByPackage 接口权限问题 改为使用InstallFormulas 全部返回 所以需要mock 子应用manifest
	for _, formula := range p.InstallFormulas {
		// An omitted field in a Console summary does not delete the manifest's
		// parameters. An explicit empty array still clears them.
		if self.IsConsole && formula.Name == p.Manifest.Application.Identifie && formula.StartParams == nil {
			formula.StartParams = p.Manifest.Platform.StartParams
		}
		requirePvc, startParams := normalizeInstallFormulaStartParams(formula)
		if formula.Name == p.Manifest.Application.Identifie {
			p.Manifest.Application.Identifie = formula.Name
			p.Manifest.Application.Name = formula.Title
			p.RequireInstall = formula.Required
			p.Manifest.Platform.Container.RequirePvc = requirePvc
			p.Manifest.Platform.StartParams = startParams
			p.Manifest.Platform.Container.Volumes = formula.Volumes
			if formula.Ingress != nil {
				p.Manifest.Platform.Ingress = formula.Ingress
			}
			continue
		}
		target, err := deepcopy.Anything(p)
		if err != nil {
			continue
		}
		copyPkg := target.(*types.ManifestPackage)
		copyPkg.Manifest.Application.Identifie = formula.Name
		copyPkg.Manifest.Application.Name = formula.Title
		copyPkg.RequireInstall = formula.Required
		copyPkg.Manifest.Platform.Container.RequirePvc = requirePvc
		copyPkg.Manifest.Platform.StartParams = startParams
		// The copied parent containers do not describe this application.
		copyPkg.Manifest.Platform.Containers = []types.ManifestContainer{{Container: corev1.Container{Ports: formula.Ports}}}
		copyPkg.Manifest.Platform.Container.Volumes = formula.Volumes
		// Missing metadata from old ZPKs must not copy the parent domain groups.
		// Legacy default-domain inputs are still detected from this child's start parameters.
		copyPkg.Manifest.Platform.Ingress = formula.Ingress

		p.Children[formula.Name] = copyPkg
	}

	return p, nil
}

// normalizeInstallFormulaStartParams keeps requirepvc compatible with older
// artifacts while allowing newer ZPKs to declare PVC usage with a PVC_NAME
// start parameter. An unbound PVC_NAME enables the installation selector;
// a module-bound parameter stays hidden and is resolved automatically.
func normalizeInstallFormulaStartParams(formula types.InstallFormula) (bool, []types.StartParams) {
	requirePvc := formula.RequirePvc
	startParams := make([]types.StartParams, 0, len(formula.StartParams))
	for _, param := range formula.StartParams {
		if strings.EqualFold(strings.TrimSpace(param.Name), pvcNameStartParamName) {
			if strings.TrimSpace(param.ModuleName) != "" {
				requirePvc = false
				param.Hidden = true
				param.Lock = true
				startParams = append(startParams, param)
				continue
			}
			requirePvc = true
			continue
		}
		startParams = append(startParams, param)
	}
	return requirePvc, startParams
}

func (self repo) LoadDependsByPackage(ctx context.Context, p *types.ManifestPackage) error {
	p.RequireInstall = true
	// 初始化依赖列表
	p.Children = make(map[string]*types.ManifestPackage)
	// 遍历依赖 下载依赖
	depends := p.Manifest.Platform.Depends
	for _, depend := range depends {
		if depend.Type == "out" {
			continue
		}
		// 下载依赖
		uri := depend.GetLoadUrl(p)
		requestURI := uri
		if self.IsConsole && getSourceUri(uri) == "deploy" {
			requestURI = self.baseConsoleUrl + "config2?url=" + url.QueryEscape(uri)
		}
		child, err := self.loadPackageByHttp(ctx, requestURI, self.token, false)
		if err != nil {
			slog.Warn("LoadDependsByPackage", "err", err)
			continue
		}
		child.RequireInstall = depend.Required
		// 添加到依赖列表
		p.Children[depend.Identifie] = child
	}
	return nil
}

func getSourceUri(uri string) string {
	//获取source scheme
	sourceUri := strings.Split(uri, "://")
	if len(sourceUri) != 2 {
		return ""
	}
	return sourceUri[0]
}

func getSourceHost(uri string) (string, error) {
	parsedURL, err := url.Parse(uri)
	if err != nil {
		return "", err
	}
	return parsedURL.Host, nil
}

func parseUri(uri string) (*url.URL, error) {
	parsedURL, err := url.Parse(uri)
	return parsedURL, err
}

func parseArtifactInstallConflictError(body []byte) *ArtifactInstallConflictError {
	var conflictResponse artifactInstallConflictResponse
	if err := json.Unmarshal(body, &conflictResponse); err != nil || conflictResponse.Data == nil || conflictResponse.Data.Reason == "" {
		return nil
	}
	if conflictResponse.Code != http.StatusConflict && conflictResponse.Error != "制品安装绑定冲突" {
		return nil
	}
	return conflictResponse.Data
}
