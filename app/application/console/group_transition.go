package console

import (
	"log"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/spf13/cobra"
	"github.com/w7panel/w7panel/common/service/k8s"
	"github.com/w7panel/w7panel/common/service/k8s/core"
	webhooklocal "github.com/w7panel/w7panel/common/service/k8s/webhook"
	"github.com/we7coreteam/w7-rangine-go/v2/src/console"
	"sigs.k8s.io/controller-runtime/pkg/webhook"
)

// GroupTransition serves the panel while the upgrade Job replaces the CRDs.
// The deployment disables both watchers before launching this command.
type GroupTransition struct {
	console.Abstract
}

func (GroupTransition) GetName() string { return "server:group-transition" }
func (GroupTransition) GetDescription() string {
	return "升级期间提供面板 HTTP 和临时 Webhook 服务"
}
func (GroupTransition) Configure(*cobra.Command) {}

func (GroupTransition) Handle(cmd *cobra.Command, args []string) {
	// The upgrade Job can finish before this Pod labels itself as transitional.
	// Check from the Pod as well so a missed Job restart cannot strand the panel.
	go func() {
		check := func() bool {
			path := filepath.Join(os.Getenv("KO_DATA_PATH"), "shell", "start-panel.sh")
			return exec.CommandContext(cmd.Context(), "sh", path, "--ready").Run() == nil
		}
		if check() {
			slog.Info("CRD 迁移已完成，重启过渡态面板")
			os.Exit(0)
		}
		ticker := time.NewTicker(5 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-cmd.Context().Done():
				return
			case <-ticker.C:
				if check() {
					slog.Info("CRD 迁移已完成，重启过渡态面板")
					os.Exit(0)
				}
			}
		}
	}()
	if webhooklocal.PanelListenerEnabled() {
		sdk := k8s.NewK8sClient().Sdk
		server, err := core.NewWebhookServer(sdk)
		if err != nil {
			log.Fatal(err)
		}
		client, err := sdk.ToSigClient()
		if err != nil {
			log.Fatal(err)
		}
		server.Register("/mutate", &webhook.Admission{Handler: webhooklocal.MigrationAdmission(sdk.ClientSet, webhooklocal.NewResourceMutator(client, sdk))})
		go func() {
			if err := server.Start(cmd.Context()); err != nil {
				log.Fatal(err)
			}
		}()
	}
	console.ServerStartCommand{}.Handle(cmd, nil)
}
