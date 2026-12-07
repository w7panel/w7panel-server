package controller

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	nethttp "net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/w7panel/w7panel/common/helper"
	"github.com/w7panel/w7panel/common/service/console"
	helmservice "github.com/w7panel/w7panel/common/service/helm"
	"github.com/w7panel/w7panel/common/service/k8s"
	"github.com/w7panel/w7panel/common/service/k8s/appgroup"
	buildimagejob "github.com/w7panel/w7panel/common/service/k8s/buildimage"
	zpkk8s "github.com/w7panel/w7panel/common/service/k8s/zpk"
	"github.com/w7panel/w7panel/common/service/k8s/zpk/logic"
	"github.com/w7panel/w7panel/common/service/k8s/zpk/logic/types"
	zpkk8stypes "github.com/w7panel/w7panel/common/service/k8s/zpk/types"
	"github.com/w7panel/w7panel/common/service/panelauth"
	userservice "github.com/w7panel/w7panel/common/service/user"
	buildimageapi "github.com/w7panel/w7panel/k8s/pkg/apis/buildimage/v1alpha1"
	jobgroupapi "github.com/w7panel/w7panel/k8s/pkg/apis/jobgroup/v1alpha1"
	"github.com/we7coreteam/w7-rangine-go/v2/pkg/support/facade"
	"github.com/we7coreteam/w7-rangine-go/v2/src/http/controller"
	"gopkg.in/yaml.v3"
	"helm.sh/helm/v3/pkg/chart"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

type Zpk struct {
	controller.Abstract
}

type runtimeContextResponse struct {
	Status string                 `json:"status"`
	Title  string                 `json:"title,omitempty"`
	Data   map[string]interface{} `json:"data"`
}

func repoRestrictionPayload(err error) (map[string]interface{}, bool) {
	var remoteErr *logic.RemoteHTTPError
	if !errors.As(err, &remoteErr) || remoteErr.StatusCode != nethttp.StatusForbidden {
		return nil, false
	}
	var payload map[string]interface{}
	if json.Unmarshal(remoteErr.Body, &payload) != nil {
		return nil, false
	}
	code, _ := payload["code"].(string)
	switch code {
	case "ZPK_HTML_NOTICE":
		detail, ok := payload["data"].(map[string]interface{})
		if !ok {
			return nil, false
		}
		html, ok := detail["html"].(string)
		if !ok || strings.TrimSpace(html) == "" || len(html) > 64*1024 {
			return nil, false
		}
		return payload, true
	case "ZPK_TRIAL_EXPIRED", "ZPK_ORDER_REFUNDING":
		return payload, true
	default:
		return nil, false
	}
}

func writeArtifactInstallConflictResponse(http *gin.Context, err error) bool {
	var conflictErr *logic.ArtifactInstallConflictError
	if !errors.As(err, &conflictErr) {
		return false
	}
	data := gin.H{
		"conflict_reason": conflictErr.Reason,
		"domain":          conflictErr.Domain, "panel_url": conflictErr.PanelURL,
		"panel_device_sn": conflictErr.PanelDeviceSN, "app_identify": conflictErr.AppIdentify,
	}
	if strings.TrimSpace(conflictErr.HTML) != "" && len(conflictErr.HTML) <= 64*1024 {
		data["title"], data["html"] = conflictErr.Title, conflictErr.HTML
	}
	http.JSON(nethttp.StatusConflict, gin.H{
		"code": nethttp.StatusConflict, "error": "制品安装绑定冲突", "data": data,
	})
	return true
}

func (self Zpk) relayRepoError(ctx *gin.Context, err error) bool {
	var registryErr *logic.RegistryAuthenticationError
	if errors.As(err, &registryErr) {
		ctx.Header("Cache-Control", "no-store")
		ctx.JSON(nethttp.StatusForbidden, gin.H{"code": "ZPK_REGISTRY_AUTH_REQUIRED", "error": registryErr.Error(), "data": registryErr})
		return true
	}
	payload, ok := repoRestrictionPayload(err)
	if !ok {
		return false
	}
	ctx.JSON(nethttp.StatusForbidden, payload)
	return true
}

