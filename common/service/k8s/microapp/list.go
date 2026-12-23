package microapp

import (
	"context"
	"errors"
	"log/slog"
	"strings"

	"github.com/samber/lo"
	"github.com/w7panel/w7panel/common/service/k8s"
	permissionservice "github.com/w7panel/w7panel/common/service/k8s/permission"
	zpktypes "github.com/w7panel/w7panel/common/service/k8s/zpk/types"
	appv1 "github.com/w7panel/w7panel/k8s/pkg/apis/appgroup/v1alpha1"
	microapp "github.com/w7panel/w7panel/k8s/pkg/apis/microapp/v1alpha1"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	sig "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
)

// ListTop returns the microapps visible to the authenticated panel role.
//
// Panel authentication stores that role separately from the short-lived
// Kubernetes credential. The credential intentionally has no K3K audience,
// so deriving the role from it would make every panel request look like the
// legacy "normal" role. Keep the token lookup only for non-panel callers that
// have not supplied an authenticated role yet.
func ListTop(t string, authenticatedRole string) (*microapp.MicroAppList, error) {
	role := listTopRole(t, authenticatedRole)
	if role == "" {
		return nil, errors.New("role is empty")
	}
	return ListByRole(role)
}

func ListByRole(role string) (*microapp.MicroAppList, error) {
	rootSdk := k8s.NewK8sClient().Sdk

	newList := &microapp.MicroAppList{}

	rootList, err := loadMicroAppList(rootSdk)
	if err != nil {
		return nil, err
	}
	rootList.Items = filterTopMicroApps(rootList.Items, role)

	rootList.Items = lo.Map(rootList.Items, func(item microapp.MicroApp, index int) microapp.MicroApp {
		filterMicroapp(&item, role)
		return item
	})

	lo.ForEach(rootList.Items, func(item microapp.MicroApp, index int) {
		if item.Labels != nil {
			if panelRoleBindingCount(item) > 1 || item.Labels["microapp.w7.cc/from"] == "root" {
				newList.Items = append(newList.Items, item)
			}
		}
	})

	return newList, nil
}

func listTopRole(token, authenticatedRole string) string {
	if role := strings.TrimSpace(authenticatedRole); role != "" {
		return role
	}
	return k8s.NewK8sToken(token).GetRole()
}

func panelRoleBindingCount(item microapp.MicroApp) int {
	return lo.CountBy(item.Spec.Bindings, func(binding microapp.Bindings) bool {
		return binding.Support == "thirdparty_cd" && permissionservice.IsPanelRole(binding.Name)
	})
}

func filterTopMicroApps(items []microapp.MicroApp, role string) []microapp.MicroApp {
	return lo.Filter(items, func(item microapp.MicroApp, _ int) bool {
		_, hasRole := item.Spec.ConfigV2.Props.RoleConfig[role]
		return isPrimaryMicroApp(item) && panelRoleBindingCount(item) > 1 && hasRole && !isPluginMicroApp(item)
	})
}

// Group ownership identifies the root application, independently of menu roles
// or display order. Menu discovery must not query AppGroup resources.
func isPrimaryMicroApp(item microapp.MicroApp) bool {
	if group := strings.TrimSpace(item.Labels[resourceGroupLabel]); group != "" {
		name := item.Name
		if item.Namespace == "default" && item.IsFromRoot() {
			name = strings.TrimSuffix(name, "-root")
		}
		return appv1.ClusterName(item.Namespace, name) == group
	}
	return false
}

func isPluginMicroApp(item microapp.MicroApp) bool {
	return item.Annotations[zpktypes.ResourceManifestType] == "gateway-plugin"
}

func ListInfo(t string, name string, namespace string) (*microapp.MicroApp, error) {
	token := k8s.NewK8sToken(t)
	role := token.GetRole()
	if role == "" {
		return nil, errors.New("role is empty")
	}
	if namespace == "" {
		namespace = "default"
	}
	clientSdk, err := k8s.NewK8sClient().Channel(t)
	if err != nil {
		return nil, err
	}
	rootSdk := k8s.NewK8sClient().Sdk
	useRoot := namespace == "default" && strings.HasSuffix(name, "-root")
	sdk := clientSdk
	if useRoot {
		name = strings.TrimSuffix(name, "-root")
		sdk = rootSdk
	}
	item, err := loadMicroApp(sdk, name, namespace)
	// Default shared applications retain the existing panel role-filtered lookup.
	if err != nil && namespace == "default" && !useRoot && (k8serrors.IsNotFound(err) || k8serrors.IsForbidden(err)) {
		item, err = loadMicroApp(rootSdk, name, namespace)
		useRoot = true
	}
	if err != nil {
		return nil, err
	}
	if useRoot {
		filterMicroapp(item, role)
	}
	return item, nil
}

