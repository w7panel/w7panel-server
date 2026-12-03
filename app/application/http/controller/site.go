package controller

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	stdhttp "net/http"
	"os"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	microappsettingv1alpha1 "github.com/w7panel/w7panel/k8s/pkg/apis/microappsetting/v1alpha1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/w7panel/w7panel/common/helper"
	"github.com/w7panel/w7panel/common/service/k8s"
	loginconfig "github.com/w7panel/w7panel/common/service/k8s/loginconfig"
	"github.com/w7panel/w7panel/common/service/k8s/site"
	"github.com/we7coreteam/w7-rangine-go/v2/pkg/support/facade"
	"github.com/we7coreteam/w7-rangine-go/v2/src/http/controller"
)

type Site struct {
	controller.Abstract
}

const globalMicroAppSettingName = "default"

const registriesFilePath = "/etc/rancher/k3s/registries.yaml"

func (self Site) GetRegistries(http *gin.Context) {
	if helper.IsK3kVirtual() || helper.IsK3kShared() {
		if !helper.IsAgent() {
			data, err := readRegistriesFromAgent(http.Request.Context())
			if err != nil {
				self.JsonResponseWithError(http, err, 500)
				return
			}
			http.String(200, string(data))
			return
		}
		data, err := os.ReadFile(registriesFilePath)
		if errors.Is(err, os.ErrNotExist) {
			http.String(200, "")
			return
		}
		if err != nil {
			self.JsonResponseWithError(http, err, 500)
			return
		}
		http.String(200, string(data))
		return
	}

	sdk := k8s.NewK8sClient()
	configMap, err := sdk.ClientSet.CoreV1().ConfigMaps(sdk.GetNamespace()).Get(http, "registries", metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		http.String(200, "")
		return
	}
	if err != nil {
		self.JsonResponseWithError(http, err, 500)
		return
	}
	http.String(200, configMap.Data["default.cnf"])
}

func (self Site) SaveRegistries(http *gin.Context) {
	var request struct {
		Data *string `json:"data"`
	}
	if err := http.ShouldBindJSON(&request); err != nil {
		self.JsonResponseWithError(http, err, 400)
		return
	}
	if request.Data == nil {
		self.JsonResponseWithError(http, errors.New("data is required"), 400)
		return
	}
	if _, err := helper.YamlParse([]byte(*request.Data)); err != nil {
		self.JsonResponseWithError(http, err, 400)
		return
	}

	if helper.IsK3kVirtual() || helper.IsK3kShared() {
		if !helper.IsAgent() {
			if err := writeRegistriesToAgent(http.Request.Context(), []byte(*request.Data)); err != nil {
				self.JsonResponseWithError(http, err, 500)
				return
			}
			http.Status(stdhttp.StatusNoContent)
			return
		}
		if err := helper.WriteFileAtomic(registriesFilePath, []byte(*request.Data)); err != nil {
			self.JsonResponseWithError(http, err, 500)
			return
		}
		http.Status(stdhttp.StatusNoContent)
		return
	}

	sdk := k8s.NewK8sClient()
	client := sdk.ClientSet.CoreV1().ConfigMaps(sdk.GetNamespace())
	configMap, err := client.Get(http, "registries", metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		_, err = client.Create(http, &corev1.ConfigMap{
			ObjectMeta: metav1.ObjectMeta{Name: "registries", Namespace: sdk.GetNamespace(), Annotations: map[string]string{"title": "镜像仓库"}, Labels: map[string]string{"data-hash": time.Now().Format("20060102150405.000000000"), "w7.cc/noauth": "true"}},
			Data:       map[string]string{"default.cnf": *request.Data},
		}, metav1.CreateOptions{})
	} else if err == nil {
		if configMap.Data == nil {
			configMap.Data = make(map[string]string)
		}
		if configMap.Labels == nil {
			configMap.Labels = make(map[string]string)
		}
		configMap.Data["default.cnf"] = *request.Data
		configMap.Labels["data-hash"] = time.Now().Format("20060102150405.000000000")
		_, err = client.Update(http, configMap, metav1.UpdateOptions{})
	}
	if err != nil {
		self.JsonResponseWithError(http, err, 500)
		return
	}
	http.Status(stdhttp.StatusNoContent)
}

