package user

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/w7panel/w7panel/common/service/k8s"
	permissionservice "github.com/w7panel/w7panel/common/service/k8s/permission"
	k3ktypes "github.com/w7panel/w7panel/common/service/k8s/user/k3k/types"
	configv1alpha1 "github.com/w7panel/w7panel/k8s/pkg/apis/config/v1alpha1"
	userv1alpha1 "github.com/w7panel/w7panel/k8s/pkg/apis/user/v1alpha1"
	"golang.org/x/crypto/bcrypt"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/util/retry"
)

const (
	Kind       = userv1alpha1.Kind
	APIVersion = userv1alpha1.APIVersion
)

var GVR = userv1alpha1.GVR

type Spec = userv1alpha1.UserSpec
type W7Config = userv1alpha1.W7Config
type Base = userv1alpha1.UserBase
type BaseLogin = userv1alpha1.UserLogin
type BaseInfo = userv1alpha1.UserInfo
type OIDCIdentity = userv1alpha1.OIDCIdentity
type OIDCProfile = userv1alpha1.OIDCProfile

type User struct {
	Name      string
	Spec      Spec
	Object    *unstructured.Unstructured
	CreatedAt time.Time
}

func (u *User) ToTyped() *userv1alpha1.User {
	obj := &userv1alpha1.User{
		ObjectMeta: metav1.ObjectMeta{Name: u.Name},
		Spec:       u.Spec,
	}
	if u.Object != nil {
		obj.SetResourceVersion(u.Object.GetResourceVersion())
		obj.SetCreationTimestamp(u.Object.GetCreationTimestamp())
		obj.SetUID(u.Object.GetUID())
		obj.SetOwnerReferences(u.Object.GetOwnerReferences())
		obj.SetFinalizers(u.Object.GetFinalizers())
		obj.SetLabels(u.Object.GetLabels())
		obj.SetAnnotations(u.Object.GetAnnotations())
	}
	return obj
}

func Get(ctx context.Context, sdk *k8s.Sdk, name string) (*User, error) {
	obj, err := sdk.DynamicClient().Resource(GVR).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return nil, err
	}
	return FromUnstructured(obj)
}

func GetByConsoleID(ctx context.Context, sdk *k8s.Sdk, consoleID string) (*User, error) {
	list, err := sdk.DynamicClient().Resource(GVR).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, err
	}
	var found *User
	for i := range list.Items {
		u, err := FromUnstructured(&list.Items[i])
		if err != nil {
			return nil, err
		}
		if u.Spec.CloudUID() != consoleID {
			continue
		}
		if found != nil {
			return nil, fmt.Errorf("cloud 身份绑定冲突")
		}
		found = u
	}
	if found != nil {
		return Get(ctx, sdk, found.Name)
	}
	return nil, apierrors.NewNotFound(schema.GroupResource{Group: GVR.Group, Resource: GVR.Resource}, consoleID)
}

func FromUnstructured(obj *unstructured.Unstructured) (*User, error) {
	obj = obj.DeepCopy()
	normalizeUserFormat(obj)
	spec := Spec{}
	if raw, ok := obj.Object["spec"].(map[string]interface{}); ok {
		normalizeLegacyCloudFields(raw)
		if err := runtime.DefaultUnstructuredConverter.FromUnstructured(raw, &spec); err != nil {
			return nil, err
		}
	}
	return &User{Name: obj.GetName(), Spec: spec, Object: obj, CreatedAt: obj.GetCreationTimestamp().Time}, nil
}

func ToUnstructured(name string, spec Spec) (*unstructured.Unstructured, error) {
	specMap, err := runtime.DefaultUnstructuredConverter.ToUnstructured(&spec)
	if err != nil {
		return nil, err
	}
	return &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": APIVersion,
		"kind":       Kind,
		"metadata": map[string]interface{}{
			"name": name,
		},
		"spec": specMap,
	}}, nil
}

func Create(ctx context.Context, sdk *k8s.Sdk, name, password string, spec Spec) (*User, error) {
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		return nil, err
	}
	spec.Base.PasswordHash = string(hash)
	return CreateWithHash(ctx, sdk, name, spec)
}

func ResetPassword(ctx context.Context, sdk *k8s.Sdk, name, password string) error {
	u, err := Get(ctx, sdk, name)
	if err != nil {
		return err
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		return err
	}
	u.Spec.Base.PasswordHash = string(hash)
	_, err = UpdateSpec(ctx, sdk, name, u.Spec)
	return err
}