func filterMicroapp(item *microapp.MicroApp, role string) {
	if item.Labels == nil {
		item.Labels = map[string]string{}
	}
	item.Labels["microapp.w7.cc/from"] = "root"
	// ListInfo resolves shared aliases only in default. Other spaces use the actual object name.
	if item.Namespace == "default" {
		item.Name += "-root"
	}
	if role == "founder" {
		return
	}
	item.Spec.Bindings = lo.Filter(item.Spec.Bindings, func(bindings microapp.Bindings, index int) bool {
		return bindingVisibleToRole(bindings, role)
	})
	newRole := item.Spec.ConfigV2.Props.RoleConfig[role]
	item.Spec.ConfigV2.Props.RoleConfig = map[string]microapp.Role{}
	item.Spec.ConfigV2.Props.RoleConfig[role] = newRole
}

func bindingVisibleToRole(binding microapp.Bindings, role string) bool {
	if role == "founder" {
		return true
	}
	if role == "super" { // super 管理员可以看到除 founder 外的角色菜单
		return binding.Name != "founder"
	}
	return binding.Name == role
}

func loadMicroApp(sdk *k8s.Sdk, name string, namespace string) (*microapp.MicroApp, error) {
	sigClient, err := sdk.ToSigClient()
	if err != nil {

		return nil, err
	}
	return getMicroApp(sdk.Ctx, sigClient, namespace, name)
}

func getMicroApp(ctx context.Context, reader sig.Reader, namespace, name string) (*microapp.MicroApp, error) {
	microapp := &microapp.MicroApp{}
	err := reader.Get(ctx, types.NamespacedName{Name: name, Namespace: namespace}, microapp)
	if err != nil {
		slog.Error("loadMicroApp", "err", err)
		return nil, err
	}
	return microapp, nil
}
func loadMicroAppList(sdk *k8s.Sdk) (*microapp.MicroAppList, error) {
	list := &microapp.MicroAppList{}
	sigClient, err := sdk.ToSigClient()
	if err != nil {

		return nil, err
	}
	err = sigClient.List(sdk.Ctx, list, &sig.ListOptions{})
	if err != nil {
		slog.Error("loadMicroAppList", "err", err)
		return nil, err
	}
	return list, nil
}

func patchRootMicroApp(sdk *k8s.Sdk, origin *microapp.MicroApp, role string) error {
	sigclient, err := sdk.ToSigClient()
	if err != nil {
		slog.Error("createMicroApp", "err", err)
		return err
	}
	item := origin.DeepCopy()
	item.Name = item.Name + "-root" //防止同名
	// itemCopy := item.DeepCopy()
	_, err = controllerutil.CreateOrPatch(sdk.Ctx, sigclient, item, func() error {
		item.Labels["microapp.w7.cc/from"] = "root"
		item.SetResourceVersion("")
		item.SetUID("")
		// 移除不属于当前角色的权限配置信息
		item.Spec.Bindings = origin.Spec.Bindings
		item.Spec.Bindings = lo.Filter(item.Spec.Bindings, func(bindings microapp.Bindings, index int) bool {
			return bindingVisibleToRole(bindings, role)
		})
		newRole := item.Spec.ConfigV2.Props.RoleConfig[role]
		item.Spec.ConfigV2.Props.RoleConfig = map[string]microapp.Role{}
		item.Spec.ConfigV2.Props.RoleConfig[role] = newRole
		return nil
	})
	return err
}

func delMicroApp(sdk *k8s.Sdk, item *microapp.MicroApp) error {
	sigclient, err := sdk.ToSigClient()
	if err != nil {
		slog.Error("createMicroApp", "err", err)
		return err
	}
	return sigclient.Delete(sdk.Ctx, item)
}