func readRegistriesFromAgent(ctx context.Context) ([]byte, error) {
	sdk, pod, err := serverAgentPod(ctx)
	if err != nil {
		return nil, err
	}
	data, stderr, err := sdk.RunExecOutput(ctx, pod.Namespace, pod.Name, pod.Spec.Containers[0].Name, []string{"sh", "-c", "test ! -f " + registriesFilePath + " || cat " + registriesFilePath})
	if err != nil {
		return nil, fmt.Errorf("read registries from agent pod %q: %w (%s)", pod.Name, err, strings.TrimSpace(string(stderr)))
	}
	return data, nil
}

func writeRegistriesToAgent(ctx context.Context, data []byte) error {
	sdk, pod, err := serverAgentPod(ctx)
	if err != nil {
		return err
	}
	encoded := base64.StdEncoding.EncodeToString(data)
	command := "printf '%s' '" + encoded + "' | base64 -d > " + registriesFilePath + ".tmp && mv " + registriesFilePath + ".tmp " + registriesFilePath
	_, stderr, err := sdk.RunExecOutput(ctx, pod.Namespace, pod.Name, pod.Spec.Containers[0].Name, []string{"sh", "-c", command})
	if err != nil {
		return fmt.Errorf("write registries through agent pod %q: %w (%s)", pod.Name, err, strings.TrimSpace(string(stderr)))
	}
	return nil
}

func (self Site) Beian(http *gin.Context) {
	if helper.IsChildAgent() {
		setting, err := childSiteSetting(http)
		if err != nil {
			http.AbortWithStatus(stdhttp.StatusBadGateway)
			return
		}
		if setting != nil {
			self.JsonResponseWithoutError(http, microAppFilingResponse(setting.Spec.General.Filing))
		} else {
			self.JsonSuccessResponse(http)
		}
		return
	}
	sdk := k8s.NewK8sClient()
	if setting, err := getGlobalMicroAppSetting(http, sdk.Sdk); err == nil && hasMicroAppFiling(setting.Spec.General.Filing) {
		self.JsonResponseWithoutError(http, microAppFilingResponse(setting.Spec.General.Filing))
		return
	}

	obj, err := sdk.GetConfigCRD(http.Request.Context(), k8s.FilingConfigGVR, k8s.FilingConfigName)
	if err != nil {
		self.JsonSuccessResponse(http)
		return
	}

	self.JsonResponseWithoutError(http, filingConfigResponse(k8s.ParseFilingConfigCRDSpec(obj)))
}

func (self Site) Beian2(http *gin.Context) {
	if helper.IsChildAgent() {
		self.Beian(http)
		return
	}
	sdk := k8s.NewK8sClientInner()
	if setting, err := getGlobalMicroAppSetting(http, sdk); err == nil && hasMicroAppFiling(setting.Spec.General.Filing) {
		self.JsonResponseWithoutError(http, microAppFilingResponse(setting.Spec.General.Filing))
		return
	}

	obj, err := sdk.GetConfigCRD(http.Request.Context(), k8s.FilingConfigGVR, k8s.FilingConfigName)
	if err != nil {
		self.JsonSuccessResponse(http)
		return
	}

	self.JsonResponseWithoutError(http, filingConfigResponse(k8s.ParseFilingConfigCRDSpec(obj)))
}

func filingConfigResponse(spec k8s.FilingConfigCRDSpec) gin.H {
	response := gin.H{}
	if spec.IcpNumber != "" {
		response["icpnumber"] = spec.IcpNumber
	}
	if spec.Number != "" {
		response["number"] = spec.Number
	}
	if spec.Location != "" {
		response["location"] = spec.Location
	}
	if spec.License != "" {
		response["license"] = spec.License
	}
	if spec.Tbol != "" {
		response["tbol"] = spec.Tbol
	}
	return response
}