func UpdateSpec(ctx context.Context, sdk *k8s.Sdk, name string, spec Spec) (*User, error) {
	current, err := Get(ctx, sdk, name)
	if err != nil {
		return nil, err
	}
	spec = normalizeSpec(name, spec)

	if current.Spec.Base.Login.Nickname != spec.Base.Login.Nickname || current.Spec.Base.Login.Phone != spec.Base.Login.Phone {
		if err := validateLoginIdentifiers(ctx, sdk, name, spec); err != nil {
			return nil, err
		}
	}
	obj := current.Object.DeepCopy()
	// Keep namespace and identity metadata when updating panel profile fields.
	if err := prepareUserIdentity(ctx, sdk, obj, true); err != nil {
		return nil, err
	}
	specMap, err := runtime.DefaultUnstructuredConverter.ToUnstructured(&spec)
	if err != nil {
		return nil, err
	}
	existing, _ := obj.Object["spec"].(map[string]interface{})
	// Replace known fields, retaining extensions used by installed applications.
	known, _ := runtime.DefaultUnstructuredConverter.ToUnstructured(&current.Spec)
	existing = mergeKnownFields(existing, known, specMap)
	obj.Object["spec"] = existing
	if err := syncUserLoginLabels(obj); err != nil {
		return nil, err
	}
	updated, err := sdk.DynamicClient().Resource(GVR).Update(ctx, obj, metav1.UpdateOptions{})
	if err != nil {
		return nil, err
	}
	return FromUnstructured(updated)
}

func UpdateDomainWhiteList(ctx context.Context, sdk *k8s.Sdk, name string, whiteList []configv1alpha1.DomainWhiteItem) error {
	patch, err := json.Marshal(map[string]interface{}{"spec": map[string]interface{}{"domainWhiteList": whiteList}})
	if err != nil {
		return err
	}
	_, err = sdk.DynamicClient().Resource(GVR).Patch(ctx, name, types.MergePatchType, patch, metav1.PatchOptions{})
	return err
}

// UpdateLoginTime updates only spec.loginTime.  Login also refreshes the
// console token asynchronously, so using UpdateSpec with a stale UserSpec
// here could overwrite spec.cloud.thirdpartyCDToken.
func UpdateLoginTime(ctx context.Context, sdk *k8s.Sdk, name, loginTime string) error {
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		current, err := sdk.DynamicClient().Resource(GVR).Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			return err
		}
		if err := setLoginTime(current, loginTime); err != nil {
			return err
		}
		_, err = sdk.DynamicClient().Resource(GVR).Update(ctx, current, metav1.UpdateOptions{})
		return err
	})
}

func setLoginTime(obj *unstructured.Unstructured, loginTime string) error {
	return unstructured.SetNestedField(obj.Object, loginTime, "spec", "loginTime")
}

func Login(ctx context.Context, sdk *k8s.Sdk, username, password string) (*User, error) {
	u, err := ResolveLogin(ctx, sdk, username)
	if err != nil {
		return nil, err
	}
	if u.Spec.Base.PasswordHash == "" || bcrypt.CompareHashAndPassword([]byte(u.Spec.Base.PasswordHash), []byte(password)) != nil {
		return nil, fmt.Errorf("用户名密码错误")
	}
	return u, nil
}

func ResolvePermission(ctx context.Context, sdk *k8s.Sdk, u *User) (*configv1alpha1.Permission, error) {
	name := permissionservice.NormalizePermissionName(u.Spec.PermissionName)
	if name != "" {
		p, err := permissionservice.Get(ctx, sdk, name)
		if err == nil {
			permissionservice.EnsureBuiltinDefaults(p)
			return p, nil
		}
		return nil, err
	}
	if len(u.Spec.MenuRules) > 0 || len(u.Spec.APIRules) > 0 {
		return &configv1alpha1.Permission{Spec: configv1alpha1.PermissionSpec{
			Role:            role(u),
			MenuRules:       append([]string(nil), u.Spec.MenuRules...),
			APIRules:        append([]configv1alpha1.PermissionAPIRule(nil), u.Spec.APIRules...),
			Features:        u.Spec.Features,
			DomainWhiteList: append([]configv1alpha1.DomainWhiteItem(nil), u.Spec.DomainWhiteList...),
		}}, nil
	}
	switch role(u) {
	case permissionservice.FounderPermissionName:
		return permissionservice.Get(ctx, sdk, permissionservice.FounderPermissionName)
	case permissionservice.SuperPermissionName:
		return permissionservice.Get(ctx, sdk, permissionservice.SuperPermissionName)
	default:
		return permissionservice.Get(ctx, sdk, permissionservice.NormalPermissionName)
	}
}