func (self Zpk) GetConfig(http *gin.Context) {
	type ParamsValidate struct {
		RepoUrl           string `form:"repoUrl"`
		ThirdpartyCDToken string `form:"thirdpartyCDToken"` // 域名选择业务名称
		ReleaseName       string `form:"releaseName"`
		Reinstall         bool   `form:"reinstall"`
		RuntimeContext    bool   `form:"runtimeContext"`
		Namespace         string `form:"namespace"`
	}
	params := ParamsValidate{}
	if !self.Validate(http, &params) {
		return
	}
	repoUrl := strings.TrimSpace(params.RepoUrl)

	// if params.ThirdpartyCDToken == "" {
	// 	self.JsonResponseWithServerError(http, errors.New("thirdpartyCDToken is required, please login first or refresh the page"))
	// 	return
	// }

	var config []types.PackageAddConfig

	// slog.Info("repoUrl", repoUrl)
	// slog.Info("ThirdpartyCDToken", params.ThirdpartyCDToken)
	token := http.MustGet("k8s_token").(string)
	client, err := k8s.NewK8sClient().Channel(token)
	if err != nil {
		self.JsonResponseWithServerError(http, err)
		return
	}
	params.ReleaseName = strings.ToLower(strings.TrimSpace(params.ReleaseName))
	if params.RuntimeContext && params.ReleaseName == "" {
		self.JsonResponseWithError(http, errors.New("releaseName is required for runtime context"), nethttp.StatusBadRequest)
		return
	}
	namespace := client.GetNamespace()
	if params.Namespace != "" {
		namespace = params.Namespace
	}
	appgroupObj, appgroupErr := appgroup.GetAppgroupUseSdk(params.ReleaseName, namespace, client)
	if params.RuntimeContext {
		if appgroupErr != nil {
			if apierrors.IsNotFound(appgroupErr) {
				self.JsonResponseWithoutError(http, runtimeContextResponse{Status: "not_supported"})
				return
			}
			self.JsonResponseWithServerError(http, appgroupErr)
			return
		}
		repoUrl = strings.TrimSpace(appgroupObj.Spec.ZpkUrl)
		if repoUrl == "" {
			self.JsonResponseWithoutError(http, runtimeContextResponse{Status: "not_supported"})
			return
		}
	} else if repoUrl == "" {
		self.JsonResponseWithServerError(http, errors.New("repo url is empty"))
		return
	}

	repo := logic.NewRepo(repoUrl, params.ThirdpartyCDToken, "")
	repo.SetRegistryAuth(http.GetHeader("X-Registry-Authorization"))
	http.Header("Cache-Control", "no-store")
	// repo.SetCheckUpgrade(true)
	repo.SetPanelToken(token)
	repo.SetAppIdentify(params.ReleaseName)
	repo.SetReinstall(params.Reinstall)
	repo.SetRuntimeContext(params.RuntimeContext)
	// helmApi := helmservice.NewHelm(client)
	// _, err = helmApi.Info(params.ReleaseName, client.GetNamespace())
	var dependsEnv *logic.DependEnv
	upgrade := false
	if !params.RuntimeContext && appgroupErr == nil {
		repo.SetUpgrade(true)
		repo.SetCurVersion(appgroupObj.Spec.Version)
		upgrade = true
		dependsEnv = logic.NewDependEnv(client)
	}
	mPackage, err := repo.Load()
	if err != nil {
		if writeArtifactInstallConflictResponse(http, err) {
			return
		}
		if self.relayRepoError(http, err) {
			return
		}
		self.JsonResponseWithServerError(http, err)
		return
	}
	if params.RuntimeContext {
		self.JsonResponseWithoutError(http, runtimeContextResponse{
			Status: "ready",
			Title:  mPackage.Title,
			Data:   mPackage.DynamicValues,
		})
		return
	}
	k8sToken := k8s.NewK8sToken(token)
	saName, err := k8sToken.GetUserName()
	if err != nil {
		slog.Error("zpk config get saName err", "err", err)
	}
	mPackage.ReplaceDefault(saName)
	rootConfig := mPackage.ToPackageAddConfig(params.ReleaseName, false)
	rootConfig.IsUpgrade = upgrade
	if upgrade {
		// Cross-application upgrades may return a different manifest identifie or
		// app_name. Keep the existing installation identity so the UI reads the
		// original Deployment env and Helm values.
		rootConfig.ReleaseName = appgroupObj.Name
		rootConfig.DeployName = appgroupObj.Name
	}
	if dependsEnv != nil {
		rootConfig = dependsEnv.ReplacePackageAddConfig(mPackage, rootConfig)
	}
	config = append(config, rootConfig)
	for _, p := range mPackage.Children {
		p.ReplaceDefault(saName)
		childConfig := p.ToPackageAddConfig(params.ReleaseName, false)
		childConfig.IsUpgrade = upgrade
		if dependsEnv != nil {
			childConfig = dependsEnv.ReplacePackageAddConfig(p, childConfig)
		}
		config = append(config, childConfig)
	}
	self.JsonResponseWithoutError(http, config)
}