func microAppFilingResponse(spec microappsettingv1alpha1.FilingSettings) gin.H {
	response := gin.H{}
	if spec.ICP != "" {
		response["icpnumber"] = spec.ICP
	}
	if spec.PublicSecurityNetworkFiling != "" {
		response["location"] = spec.PublicSecurityNetworkFiling
	}
	if spec.PublicSecurityNetworkFilingNumber != "" {
		response["number"] = spec.PublicSecurityNetworkFilingNumber
	} else if spec.PublicSecurityNetworkFiling != "" {
		response["number"] = spec.PublicSecurityNetworkFiling
	}
	if spec.ElectronicBusinessLicense != "" {
		response["license"] = spec.ElectronicBusinessLicense
	}
	if spec.ValueAddedTelecomBusinessLicense != "" {
		response["tbol"] = spec.ValueAddedTelecomBusinessLicense
	}
	return response
}

func hasMicroAppFiling(spec microappsettingv1alpha1.FilingSettings) bool {
	return spec.ICP != "" ||
		spec.PublicSecurityNetworkFiling != "" ||
		spec.PublicSecurityNetworkFilingNumber != "" ||
		spec.ElectronicBusinessLicense != "" ||
		spec.ValueAddedTelecomBusinessLicense != ""
}

func (self Site) K3kConfig(http *gin.Context) {
	if helper.IsChildAgent() {
		setting, err := childSiteSetting(http)
		if err != nil {
			http.AbortWithStatus(stdhttp.StatusBadGateway)
			return
		}
		response := gin.H{}
		if setting != nil && setting.Spec.Login.IndexPage != "" {
			response["indexpage"] = setting.Spec.Login.IndexPage
		}
		self.JsonResponseWithoutError(http, response)
		return
	}
	sdk := k8s.NewK8sClient()
	response := gin.H{}
	if setting, err := getGlobalMicroAppSetting(http, sdk.Sdk); err == nil && setting.Spec.Login.IndexPage != "" {
		response["indexpage"] = setting.Spec.Login.IndexPage
	}
	self.JsonResponseWithoutError(http, response)
}

func (self Site) InitUser(http *gin.Context) {
	releaseName := facade.Config.GetString("app.helm_release_name")
	sdk := k8s.NewK8sClient()

	response := gin.H{
		"canInitUser":          "false",
		"allowConsoleRegister": "false",
		"captchaEnabled":       "false",
	}

	_, err := sdk.ClientSet.CoreV1().ConfigMaps(sdk.GetNamespace()).Get(http, releaseName+"-init-user", metav1.GetOptions{})
	if err == nil {
		response["canInitUser"] = "true"
	}

	if facade.Config.GetBool("captcha.enabled") {
		response["captchaEnabled"] = "true"
	}

	if helper.IsChildAgent() {
		if setting, err := childSiteSetting(http); err == nil && setting != nil {
			response["allowConsoleRegister"] = boolString(setting.Spec.Login.RegistrationEnabled)
		}
	} else if setting, err := getGlobalMicroAppSetting(http, sdk.Sdk); err == nil {
		response["allowConsoleRegister"] = boolString(setting.Spec.Login.RegistrationEnabled)
	}
	self.JsonResponseWithoutError(http, response)
}

// LoginConfig only exposes the provider state needed before authentication. The
// management UI reads the cluster-scoped CRD through the authenticated proxy.
func (self Site) LoginConfig(http *gin.Context) {
	if !helper.IsChildAgent() {
		self.JsonResponseWithoutError(http, gin.H{"oidcEnabled": false, "childCluster": false})
		return
	}
	config, err := loginconfig.Get(http.Request.Context(), k8s.NewK8sClient().Sdk)
	if err != nil {
		self.JsonResponseWithoutError(http, gin.H{"oidcEnabled": false, "childCluster": true})
		return
	}
	oidc, ok := loginconfig.Provider(config, "oidc")
	self.JsonResponseWithoutError(http, gin.H{"oidcEnabled": ok && oidc.Enabled, "childCluster": true})
}

func boolString(value bool) string {
	if value {
		return "true"
	}
	return "false"
}