func ExecutionServiceAccount(ctx context.Context, sdk *k8s.Sdk, u *User) (string, error) {
	p, err := ResolvePermission(ctx, sdk, u)
	if err != nil {
		return "", err
	}
	if p.Name != "" {
		if p.Spec.ParentPermission != "" {
			return permissionservice.NormalizePermissionName(p.Spec.ParentPermission), nil
		}
		return p.Name, nil
	}
	if u.Spec.PermissionName != "" {
		return permissionservice.NormalizePermissionName(u.Spec.PermissionName), nil
	}
	r := role(u)
	if r == "" {
		return permissionservice.NormalPermissionName, nil
	}
	return r, nil
}

func ToServiceAccount(u *User, namespace string) *corev1.ServiceAccount {
	annotations := map[string]string{
		"password":                    u.Spec.Base.PasswordHash,
		k3ktypes.W7_MENU_NAME:         u.Spec.PermissionName,
		k3ktypes.K3K_DEBUG:            boolString(u.Spec.Features.Debug),
		k3ktypes.W7_WEB_SHELL:         boolString(u.Spec.Features.Webshell),
		k3ktypes.W7_FILE_EDITTOR:      boolString(u.Spec.Features.Fileeditor),
		k3ktypes.W7_DOMAIN_WHITE_LIST: mustJSON(u.Spec.DomainWhiteList),
		"w7.cc/api":                   mustJSON(permissionservice.APIRulesToMap(u.Spec.APIRules)),
		k3ktypes.W7_MENU:              mustJSON(u.Spec.MenuRules),
		"w7.cc/login-time":            u.Spec.LoginTime,
		"w7.cc/console-openid":        u.Spec.CloudOpenID(),
		"w7.cc/console-nickname":      u.Spec.Base.Login.Nickname,
	}
	labels := map[string]string{
		k3ktypes.W7_USER_MODE: role(u),
		k3ktypes.W7_ROLE:      role(u),
		"w7.cc/demo-user":     boolString(u.Spec.DemoUser),
	}
	if u.Spec.CloudUID() != "" {
		labels[k3ktypes.W7_CONSOLE_ID] = u.Spec.CloudUID()
	}
	return &corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{
		Name:        u.Name,
		Namespace:   namespace,
		Labels:      labels,
		Annotations: annotations,
	}}
}

func FromServiceAccount(sa *corev1.ServiceAccount) Spec {
	annotations := sa.GetAnnotations()
	labels := sa.GetLabels()
	menu := []string{}
	_ = json.Unmarshal([]byte(annotations[k3ktypes.W7_MENU]), &menu)
	api := map[string][]string{}
	_ = json.Unmarshal([]byte(annotations["w7.cc/api"]), &api)
	whiteList := []configv1alpha1.DomainWhiteItem{}
	_ = json.Unmarshal([]byte(annotations[k3ktypes.W7_DOMAIN_WHITE_LIST]), &whiteList)
	return normalizeSpec(sa.Name, Spec{
		Base:           userv1alpha1.UserBase{PasswordHash: annotations["password"], Login: BaseLogin{Nickname: sa.Name}},
		UserMode:       labels[k3ktypes.W7_USER_MODE],
		Role:           labels[k3ktypes.W7_ROLE],
		PermissionName: annotations[k3ktypes.W7_MENU_NAME],
		MenuRules:      menu,
		APIRules:       permissionservice.APIMapToRules(api),
		Features: configv1alpha1.PermissionFeatures{
			Debug:      annotations[k3ktypes.K3K_DEBUG] == "true",
			Webshell:   annotations[k3ktypes.W7_WEB_SHELL] == "true",
			Fileeditor: annotations[k3ktypes.W7_FILE_EDITTOR] == "true",
		},
		DomainWhiteList: whiteList,
		DemoUser:        labels["w7.cc/demo-user"] == "true",
		Cloud:           &W7Config{UID: labels[k3ktypes.W7_CONSOLE_ID], OpenID: annotations["w7.cc/console-openid"]},
		LoginTime:       annotations["w7.cc/login-time"],
	})
}