// 更新的话 覆盖上一次安装的环境变量

func (self Zpk) List(http *gin.Context) {
	type ParamsValidate struct {
		Namespace string `form:"namespace"`
	}
	params := ParamsValidate{}
	if !self.Validate(http, &params) {
		return
	}
	client, err := k8s.NewK8sClient().Channel(http.MustGet("k8s_token").(string))
	if err != nil {
		self.JsonResponseWithServerError(http, err)
		return
	}
	helmApi := helmservice.NewHelm(client)
	releases, err := helmApi.List(params.Namespace, "source=zpk")
	if err != nil {
		self.JsonResponseWithServerError(http, err)
		return
	}
	self.JsonResponse(http, releases, nil, 200)
}

func (self Zpk) Install(http *gin.Context) {
	params := logic.InstallRequest{}
	if !self.Validate(http, &params) {
		return
	}
	token := http.MustGet("k8s_token").(string)
	identity := k8s.NewK8sToken(token)
	principal, _ := http.Get("panel_principal")
	apiPrincipal, isPanelPrincipal := principal.(panelauth.Principal)
	isAPI := isPanelPrincipal && apiPrincipal.TokenUse == panelauth.TokenUseExternalAPI
	if !identity.IsFounder() && !isAPI {
		self.JsonResponseWithError(http, errors.New("only founder or authenticated API client can install"), 403)
		return
	}
	sdk, err := k8s.NewK8sClient().Channel(token)
	if err != nil {
		self.JsonResponseWithServerError(http, err)
		return
	}
	execution := logic.InstallExecution{SDK: sdk, Identity: identity, PanelToken: token, CallbackHost: http.Request.Host}
	if isAPI {
		target, err := userservice.Get(http.Request.Context(), k8s.NewK8sClient().Sdk, params.TargetUsername)
		if err != nil {
			self.JsonResponseWithError(http, err, 400)
			return
		}
		execution.ServiceAccountName, err = userservice.ExecutionServiceAccount(http.Request.Context(), k8s.NewK8sClient().Sdk, target)
		if err != nil {
			self.JsonResponseWithError(http, errors.New("target user service account unavailable"), 400)
			return
		}
		// Resolve the requested user's cloud credentials for artifact authorization.
		if params.BuyerConsoleUID != "" {
			execution.CloudAccessToken, err = console.GetCachedCloudAccessToken(target.Spec.CloudOpenID())
			if err != nil {
				self.JsonResponseWithError(http, errors.New("target user cloud authorization unavailable"), 400)
				return
			}
		}
		// The API credential must not be embedded in application callbacks or Helm values.
		execution.PanelToken = ""
		execution.Identity = nil
		execution.CallbackHost = ""
	}
	result, err := logic.ExecuteInstall(params, execution)
	if err != nil {
		if writeArtifactInstallConflictResponse(http, err) {
			return
		}
		if self.relayRepoError(http, err) {
			return
		}
		self.JsonResponseWithServerError(http, err)
		return
	}
	self.JsonResponse(http, result, nil, 200)
}
func (self Zpk) BuildImageSuccess(http *gin.Context) {

	// type ParamsValidate struct {
	// 	Namespace         string `form:"namespace" binding:"required"`
	// 	ReleaseName       string `form:"releaseName" binding:"required"`
	// 	DomainHost        string `form:"domainHost" binding:"required"`
	// 	DeploymentName    string `form:"deploymentName" binding:"required"` //deploymentName
	// 	ThirdpartyCDToken string `form:"thirdpartyCDToken"`                 // 控制台token zpk不需要这个token
	// }
	// params := ParamsValidate{}
	// if !self.Validate(http, &params) {
	// 	return
	// }
	// if true {
	// 	return
	// }
	// if params.ThirdpartyCDToken == "" {
	// 	self.JsonSuccessResponse(http)
	// 	return
	// }
	// client, err := k8s.NewK8sClient().Channel(http.MustGet("k8s_token").(string))
	// if err != nil {
	// 	self.JsonResponseWithServerError(http, err)
	// 	return
	// }
	// cdClient := console.NewConsoleCdClient(params.ThirdpartyCDToken)
	// appSecret, err := cdClient.CreateSite(params.DomainHost, params.ReleaseName)
	// if err != nil {
	// 	self.JsonResponseWithServerError(http, err)
	// 	return
	// }
	// if appSecret.AppId == "" || appSecret.AppSecret == "" {
	// 	self.JsonResponseWithServerError(http, errors.New("app id or secret is empty"))
	// 	return
	// }
	// // appSecret := &console.AppSecret{
	// // 	AppId:     "123",
	// // 	AppSecret: "456",
	// // }

	// patchData := `{
	// 	"spec": {
	// 		"template": {
	// 			"spec": {
	// 				"containers": [
	// 					{
	// 						"name": "%s",
	// 						"env": [
	// 							{
	// 								"name": "APP_ID",
	// 								"value": "%s"
	// 							},
	// 							{
	// 								"name": "APP_SECRET",
	// 								"value": "%s"
	// 							}
	// 						]
	// 					}
	// 				]
	// 			}
	// 		}
	// 	}
	// }`
	// patchData = fmt.Sprintf(patchData, params.DeploymentName, appSecret.AppId, appSecret.AppSecret)
	// //deployment 修改env
	// //patch deployment

	// _, err = client.ClientSet.
	// 	AppsV1().
	// 	Deployments(params.Namespace).
	// 	Patch(client.Ctx, params.DeploymentName, k8stypes.StrategicMergePatchType, []byte(patchData), metav1.PatchOptions{})
	// if err != nil {
	// 	self.JsonResponseWithServerError(http, err)
	// 	return
	// }
	self.JsonSuccessResponse(http)
}

