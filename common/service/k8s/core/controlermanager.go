package core

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/go-logr/logr"
	"github.com/w7panel/w7panel/common/helper"
	"github.com/w7panel/w7panel/common/service/k8s"
	"github.com/w7panel/w7panel/common/service/k8s/addon"
	"github.com/w7panel/w7panel/common/service/k8s/apiclient"
	"github.com/w7panel/w7panel/common/service/k8s/appgroup"
	"github.com/w7panel/w7panel/common/service/k8s/higress"
	"github.com/w7panel/w7panel/common/service/k8s/longhorn"
	microappservice "github.com/w7panel/w7panel/common/service/k8s/microapp"
	permissionservice "github.com/w7panel/w7panel/common/service/k8s/permission"
	"github.com/w7panel/w7panel/common/service/k8s/privatedns"
	"github.com/w7panel/w7panel/common/service/k8s/service"
	"github.com/w7panel/w7panel/common/service/k8s/site"
	"github.com/w7panel/w7panel/common/service/k8s/user"
	webhooklocal "github.com/w7panel/w7panel/common/service/k8s/webhook"
	"github.com/we7coreteam/w7-rangine-go/v2/pkg/support/facade"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	apiextensionsclientset "k8s.io/apiextensions-apiserver/pkg/client/clientset/clientset"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	"sigs.k8s.io/controller-runtime/pkg/webhook"
)

// slogr implements logr.LogSink interface

func NewWebhookServer(sdk *k8s.Sdk) (webhook.Server, error) {
	err := webhooklocal.PreparePanelCertificate(sdk)
	if err != nil {
		slog.Error("prepare webhook failed", "err", err)
		return nil, err
	}
	hookServer := webhook.NewServer(webhook.Options{
		Host:    "0.0.0.0",
		Port:    9443,
		CertDir: webhooklocal.CertDir,
	})

	webhooklocal.RegisterReadiness(hookServer)
	return hookServer, nil
}

func StartControlManager(ctx context.Context) error {
	// slog.Info("start control manager")
	// 设置controller-runtime的日志记录器
	// ctrl.SetLogger(logr.New(&slogr{logger: slog.Default()}))
	ctrl.SetLogger(logr.FromSlogHandler(slog.Default().Handler()))

	sdk := k8s.NewK8sClient().Sdk
	config, err := sdk.ToRESTConfig()
	if err != nil {
		return err
	}
	if helper.IsChildAgent() {
		crdClient, err := apiextensionsclientset.NewForConfig(config)
		if err != nil {
			return err
		}
		if err := childControllerCRDsReady(ctx, func(ctx context.Context, name string) (*apiextensionsv1.CustomResourceDefinition, error) {
			return crdClient.ApiextensionsV1().CustomResourceDefinitions().Get(ctx, name, metav1.GetOptions{})
		}); err != nil {
			return err
		}
	}
	options := manager.Options{Scheme: k8s.GetScheme()}
	if webhooklocal.PanelListenerEnabled() {
		slog.Info("webhook enabled")
		webhookserver, err := NewWebhookServer(sdk)
		if err != nil {
			slog.Error("webhook setup manager failed", "err", err)
			return err
		}
		options.WebhookServer = webhookserver
	}
	// options.BaseContext = sdk.Ctx
	mgr, err := manager.New(config, options)
	if err != nil {
		return err
	}
	//必须调用，否则会导致webhook server无法启动
	if webhooklocal.PanelListenerEnabled() {
		hookServer := mgr.GetWebhookServer()

		hookServer.Register("/mutate", &webhook.Admission{
			Handler: webhooklocal.MigrationAdmission(sdk.ClientSet, webhooklocal.NewResourceMutatorWithReader(mgr.GetClient(), sdk, mgr.GetAPIReader())),
		})
	}
	if !helper.IsChildAgent() {
		if err := apiclient.WatchCache(sdk.Ctx, mgr.GetCache()); err != nil {
			return err
		}
	}

	err = service.SvcSetupManager(mgr)
	if err != nil {
		return err
	}
	if err := appgroup.SetupScheduler(mgr); err != nil {
		return err
	}
	if err := microappservice.SetupMicroAppController(mgr); err != nil {
		slog.Error("setup MicroApp dependency controller failed", "err", err)
		return err
	}
	err = permissionservice.SetupPermissionController(mgr, sdk)
	if err != nil {
		slog.Error("setup permission controller failed", "err", err)
		return err
	}
	if err := user.SetupUserController(mgr); err != nil {
		slog.Error("setup user controller failed", "err", err)
		return err
	}
	err = user.SetupServiceAccountController(mgr, sdk)
	if err != nil {
		slog.Error("setup service account controller failed", "err", err)
		return err
	}
	err = addon.SetupControllers(mgr, sdk)
	if err != nil {
		slog.Error("setup addon controllers failed", "err", err)
		return err
	}
	if facade.GetConfig().GetBool("longhorn.watch") {
		err = longhorn.SetupPVCResizeController(mgr, sdk)
		if err != nil {
			slog.Error("setup PVC resize controller failed", "err", err)
			return err
		}
	}
	if facade.GetConfig().GetBool("higress.watch") || facade.GetConfig().GetBool("webhook.enabled") {
		if err := higress.SetupControllers(mgr); err != nil {
			return err
		}
	}

	if facade.GetConfig().GetBool("site.enabled") {
		err = site.SetupSiteController(mgr, sdk)
		if err != nil {
			slog.Error("setup site controller failed", "err", err)
			return err
		}
	}
	if facade.GetConfig().GetBool("privatedns.enabled") {
		err = privatedns.SetupPrivateDNSController(mgr, sdk)
		if err != nil {
			slog.Error("setup private dns controller failed", "err", err)
			return err
		}
	}
	//

	// cache.Init

	if err := mgr.Start(ctx); err != nil {
		slog.Error("manager start failed", "err", err)
		return err
	}
	return nil
}

// childControllerCRDsReady keeps controller-runtime from starting its informers
// while the child upgrade Job is still installing and migrating CRDs.
func childControllerCRDsReady(ctx context.Context, get func(context.Context, string) (*apiextensionsv1.CustomResourceDefinition, error)) error {
	for _, name := range []string{
		"appgroups.w7panel.com",
		"permissions.w7panel.com",
		"users.w7panel.com",
		"microapps.w7panel.com",
		"bootstrapinstalls.addon.w7panel.com",
		"installs.addon.w7panel.com",
	} {
		crd, err := get(ctx, name)
		if err != nil {
			return fmt.Errorf("子面板控制器等待 CRD %s: %w", name, err)
		}
		if name == "appgroups.w7panel.com" && crd.Annotations["w7panel.com/legacy-crd-migration-complete"] != "true" {
			return fmt.Errorf("子面板控制器等待 CRD 迁移完成")
		}
		established := false
		for _, condition := range crd.Status.Conditions {
			if condition.Type == apiextensionsv1.Established && condition.Status == apiextensionsv1.ConditionTrue {
				established = true
				break
			}
		}
		if !established {
			return fmt.Errorf("子面板控制器等待 CRD %s Established", name)
		}
	}
	return nil
}
