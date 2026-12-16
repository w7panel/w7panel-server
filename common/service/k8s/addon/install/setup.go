package install

import (
	"maps"
	"slices"

	"github.com/w7panel/w7panel/common/service/k8s"
	appgroupv1 "github.com/w7panel/w7panel/k8s/pkg/apis/appgroup/v1alpha1"
	installationv1 "github.com/w7panel/w7panel/k8s/pkg/apis/bootstrapinstallation/v1alpha1"
	installapi "github.com/w7panel/w7panel/k8s/pkg/apis/zpkinstall/v1alpha1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
)

// SetupControllers registers both addon lifecycle controllers with the shared manager.
func SetupControllers(mgr ctrl.Manager, sdk *k8s.Sdk) error {
	if err := installationv1.AddToScheme(mgr.GetScheme()); err != nil {
		return err
	}
	if err := installapi.AddToScheme(mgr.GetScheme()); err != nil {
		return err
	}
	return setupInstallationController(mgr, sdk)
}

func setupInstallationController(mgr ctrl.Manager, sdk *k8s.Sdk) error {
	installer := newZPKArtifactInstaller(sdk)
	kubeClient := mgr.GetClient()
	slots := newLeaseSlotsWithReader(mgr.GetAPIReader(), kubeClient, sdk.GetNamespace())
	register := func(kind recordKind, record client.Object) error {
		r := &InstallationReconciler{
			Client: kubeClient, recordReader: mgr.GetAPIReader(), kind: kind, Scheme: mgr.GetScheme(), installer: installer, slots: slots,
		}
		return ctrl.NewControllerManagedBy(mgr).
			For(record, builder.WithPredicates(predicate.Funcs{UpdateFunc: recordChanged})).
			Watches(&appgroupv1.AppGroup{}, handler.Funcs{DeleteFunc: r.enqueueDeletedAppGroup}).
			WithOptions(controller.Options{MaxConcurrentReconciles: 5}).Complete(r)
	}
	if err := register(bootstrapRecord, &installationv1.BootstrapInstallation{}); err != nil {
		return err
	}
	return register(installRecord, &installapi.Install{})
}

// Status is controller output. Progress and backoff use explicit requeues.
// Keep finalizer, migration hold, deletion and declaration changes observable.
func recordChanged(e event.UpdateEvent) bool {
	old, next := e.ObjectOld, e.ObjectNew
	return old.GetUID() != next.GetUID() || old.GetGeneration() != next.GetGeneration() ||
		!old.GetDeletionTimestamp().Equal(next.GetDeletionTimestamp()) ||
		!slices.Equal(old.GetFinalizers(), next.GetFinalizers()) ||
		!maps.Equal(old.GetAnnotations(), next.GetAnnotations()) ||
		!maps.Equal(old.GetLabels(), next.GetLabels())
}