func (self Zpk) UpgradeInfo(http *gin.Context) {
	type ParamsValidate struct {
		Namespace         string `form:"namespace" binding:"required"`
		ReleaseName       string `form:"releaseName" binding:"required"`
		ThirdpartyCDToken string `form:"thirdpartyCDToken"`
	}

	if !facade.GetConfig().GetBool("app.upgrade_enable") {
		self.JsonResponse(http, logic.NotUpgrade, nil, 200)
		return
	}
	params := ParamsValidate{}
	if !self.Validate(http, &params) {
		return
	}

	client, err := k8s.NewK8sClient().Channel(http.MustGet("k8s_token").(string))
	if err != nil {
		self.JsonResponseWithServerError(http, err)
		return
	}
	upgradeCheck := logic.NewUpgradeCheck(client)
	upgradeCheck.WithCDToken(params.ThirdpartyCDToken)
	upgradeCheck.WithPanelToken(http.MustGet("k8s_token").(string))
	result := upgradeCheck.Check(params.Namespace, params.ReleaseName)

	self.JsonResponse(http, result, nil, 200)
	return

}

/*
传统应用列表
*/
func (self Zpk) TranditionList(http *gin.Context) {
	type t struct {
		ZpkUrl    string `json:"zpkUrl" binding:"required"`
		Icon      string `json:"icon" binding:"required"`
		Title     string `json:"title" binding:"required"`
		DetailUrl string `json:"detailUrl" binding:"required"`
	}
	result := map[string]t{
		"php7.2": t{
			ZpkUrl:    "https://zpk.w7.cc/respo/info/tradition_php72",
			Icon:      "https://zpk.w7.cc/zip/icon/tradition_php72",
			DetailUrl: "https://zpk.w7.cc/respo/detail/tradition_php72",
			Title:     "php7.2环境",
		},
		"php7.3": t{
			ZpkUrl:    "https://zpk.w7.cc/respo/info/tradition_php73",
			Icon:      "https://zpk.w7.cc/zip/icon/tradition_php73",
			DetailUrl: "https://zpk.w7.cc/respo/detail/tradition_php73",
			Title:     "php7.3环境",
		},
		"php7.4": t{
			ZpkUrl:    "https://zpk.w7.cc/respo/info/tradition_php74",
			Icon:      "https://zpk.w7.cc/zip/icon/tradition_php74",
			DetailUrl: "https://zpk.w7.cc/respo/detail/tradition_php74",
			Title:     "php7.4环境",
		},
		"php8.0": t{
			ZpkUrl:    "https://zpk.w7.cc/respo/info/tradition_php80",
			Icon:      "https://zpk.w7.cc/zip/icon/tradition_php80",
			DetailUrl: "https://zpk.w7.cc/respo/detail/tradition_php80",
			Title:     "php8.0环境",
		},
		"php8.1": t{
			ZpkUrl:    "https://zpk.w7.cc/respo/info/tradition_php81",
			Icon:      "https://zpk.w7.cc/zip/icon/tradition_php81",
			DetailUrl: "https://zpk.w7.cc/respo/detail/tradition_php81",
			Title:     "php8.1环境",
		},
	}
	self.JsonResponse(http, result, nil, 200)
}