func MigrateServiceAccounts(ctx context.Context, sdk *k8s.Sdk) error {
	list, err := sdk.ClientSet.CoreV1().ServiceAccounts(sdk.GetNamespace()).List(ctx, metav1.ListOptions{LabelSelector: "w7.cc/user-mode"})
	if err != nil {
		return err
	}
	for i := range list.Items {
		sa := &list.Items[i]
		if _, err := Get(ctx, sdk, sa.Name); err == nil {
			continue
		} else if !apierrors.IsNotFound(err) {
			return err
		}
		obj, err := ToUnstructured(sa.Name, FromServiceAccount(sa))
		if err != nil {
			return err
		}
		obj.SetLabels(sa.Labels)
		annotations := map[string]string{}
		for key, value := range sa.Annotations {
			if key != "password" {
				annotations[key] = value
			}
		}
		obj.SetAnnotations(annotations)
		if nickname := sa.Annotations["w7.cc/console-nickname"]; nickname != "" {
			_ = unstructured.SetNestedField(obj.Object, nickname, "spec", "cloud", "userInfo", "nickname")
		}
		if err := prepareUserIdentity(ctx, sdk, obj, true); err != nil {
			return err
		}
		if _, err := sdk.DynamicClient().Resource(GVR).Create(ctx, obj, metav1.CreateOptions{}); err != nil && !apierrors.IsAlreadyExists(err) {
			return err
		}
	}
	return nil
}

func CreateWithHash(ctx context.Context, sdk *k8s.Sdk, name string, spec Spec) (*User, error) {
	if spec.Base.Login.Nickname == "" && spec.Cloud == nil && spec.OIDC == nil {
		spec.Base.Login.Nickname = name
	}
	spec = normalizeSpec(name, spec)
	if err := validateLoginIdentifiers(ctx, sdk, name, spec); err != nil {
		return nil, err
	}
	obj, err := ToUnstructured(name, spec)
	if err != nil {
		return nil, err
	}
	if err := prepareUserIdentity(ctx, sdk, obj, false); err != nil {
		return nil, err
	}
	if err := validateIdentityBindings(ctx, sdk, obj, spec); err != nil {
		return nil, err
	}
	created, err := sdk.DynamicClient().Resource(GVR).Create(ctx, obj, metav1.CreateOptions{})
	if err != nil {
		return nil, err
	}
	return FromUnstructured(created)
}

func normalizeSpec(name string, spec Spec) Spec {
	if spec.UserMode == "" {
		spec.UserMode = spec.Role
	}
	if spec.UserMode == "" {
		spec.UserMode = permissionservice.NormalPermissionName
	}
	if spec.Role == "" {
		spec.Role = spec.UserMode
	}
	if spec.PermissionName == "" {
		switch spec.UserMode {
		case permissionservice.FounderPermissionName, permissionservice.SuperPermissionName, permissionservice.NormalPermissionName:
			spec.PermissionName = spec.UserMode
		}
	}
	if name == "admin" && spec.UserMode == "" {
		spec.UserMode = permissionservice.FounderPermissionName
		spec.Role = permissionservice.FounderPermissionName
		spec.PermissionName = permissionservice.FounderPermissionName
	}
	return spec
}

func normalizeLegacyCloudFields(spec map[string]interface{}) {
	copyStringIfEmpty(spec, "cloudId", "consoleId")
	copyStringIfEmpty(spec, "cloudOpenid", "consoleOpenid")
	copyStringIfEmpty(spec, "cloudNickname", "consoleNickname")
}

func copyStringIfEmpty(spec map[string]interface{}, to, from string) {
	if stringFromMap(spec, to) != "" {
		return
	}
	value := stringFromMap(spec, from)
	if value == "" {
		return
	}
	spec[to] = value
}

func stringFromMap(values map[string]interface{}, key string) string {
	value, ok := values[key].(string)
	if !ok {
		return ""
	}
	return value
}

func role(u *User) string {
	if u == nil {
		return permissionservice.NormalPermissionName
	}
	if u.Spec.Role != "" {
		return u.Spec.Role
	}
	if u.Spec.UserMode != "" {
		return u.Spec.UserMode
	}
	return permissionservice.NormalPermissionName
}

func boolString(v bool) string {
	if v {
		return "true"
	}
	return "false"
}

func mustJSON(v interface{}) string {
	b, _ := json.Marshal(v)
	return string(b)
}
