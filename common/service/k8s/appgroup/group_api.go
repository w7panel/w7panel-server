package appgroup

import (
	"context"
	"log/slog"

	"github.com/w7panel/w7panel/common/service/k8s"
	appv1 "github.com/w7panel/w7panel/k8s/pkg/apis/appgroup/v1alpha1"
	clientset "github.com/w7panel/w7panel/k8s/pkg/client/appgroup/clientset/versioned"
	v1alpha1Lister "github.com/w7panel/w7panel/k8s/pkg/client/appgroup/listers/appgroup/v1alpha1"
	"k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	sigclient "sigs.k8s.io/controller-runtime/pkg/client"
)

func GetAppgroupUseSdk(releaseName, namespace string, sdk *k8s.Sdk) (*appv1.AppGroup, error) {
	return GetByGroupName(appv1.ClusterName(namespace, releaseName), namespace, sdk)
}
func GetByGroupName(name, namespace string, sdk *k8s.Sdk) (*appv1.AppGroup, error) {

	client, err := sdk.ToSigClient()
	if err != nil {
		return nil, err
	}

	return GetAppgroup(name, namespace, client)
}
func GetAppgroup(name, namespace string, client sigclient.Client) (*appv1.AppGroup, error) {
	group := &appv1.AppGroup{}
	err := client.Get(context.Background(), sigclient.ObjectKey{Name: name}, group)
	return applicationGroup(namespace, group, err)
}

func applicationGroup(namespace string, group *appv1.AppGroup, err error) (*appv1.AppGroup, error) {
	if err != nil {
		return nil, err
	}
	if err := group.CheckNamespace(namespace); err != nil {
		return nil, err
	}
	return group.LogicalCopy(), nil
}

type AppGroupApi struct {
	sdk       *k8s.Sdk
	clientset *clientset.Clientset
	lister    v1alpha1Lister.AppGroupLister
}

func NewAppGroupApi(sdk *k8s.Sdk) (*AppGroupApi, error) {
	config, err := sdk.ToRESTConfig()
	if err != nil {
		return nil, err
	}
	clientset, err := clientset.NewForConfig(config)
	if err != nil {
		return nil, err
	}
	return &AppGroupApi{
		sdk:       sdk,
		clientset: clientset,
	}, nil
}

func (a *AppGroupApi) SetLister(lister v1alpha1Lister.AppGroupLister) {
	a.lister = lister
}

func (a *AppGroupApi) GetAppGroupList(namespace string) (*appv1.AppGroupList, error) {
	return a.GetAppGroupListByLabel(namespace, "")
}
func (a *AppGroupApi) GetAppGroupListByLabel(namespace, selector string) (*appv1.AppGroupList, error) {
	if namespace != "" {
		if selector != "" {
			selector += ","
		}
		selector += appv1.NamespaceLabel + "=" + namespace
	}
	list, err := a.clientset.AppgroupV1alpha1().AppGroups().List(a.sdk.Ctx, metav1.ListOptions{LabelSelector: selector})
	if err == nil {
		list.RestoreNamesAndNamespaces()
	}
	return list, err
}

func (a *AppGroupApi) GetAppGroupListByIdentifie(namespace string, identifie string) (*appv1.AppGroupList, error) {
	return a.GetAppGroupListByLabel(namespace, appv1.IdentifieLabel+"="+identifie)
}

func (a *AppGroupApi) GetAppGroup(namespace string, releaseName string) (*appv1.AppGroup, error) {
	return a.GetByGroupName(namespace, appv1.ClusterName(namespace, releaseName))
}

func (a *AppGroupApi) GetByGroupName(namespace, groupName string) (*appv1.AppGroup, error) {
	return a.GetByGroupNameContext(a.sdk.Ctx, namespace, groupName)
}

func (a *AppGroupApi) GetByGroupNameContext(ctx context.Context, namespace, groupName string) (*appv1.AppGroup, error) {
	g, err := a.clientset.AppgroupV1alpha1().AppGroups().Get(ctx, groupName, metav1.GetOptions{})
	return applicationGroup(namespace, g, err)
}

func (a *AppGroupApi) UpdateAppGroup(namespace string, group *appv1.AppGroup) (*appv1.AppGroup, error) {
	if _, err := SyncAppGroupLabels(group); err != nil {
		return nil, err
	}
	ensureStatusLists(&group.Status)
	out := group.DeepCopy()
	out.Namespace = namespace
	result, err := a.clientset.AppgroupV1alpha1().AppGroups().Update(a.sdk.Ctx, out.ClusterCopy(), metav1.UpdateOptions{})
	return result.LogicalCopy(), err
}

func (a *AppGroupApi) CreateGroup(namespace string, group *appv1.AppGroup) (*appv1.AppGroup, error) {
	if _, err := SyncAppGroupLabels(group); err != nil {
		return nil, err
	}
	ensureStatusLists(&group.Status)
	out := group.DeepCopy()
	out.Namespace = namespace
	result, err := a.clientset.AppgroupV1alpha1().AppGroups().Create(a.sdk.Ctx, out.ClusterCopy(), metav1.CreateOptions{})
	return result.LogicalCopy(), err
}