/*
* 安装传统应用
 */
func (self Zpk) InstallTrandition(http *gin.Context) {
	type ParamsValidate struct {
		Namespace   string `form:"namespace" binding:"required"`
		ReleaseName string `form:"releaseName" binding:"required"`
		ZpkUrl      string `form:"zpkUrl" binding:"required"`
		ZipURL      string `form:"zipUrl" binding:"required"`
		PvcName     string `form:"pvcName" binding:"required"`
		EntryRoot   string `form:"entryRoot" binding:"required"`
	}
	params := ParamsValidate{}
	if !self.Validate(http, &params) {
		return
	}
	pk, err := logic.LoadPackage(params.ZpkUrl)
	if err != nil {
		self.JsonResponseWithServerError(http, err)
		return
	}
	pk.ZipUrl = params.ZipURL
	pk.Manifest.Platform.Container.Shells = []types.Shell{
		{
			Type:  "install",
			Title: "传统应用安装",
			Shell: "/home/createsite.sh %CODE_ZIP_URL% " + params.EntryRoot,
		},
	}
	intstallOptions := []types.InstallOption{
		{
			Identifie: pk.Manifest.Application.Identifie,
			PvcName:   params.PvcName,
			Replicas:  1,
			Namespace: params.Namespace,
		},
	}
	installId := helper.RandomString(5)
	packageApps := types.NewPackage(pk, intstallOptions, params.ReleaseName, installId, params.Namespace,
		"", "", "")

	token := http.MustGet("k8s_token").(string)
	// k8sToken := k8s.NewK8sToken(token)
	client, err := k8s.NewK8sClient().Channel(token)
	if err != nil {
		self.JsonResponseWithServerError(http, err)
		return
	}
	install := logic.NewInstall(client, packageApps)
	err = install.InstallOrUpgrade(params.ReleaseName, params.Namespace)
	if err != nil {
		// panic(err)
		self.JsonResponseWithServerError(http, err)
		return
	}
	result := map[string]interface{}{
		"releaseName": params.ReleaseName,
		"installId":   installId,
		"namespace":   params.Namespace,
	}
	self.JsonResponse(http, result, nil, 200)
}

/*
*
外部依赖配置
*/
func (self Zpk) OutDependEnv(http *gin.Context) {
	type ParamsValidate struct {
		Namespace   string `form:"namespace" binding:"required"`
		Identifie   string `form:"identifie" binding:"required"`
		ReleaseName string `form:"releaseName"`
	}
	params := ParamsValidate{}
	if !self.Validate(http, &params) {
		return
	}

	result := logic.DependEnvResult{
		Installed: false,
		Envs:      make(map[string]string),
	}

	client, err := k8s.NewK8sClient().Channel(http.MustGet("k8s_token").(string))
	if err != nil {
		self.JsonResponseWithServerError(http, err)
		return
	}
	depend := logic.NewDependEnv(client)
	var result2 *logic.DependEnvResult
	if strings.TrimSpace(params.ReleaseName) != "" {
		result2, err = depend.LoadLastVersionEnv(strings.TrimSpace(params.ReleaseName), params.Namespace)
	} else {
		result2, err = depend.LoadEnv(params.Identifie, params.Namespace)
	}
	if err != nil {
		self.JsonResponseWithoutError(http, result)
		return
	}

	self.JsonResponseWithoutError(http, result2)
}

