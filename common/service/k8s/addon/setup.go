package addon

import (
	"github.com/w7panel/w7panel/common/service/k8s"
	"github.com/w7panel/w7panel/common/service/k8s/addon/install"
	ctrl "sigs.k8s.io/controller-runtime"
)

// SetupControllers registers the addon's feature controllers.
func SetupControllers(mgr ctrl.Manager, sdk *k8s.Sdk) error {
	return install.SetupControllers(mgr, sdk)
}