// The CRD requires arrays when status is written, including a scheduling-only update.
func ensureStatusLists(status *appv1.AppGroupStatus) {
	if status.Runtime.Items == nil {
		status.Runtime.Items = []appv1.AppGroupItemStatus{}
	}
	if status.Network != nil && status.Network.Domains == nil {
		status.Network.Domains = []string{}
	}
}

func (a *AppGroupApi) GetAppGroupRO(namespace string, name string) (*appv1.AppGroup, error) {
	group, err := a.lister.Get(name)
	return applicationGroup(namespace, group, err)
}

/*
*

	DeleteAppGroup 删除应用
*/
func (a *AppGroupApi) DeleteAppGroup(namespace string, name string) error {
	group, err := a.GetAppGroup(namespace, name)
	if err != nil {
		return err
	}
	return a.deleteAppGroup(group)
}

func (a *AppGroupApi) deleteAppGroup(group *appv1.AppGroup) error {
	return a.clientset.AppgroupV1alpha1().AppGroups().Delete(a.sdk.Ctx, group.GroupName(), metav1.DeleteOptions{Preconditions: &metav1.Preconditions{UID: &group.UID}})
}

func (a *AppGroupApi) UninstallStorePanel(ns string) error {
	groups, err := a.GetAppGroupList(ns)
	if err != nil {
		slog.Error("GetAppGroupList error", "error", err)
		return err
	}
	for _, group := range groups.Items {
		if !group.Spec.Installation().IsHelm && !group.DeletionTimestamp.IsZero() {
			continue
		}
		if group.Spec.Identifie == "w7panel" && group.Name != "w7panel" {
			err = a.deleteAppGroup(&group)
			if err != nil {
				slog.Error("DeleteAppGroup error", "error", err)
				return err
			}
		}
	}
	return nil
}

func (a *AppGroupApi) Persist(wapper *appgroupWrapper) (*appv1.AppGroup, error) {
	if wapper.exists {
		if wapper.IsEmpty() {
			if !wapper.Spec.Installation().IsHelm && wapper.IsDeleteEnabled() {
				return nil, a.deleteAppGroup(wapper.AppGroup)
			}
			// return nil, nil
		}
		if wapper.changed {
			_, err := a.UpdateAppGroup(wapper.Namespace, wapper.AppGroup)
			if err != nil {
				return nil, err
			}
		}
		if wapper.parent != nil && wapper.parent.IsChange() {
			if _, err := a.Persist(wapper.parent); err != nil {
				return nil, err
			}
		}
		return wapper.AppGroup, nil
	} else {
		return a.CreateGroup(wapper.Namespace, wapper.AppGroup)
	}
}

func (a *AppGroupApi) getAppGroupUseReadOnly(namespace string, name string) (*appv1.AppGroup, error) {
	if a.lister != nil {
		return a.GetAppGroupRO(namespace, name)
	}
	return a.GetByGroupName(namespace, name)
}

func (a *AppGroupApi) GetAppGroupWrapper(namespace string, groupName string, spec appv1.AppGroupSpec) *appgroupWrapper {
	if groupName == "" {
		return nil
	}
	group, err := a.getAppGroupUseReadOnly(namespace, groupName)
	exists := true
	if err != nil {
		if errors.IsNotFound(err) {
			// Only a newly discovered group needs a generated name.
			name := appv1.LogicalName(namespace, groupName)
			if name == "" || appv1.ClusterName(namespace, name) != groupName {
				return nil
			}
			exists = false
			if spec.Installation().Type == appv1.CUSTOM && spec.Source == "" {
				spec.Source = "local"
			}
			group = &appv1.AppGroup{
				ObjectMeta: metav1.ObjectMeta{
					Name:       name,
					Namespace:  namespace,
					Finalizers: []string{appv1.Finalizer},
				},
				TypeMeta: metav1.TypeMeta{
					Kind:       "AppGroup",
					APIVersion: appv1.SchemeGroupVersion.String(),
				},
				Status: appv1.AppGroupStatus{Install: appv1.InstallStatus{Phase: appv1.StatusDeployed}, Runtime: appv1.RuntimeStatus{Items: make([]appv1.AppGroupItemStatus, 0), Ready: true}},
				Spec:   spec,
			}
		}
	}
	if group == nil {
		return nil
	}
	wapper := NewAppGroupWrapper(group, exists)
	parentName := group.Labels[appv1.ParentLabel]
	if parentName != "" {
		parent, err := a.GetByGroupName(namespace, parentName)
		if err != nil {
			slog.Error("Get parent err", "err", err)
		}
		if parent != nil {
			wapper.SetParent(NewAppGroupWrapper(parent, true))
		}
	}
	return wapper
}