func (self Zpk) GenHelmMemory(http *gin.Context) {

	params := logic.HelmMemory{}
	if !self.Validate(http, &params) {
		return
	}
	if (params.Repository == "") && params.ChartName != "" {
		// param.Repository = "https://charts.helm.sh/stable"
		// param.Version = "latest"
		parseBytes, err := helper.ExtractSingleFileFromPanelDownload(params.ChartName, "Chart.yaml")
		if err != nil {
			self.JsonResponseWithServerError(http, fmt.Errorf("无法正确解析chart包: %v", err))
			return
		}
		meta := chart.Metadata{}
		err = yaml.Unmarshal(parseBytes, &meta)
		if err != nil {
			self.JsonResponseWithServerError(http, fmt.Errorf("无法正确解析chart包: %v", err))
			return
		}
		// params.Repository = ""
		params.Version = meta.AppVersion
		params.Identifie = meta.Name
		params.Icon = meta.Icon
		params.Title = meta.Name
	}
	params.Identifie = strings.ReplaceAll(params.Identifie, "_", "-")
	manifest := logic.HelmManifestApp(&params)
	logic.NewManifestSingleton().Put(params.Identifie, &manifest)

	self.JsonResponseWithoutError(http, gin.H{
		"identifie": params.Identifie,
		"zpkUrl":    "memory://" + params.Identifie,
	})
}
func (self Zpk) ChartYaml(http *gin.Context) {

	type ParamsValidate struct {
		TgzPath string `form:"tgzPath" binding:"required"`
	}
	params := ParamsValidate{}
	if !self.Validate(http, &params) {
		return
	}
	data, err := helper.ExtractSingleFileFromTgz(params.TgzPath, "Chart.yaml")
	if err != nil {
		self.JsonResponseWithServerError(http, fmt.Errorf("无法正确解析chart包: %v", err))
		return
	}

	data2, err := helper.YamlParse(data)
	if err != nil {
		self.JsonResponseWithServerError(http, fmt.Errorf("无法正确解析chart包: %v", err))
		return
	}
	self.JsonResponseWithoutError(http, data2)
}

/*
*
外部依赖配置
*/
func (self Zpk) LastVersionEnv(http *gin.Context) {
	type ParamsValidate struct {
		Namespace string `form:"namespace" binding:"required"`
		Name      string `form:"name" binding:"required"`
	}
	params := ParamsValidate{}
	if !self.Validate(http, &params) {
		return
	}

	result := logic.DependEnvResult{
		Installed: false,
		Envs:      make(map[string]string),
	}

	client, err := k8s.NewK8sClient().Channel(http.MustGet("k8s_token").(string))
	if err != nil {
		self.JsonResponseWithServerError(http, err)
		return
	}
	depend := logic.NewDependEnv(client)
	if params.Namespace == "" {
		params.Namespace = "default"
	}
	result2, err := depend.LoadLastVersionEnv(params.Name, params.Namespace)
	if err != nil {
		self.JsonResponseWithoutError(http, result)
		return
	}

	self.JsonResponseWithoutError(http, result2)
}

