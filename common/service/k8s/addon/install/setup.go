package install

import (
	"github.com/w7panel/w7panel/common/service/k8s"
	installationv1 "github.com/w7panel/w7panel/k8s/pkg/apis/bootstrapinstallation/v1alpha1"
	installapi "github.com/w7panel/w7panel/k8s/pkg/apis/zpkinstall/v1alpha1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/controller"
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
	reconciler := &InstallationReconciler{
		Client: kubeClient, kind: bootstrapRecord, Scheme: mgr.GetScheme(), installer: installer,
		slots: slots,
	}
	if err := ctrl.NewControllerManagedBy(mgr).
		For(&installationv1.BootstrapInstallation{}).
		WithOptions(controller.Options{MaxConcurrentReconciles: 5}).Complete(reconciler); err != nil {
		return err
	}
	namespaced := &InstallationReconciler{Client: kubeClient, kind: installRecord, Scheme: mgr.GetScheme(), installer: installer,
		slots: slots}
	return ctrl.NewControllerManagedBy(mgr).For(&installapi.Install{}).
		WithOptions(controller.Options{MaxConcurrentReconciles: 5}).Complete(namespaced)
}
