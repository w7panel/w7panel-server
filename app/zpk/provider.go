package zpk

import (
	"github.com/gin-gonic/gin"
	consolezpk "github.com/w7panel/w7panel/app/zpk/console"
	controller "github.com/w7panel/w7panel/app/zpk/http"
	"github.com/w7panel/w7panel/common/middleware"
	"github.com/we7coreteam/w7-rangine-go/v2/pkg/support/console"
	httpserver "github.com/we7coreteam/w7-rangine-go/v2/src/http/server"
)

type Provider struct {
}

func (p Provider) Register(httpServer *httpserver.Server, console console.Console) {
	p.RegisterHttpRoutes(httpServer)

	console.RegisterCommand(new(consolezpk.HelmCmd))
	console.RegisterCommand(new(consolezpk.HelmCheckCmd))
	console.RegisterCommand(new(consolezpk.SiteManagerCmd))
	console.RegisterCommand(new(consolezpk.MetricsUpgrade))
	console.RegisterCommand(new(consolezpk.LonghornUpgrade))
	console.RegisterCommand(new(consolezpk.HigressUpgrade))

}

func (p Provider) RegisterHttpRoutes(server *httpserver.Server) {
	server.RegisterRouters(func(engine *gin.Engine) {

		localApiGroup := engine.Group("/panel-api/v1/zpk").Use(middleware.Cors{}.Process)
		{
			localApiGroup.GET("/config", middleware.Auth{}.Process, controller.Zpk{}.GetConfig) //ManifestPackge RequireLimit 判断是否共享环境
			localApiGroup.GET("/", middleware.Auth{}.Process, controller.Zpk{}.List)            //安装列表
			localApiGroup.PUT("/install", middleware.Auth{}.Process, controller.Zpk{}.Install)  // 安装或更新
			localApiGroup.POST("/crds/upgrade-check", middleware.Auth{}.Process, controller.Zpk{}.UpgradeCRDs)
			localApiGroup.POST("/crds/install-check", middleware.Auth{}.Process, controller.Zpk{}.InstallCRDs)
			localApiGroup.POST("/crds/uninstall-check", middleware.Auth{}.Process, controller.Zpk{}.UninstallCRDCheck)
			localApiGroup.POST("/crds/prepare-uninstall", middleware.Auth{}.Process, controller.Zpk{}.PrepareUninstallCRDs)
			localApiGroup.POST("/crds/uninstall", middleware.Auth{}.Process, controller.Zpk{}.UninstallWithCRDs)
			localApiGroup.GET("/upgrade-info", middleware.Auth{}.Process, controller.Zpk{}.UpgradeInfo)              // 更新信息
			localApiGroup.Any("/build-image-success", controller.Zpk{}.BuildImageSuccess)                            // 不做任何处理 直接返回200 构建镜像成功回调
			localApiGroup.GET("/trandition/env", middleware.Auth{}.Process, controller.Zpk{}.TranditionList)         // 传统应用环境
			localApiGroup.POST("/trandition/install", middleware.Auth{}.Process, controller.Zpk{}.InstallTrandition) // 传统应用安装
			localApiGroup.GET("/out-depends/env", middleware.Auth{}.Process, controller.Zpk{}.OutDependEnv)          // 外部依赖环境变量
			localApiGroup.POST("/helm/memory", middleware.Auth{}.Process, controller.Zpk{}.GenHelmMemory)            // 外部依赖环境变量
			localApiGroup.GET("/helm/chart-yaml", middleware.Auth{}.Process, controller.Zpk{}.ChartYaml)             // 获取chart.yaml
			localApiGroup.GET("/last-version/env", middleware.Auth{}.Process, controller.Zpk{}.LastVersionEnv)       // 更新时候 需要获取上次配置的环境变量
			localApiGroup.GET("/oci/down/*oci", controller.Zpk{}.OciDown)
			// OCI下载
			localApiGroup.POST("/buildimage/job", middleware.Auth{}.Process, controller.Zpk{}.BuildImageJob) // 构建镜像job
			localApiGroup.POST("/buildimage/create", middleware.Auth{}.Process, controller.Zpk{}.CreateBuildImageJob)
			localApiGroup.POST("/buildimage/cronjob", middleware.Auth{}.Process, controller.Zpk{}.BuildImageCronJob) // 构建镜像定时job
			localApiGroup.GET("/local-url", middleware.Auth{}.Process, controller.Zpk{}.LocalZpkUrl)                 // 构建镜像定时job
		}

	})
}
