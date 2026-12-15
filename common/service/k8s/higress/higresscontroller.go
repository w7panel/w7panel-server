package higress

import (
	"context"
	"time"

	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/wait"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
)

func SetupControllers(mgr ctrl.Manager) error {
	return mgr.Add(manager.RunnableFunc(func(ctx context.Context) error {
		if err := wait.PollUntilContextCancel(ctx, 2*time.Second, true, func(context.Context) (bool, error) {
			for _, kind := range []schema.GroupVersionKind{rvProxyKind, mcpBridgeKind} {
				if _, err := mgr.GetRESTMapper().RESTMapping(kind.GroupKind(), kind.Version); err != nil {
					return false, nil
				}
			}
			return true, nil
		}); err != nil {
			return nil
		}
		if err := setupRvProxy(mgr); err != nil {
			return err
		}
		return setupMcpBridge(mgr)
	}))
}

func setupMcpBridge(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).Named("mcpbridge").
		For(resourceOfKind(mcpBridgeKind)).
		WithEventFilter(predicate.NewPredicateFuncs(func(obj client.Object) bool {
			return obj.GetName() != "default" || obj.GetNamespace() == "higress-system"
		})).
		Complete(&mcpBridgeReconciler{Client: mgr.GetClient()})
}

type mcpBridgeReconciler struct{ client.Client }

func (r *mcpBridgeReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	return ctrl.Result{}, syncMcpBridge(ctx, r.Client, req.Name, req.Namespace)
}