func (self Zpk) OciDown(http *gin.Context) {
	ociRef := http.Param("oci")
	mediaType := http.Query("mediaType")
	if ociRef == "" {
		self.JsonResponseWithServerError(http, errors.New("OCI reference is required"))
		return
	}
	if strings.Contains(ociRef, "oci://") == false {
		self.JsonResponseWithServerError(http, errors.New("OCI reference is required"))
		return
	}

	if ociRef == "" {
		self.JsonResponseWithServerError(http, errors.New("OCI reference is required"))
		return
	}

	// 如果未指定媒体类型，默认使用代码压缩包类型
	if mediaType == "" {
		mediaType = logic.MediaTypeCodeZip
	}
	mediaType = logic.MediaToRealType(mediaType)

	// 创建临时文件来存储下载的内容
	tempFile, err := os.CreateTemp("", "oci-download-*")
	if err != nil {
		self.JsonResponseWithServerError(http, fmt.Errorf("创建临时文件失败: %w", err))
		return
	}
	tempFilePath := tempFile.Name()
	tempFile.Close() // 关闭文件，让FetchArtifact可以写入

	// 在函数结束时删除临时文件
	defer os.Remove(tempFilePath)

	oci, err := logic.NewOCI(k8s.NewK8sClient().Sdk, ociRef)
	if err != nil {
		self.JsonResponseWithServerError(http, fmt.Errorf("创建OCI客户端失败: %w", err))
		return
	}
	// 创建OCI客户端并获取文件
	err = oci.Download(http.Request.Context(), mediaType, tempFilePath)
	if err != nil {
		self.JsonResponseWithServerError(http, fmt.Errorf("获取OCI制品失败: %w", err))
		return
	}

	// 打开下载的文件
	file, err := os.Open(tempFilePath)
	if err != nil {
		self.JsonResponseWithServerError(http, fmt.Errorf("打开下载的文件失败: %w", err))
		return
	}
	defer file.Close()

	// 获取文件信息
	fileInfo, err := file.Stat()
	if err != nil {
		self.JsonResponseWithServerError(http, fmt.Errorf("获取文件信息失败: %w", err))
		return
	}

	// 设置响应头
	fileName := filepath.Base(ociRef)
	if mediaType == logic.MediaTypeIcon {
		http.Header("Content-Type", "image/png")
		fileName = "icon.png"
	} else if mediaType == logic.MediaTypeFilesJson {
		http.Header("Content-Type", "application/json")
		fileName = "files.json"
	} else if mediaType == logic.MediaTypeCodeZip || mediaType == logic.MediaTypeWebCodeZip {
		http.Header("Content-Type", "application/zip")
		if mediaType == logic.MediaTypeCodeZip {
			fileName = "code.zip"
		} else {
			fileName = "web-code.zip"
		}
	}

	http.Header("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, fileName))
	http.Header("Content-Length", fmt.Sprintf("%d", fileInfo.Size()))

	// 将文件内容发送到响应
	http.Writer.WriteHeader(200)
	_, err = io.Copy(http.Writer, file)
	if err != nil {
		slog.Error("发送文件内容失败", "error", err)
		// 此时已经开始发送响应，无法再发送错误信息
	}
}

func (self Zpk) BuildImageJob(http *gin.Context) {

	params := zpkk8stypes.BuildImageParams{}
	if !self.Validate(http, &params) {
		return
	}
	if params.DockerRegistry.Host == "registry.local.w7.cc" {
		params.HostNetwork = true
	}
	sdk := k8s.NewK8sClient()
	client, err := sdk.Channel(http.MustGet("k8s_token").(string))
	if err != nil {
		self.JsonResponseWithServerError(http, err)
		return
	}
	params.ServiceAccountName = client.GetServiceAccountName()
	if params.DockerRegistrySecretName != "" {
		dockerSecret, err := client.ClientSet.CoreV1().Secrets("default").Get(sdk.Ctx, params.DockerRegistrySecretName, metav1.GetOptions{})
		if err != nil {
			slog.Error("获取docker registry secret失败", "error", err)
		} else {
			// 解析.dockerconfigjson字段，获取用户名和密码
			var dockerConfig struct {
				Auths map[string]struct {
					Username string `json:"username"`
					Password string `json:"password"`
					Auth     string `json:"auth"`
				} `json:"auths"`
			}
			if err := json.Unmarshal(dockerSecret.Data[".dockerconfigjson"], &dockerConfig); err != nil {
				slog.Error("解析docker config json失败", "error", err)
			} else {
				for key, auth := range dockerConfig.Auths {
					if auth.Username != "" && auth.Password != "" {
						params.DockerRegistry.Username = auth.Username
						params.DockerRegistry.Password = auth.Password
						break
					}
					if key == "registry.local.w7.cc" {
						params.HostNetwork = true
						break
					}
				}
			}
		}
	}

	job := zpkk8s.ToZpkBuildJob(&params)
	if job == nil {
		self.JsonResponseWithServerError(http, errors.New("create job failed"))
		return
	}
	if job.Annotations == nil {
		job.Annotations = map[string]string{}
	}
	job.Annotations[jobgroupapi.Annotation] = "image-build"

	job, err = client.ClientSet.BatchV1().Jobs("default").Create(client.Ctx, job, metav1.CreateOptions{})
	if err != nil {
		self.JsonResponseWithServerError(http, err)
		return
	}
	self.JsonResponseWithoutError(http, job)
}

func (self Zpk) BuildImageCronJob(http *gin.Context) {

	params := zpkk8stypes.BuildImageParams{}
	if !self.Validate(http, &params) {
		return
	}
	client, err := k8s.NewK8sClient().Channel(http.MustGet("k8s_token").(string))
	if err != nil {
		self.JsonResponseWithServerError(http, err)
		return
	}
	params.ServiceAccountName = client.GetServiceAccountName()
	job := zpkk8s.ToZpkBuildCronJob(&params, params.Schedule)
	if job.Annotations == nil {
		job.Annotations = map[string]string{}
	}
	job.Annotations[jobgroupapi.Annotation] = "image-build"
	if job.Spec.JobTemplate.Annotations == nil {
		job.Spec.JobTemplate.Annotations = map[string]string{}
	}
	job.Spec.JobTemplate.Annotations[jobgroupapi.Annotation] = "image-build"
	job, err = client.ClientSet.BatchV1().CronJobs("default").Create(client.Ctx, job, metav1.CreateOptions{})
	if err != nil {
		self.JsonResponseWithServerError(http, err)
		return
	}
	self.JsonResponseWithoutError(http, job)
}

func (self Zpk) CreateBuildImageJob(http *gin.Context) {
	var spec buildimageapi.BuildImageSpec
	if err := http.ShouldBindJSON(&spec); err != nil {
		self.JsonResponseWithServerError(http, err)
		return
	}
	if spec.Namespace == "" || spec.Source.DownloadURL == "" || spec.TargetImage.Address == "" {
		self.JsonResponseWithServerError(http, errors.New("namespace, source.downloadUrl and targetImage.address are required"))
		return
	}
	sdk := k8s.NewK8sClient()
	client, err := sdk.Channel(http.MustGet("k8s_token").(string))
	if err != nil {
		self.JsonResponseWithServerError(http, err)
		return
	}
	if client.GetServiceAccountName() == "" || client.GetServiceAccountName() == "default" || client.GetServiceAccountName() == "unknown" {
		self.JsonResponseWithServerError(http, errors.New("a user service account is required"))
		return
	}
	spec.ServiceAccountName = client.GetServiceAccountName()
	job, err := buildimagejob.CrdSpecToJob(client.Ctx, spec)
	if err != nil {
		self.JsonResponseWithServerError(http, err)
		return
	}
	if job.Annotations == nil {
		job.Annotations = map[string]string{}
	}
	job.Annotations[jobgroupapi.Annotation] = "image-build"
	job.Annotations["w7panel.com/target-image"] = spec.TargetImage.Address
	if job.Labels == nil {
		job.Labels = map[string]string{}
	}
	job.Labels["w7panel.com/build-image"] = "true"
	job, err = client.ClientSet.BatchV1().Jobs(spec.Namespace).Create(client.Ctx, job, metav1.CreateOptions{})
	if err != nil {
		self.JsonResponseWithServerError(http, err)
		return
	}
	self.JsonResponseWithoutError(http, job)
}

// 本地安装制品库的域名
func (self Zpk) LocalZpkUrl(http *gin.Context) {
	instance := http.Query("instance")
	if instance == "" {
		instance = "w7-zpkv2"
	}
	sdk := k8s.NewK8sClient().Sdk
	ingressList, err := sdk.ClientSet.NetworkingV1().Ingresses("default").List(sdk.Ctx, metav1.ListOptions{LabelSelector: "app.kubernetes.io/instance=" + instance})
	if err != nil || len(ingressList.Items) == 0 {
		self.JsonResponseWithoutError(http, gin.H{
			"host":       "",
			"hasIngress": "false",
		})
		return
	}

	ingress := ingressList.Items[0]
	deployments, err := sdk.ClientSet.AppsV1().Deployments(ingress.GetNamespace()).List(sdk.Ctx, metav1.ListOptions{LabelSelector: "app.kubernetes.io/instance=" + instance})
	if err != nil || len(deployments.Items) == 0 {
		self.JsonResponseWithoutError(http, gin.H{
			"host":       "",
			"hasIngress": "false",
		})
		return
	}
	oauthToken := ""
	deployment := deployments.Items[0]
	container := deployment.Spec.Template.Spec.Containers[0]
	envs := container.Env
	for _, env := range envs {
		if env.Name == "OAUTH_TOKEN" {
			oauthToken = env.Value
		}
	}

	self.JsonResponseWithoutError(http, gin.H{
		"host":       ingressList.Items[0].Spec.Rules[0].Host,
		"hasIngress": len(ingressList.Items) > 0,
		"isHttps":    ingressList.Items[0].Spec.TLS != nil,
		"oauthToken": oauthToken,
	})
}
