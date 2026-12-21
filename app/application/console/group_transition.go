package console

import (
	"context"
	"encoding/json"
	"log"
	"slices"

	"github.com/spf13/cobra"
	"github.com/w7panel/w7panel/common/service/k8s"
	"github.com/w7panel/w7panel/common/service/k8s/core"
	webhooklocal "github.com/w7panel/w7panel/common/service/k8s/webhook"
	"github.com/we7coreteam/w7-rangine-go/v2/pkg/support/facade"
	"github.com/we7coreteam/w7-rangine-go/v2/src/console"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"sigs.k8s.io/controller-runtime/pkg/webhook"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"
)

const migrationState = "w7panel-group-scope-v1"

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
	if facade.GetConfig().GetBool("webhook.enabled") {
		sdk := k8s.NewK8sClient().Sdk
		server, err := core.NewWebhookServer(sdk)
		if err != nil {
			log.Fatal(err)
		}
		client, err := sdk.ToSigClient()
		if err != nil {
			log.Fatal(err)
		}
		server.Register("/mutate", &webhook.Admission{Handler: migrationAdmission(sdk.ClientSet, webhooklocal.NewResourceMutator(client, sdk))})
		go func() {
			if err := server.Start(cmd.Context()); err != nil {
				log.Fatal(err)
			}
		}()
	}
	console.ServerStartCommand{}.Handle(cmd, nil)
}

// During a scope change only the upgrade Pod may restore the backed-up objects.
// Other webhook traffic continues to use the usual handlers.
func migrationAdmission(client kubernetes.Interface, next admission.Handler) admission.Handler {
	return admission.HandlerFunc(func(ctx context.Context, req admission.Request) admission.Response {
		// The upgrade shell patches existing tasks only in the temporary server.
		// The normal panel never relaxes the rule against rebinding batch objects.
		if req.Resource.Group == "batch" && req.Operation == "UPDATE" && req.SubResource == "" &&
			(req.Resource.Resource == "jobs" || req.Resource.Resource == "cronjobs") {
			state, err := client.CoreV1().ConfigMaps("kube-system").Get(ctx, migrationState, metav1.GetOptions{})
			if err == nil && state.Data["phase"] == "tasks" && state.Data["owner"] != "" &&
				req.UserInfo.Username != "" && req.UserInfo.Username == state.Data["user"] &&
				slices.Contains(req.UserInfo.Extra["authentication.kubernetes.io/pod-uid"], state.Data["owner"]) {
				return admission.Allowed("upgrading batch metadata")
			}
		}
		if req.Resource.Group != "w7panel.com" {
			return next.Handle(ctx, req)
		}
		// Orphan propagation updates the dependent and then removes the orphan
		// finalizer from the deleting owner. Do not reattach a MicroApp here.
		if req.Operation == "UPDATE" && (req.UserInfo.Username == "system:serviceaccount:kube-system:generic-garbage-collector" || req.UserInfo.Username == "system:kube-controller-manager") {
			if req.Resource.Resource == "microapps" {
				return admission.Allowed("garbage collector owner update")
			}
			if req.Resource.Resource == "appgroups" || req.Resource.Resource == "workloads" {
				var old, obj metav1.PartialObjectMetadata
				if json.Unmarshal(req.OldObject.Raw, &old) == nil && json.Unmarshal(req.Object.Raw, &obj) == nil && old.DeletionTimestamp != nil && slices.Contains(old.Finalizers, "orphan") && !slices.Contains(obj.Finalizers, "orphan") {
					return admission.Allowed("finished orphaning dependents")
				}
			}
		}
		if req.Resource.Resource != "appgroups" && req.Resource.Resource != "workloads" {
			return next.Handle(ctx, req)
		}
		state, err := client.CoreV1().ConfigMaps("kube-system").Get(ctx, migrationState, metav1.GetOptions{})
		if apierrors.IsNotFound(err) || (err == nil && (state.Data["phase"] == "complete" || state.Data["phase"] == "tasks")) {
			return next.Handle(ctx, req)
		}
		if err == nil && (state.Data["phase"] == "restore" || state.Data["phase"] == "rollback") && req.UserInfo.Username != "" && req.UserInfo.Username == state.Data["user"] {
			// Bound tokens carry a Pod UID on newer Kubernetes versions.
			podUIDs := req.UserInfo.Extra["authentication.kubernetes.io/pod-uid"]
			if len(podUIDs) == 0 || slices.Contains(podUIDs, state.Data["owner"]) {
				return admission.Allowed("restoring group snapshot")
			}
		}
		return admission.Denied("AppGroup and Workload upgrade in progress")
	})
}
