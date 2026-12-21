package console

import (
	"log"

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