func getGlobalMicroAppSetting(http *gin.Context, sdk *k8s.Sdk) (*microappsettingv1alpha1.MicroAppSetting, error) {
	return site.GetGlobalMicroAppSetting(http, sdk)
}

func (self Site) Lianxi(http *gin.Context) {
	if helper.IsChildAgent() {
		setting, err := childSiteSetting(http)
		if err != nil {
			http.AbortWithStatus(stdhttp.StatusBadGateway)
			return
		}
		items := []gin.H{}
		if setting != nil {
			items = microAppContactItems(setting.Spec.General.ContactConfigs)
		}
		self.JsonResponseWithoutError(http, gin.H{"items": items})
		return
	}
	sdk := k8s.NewK8sClient()
	if setting, err := getGlobalMicroAppSetting(http, sdk.Sdk); err == nil && len(setting.Spec.General.ContactConfigs) > 0 {
		self.JsonResponseWithoutError(http, gin.H{"items": microAppContactItems(setting.Spec.General.ContactConfigs)})
		return
	}

	list, err := sdk.DynamicClient().Resource(k8s.ContactConfigGVR).List(http.Request.Context(), metav1.ListOptions{})
	if err != nil {
		self.JsonResponseWithoutError(http, gin.H{"items": []gin.H{}})
		return
	}
	self.JsonResponseWithoutError(http, list)

}

func childSiteSetting(ctx *gin.Context) (*microappsettingv1alpha1.MicroAppSetting, error) {
	data, err := site.FetchMainSettings(ctx.Request.Context())
	if err != nil {
		return nil, err
	}
	return site.MainSiteSetting(data)
}

func microAppContactItems(configs []microappsettingv1alpha1.ContactConfigSettings) []gin.H {
	items := make([]gin.H, 0, len(configs))
	for index, config := range configs {
		name := config.Name
		if name == "" {
			name = "contact-us"
		}
		items = append(items, gin.H{
			"metadata": gin.H{
				"name": name,
			},
			"spec": gin.H{
				"type":     config.Type,
				"link":     config.Link,
				"text":     config.Text,
				"name":     config.Name,
				"showName": config.ShowName,
				"selicon":  config.SelIcon,
				"icon":     config.Icon,
				"qrcode":   config.Qrcode,
				"style":    config.Style,
				"index":    contactIndex(config.Index, index),
			},
		})
	}
	return items
}

func contactIndex(value int32, fallback int) int32 {
	if value > 0 {
		return value
	}
	return int32(fallback + 1)
}

func (self Site) NoAuthConfigMap(http *gin.Context) {
	sdk := k8s.NewK8sClient()
	name := http.Param("name")

	configMap, err := sdk.ClientSet.CoreV1().ConfigMaps(sdk.GetNamespace()).Get(http, name, metav1.GetOptions{})
	if err != nil {
		self.JsonResponseWithoutError(http, corev1.ConfigMap{})
		return
	}
	if configMap.Labels == nil {
		configMap.Labels = make(map[string]string)
	}
	if configMap.Labels["w7.cc/noauth"] != "true" {
		self.JsonResponseWithoutError(http, corev1.ConfigMap{})
		return
	}
	self.JsonResponseWithoutError(http, configMap)

}

func (self Site) Registries(http *gin.Context) {
	sdk := k8s.NewK8sClient()
	// name := http.Param("name")

	configMap, err := sdk.ClientSet.CoreV1().ConfigMaps(sdk.GetNamespace()).Get(http, "registries", metav1.GetOptions{})
	if err != nil {
		self.JsonResponseWithoutError(http, corev1.ConfigMap{})
		return
	}
	if configMap.Data["default.cnf"] != "" {
		cfg := configMap.Data["default.cnf"]
		_, err := helper.YamlParse([]byte(cfg))
		if err != nil {
			self.JsonResponseWithoutError(http, "")
			return
		}
		//TO yaml string

		// cfg2, err := yaml.Marshal(result)
		// if err != nil {
		// 	self.JsonResponseWithoutError(http, "")
		// 	return
		// }
		http.String(200, string(cfg))
		return

	}

	self.JsonResponseWithoutError(http, "")

}
