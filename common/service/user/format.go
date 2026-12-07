package user

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"strings"

	"github.com/google/uuid"
	"github.com/w7panel/w7panel/common/service/k8s"
	userv1alpha1 "github.com/w7panel/w7panel/k8s/pkg/apis/user/v1alpha1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/client-go/util/retry"
)

// ErrOIDCRegistrationDisabled indicates an unknown identity cannot self-register.
var ErrOIDCRegistrationDisabled = errors.New("OIDC 用户未在当前集群创建，且注册未启用")

// normalizeUserFormat only transforms a copy/in-flight object. Presence of base,
// including explicitly empty values, wins over legacy fields. Unknown fields stay.
func normalizeUserFormat(obj *unstructured.Unstructured) {
	spec, ok := obj.Object["spec"].(map[string]interface{})
	if !ok {
		return
	}
	normalizeLegacyCloudFields(spec)
	existingCloud, _ := spec["cloud"].(map[string]interface{})
	info, _ := existingCloud["userInfo"].(map[string]interface{})
	base, hasBase := spec["base"].(map[string]interface{})
	if !hasBase {
		base = map[string]interface{}{}
	}
	login, _ := base["login"].(map[string]interface{})
	if login == nil {
		login = map[string]interface{}{}
	}
	profile, _ := base["info"].(map[string]interface{})
	if profile == nil {
		profile = map[string]interface{}{}
	}
	if obj.GetAnnotations()[userv1alpha1.UserFormatAnnotation] != userv1alpha1.UserFormatVersion {
		if _, exists := base["passwordHash"]; !exists {
			if hash := stringFromMap(spec, "passwordHash"); hash != "" {
				base["passwordHash"] = hash
			}
		}
		if _, exists := login["nickname"]; !exists {
			nickname := stringFromMap(spec, "cloudNickname")
			if nickname == "" {
				nickname = stringFromMap(info, "nickname")
			}
			if nickname == "" && !hasBase {
				nickname = obj.GetName()
			}
			if nickname != "" {
				login["nickname"] = nickname
			}
		}
		if _, exists := profile["avatar"]; !exists {
			if avatar := stringFromMap(info, "avatar"); avatar != "" {
				profile["avatar"] = avatar
			}
		}
	}
	base["login"] = login
	base["info"] = profile
	spec["base"] = base

	cloud, _ := spec["cloud"].(map[string]interface{})
	if cloud == nil {
		cloud = map[string]interface{}{}
	}
	for _, item := range [][2]string{{"uid", "cloudId"}, {"openid", "cloudOpenid"}} {
		if _, exists := cloud[item[0]]; !exists {
			if value := stringFromMap(spec, item[1]); value != "" {
				cloud[item[0]] = value
			}
		}
	}
	if _, exists := cloud["uid"]; !exists {
		if value, exists := info["user_id"]; exists && value != nil {
			switch value.(type) {
			case string, int64, int, float64:
				id := fmt.Sprint(value)
				if id != "" && id != "0" {
					cloud["uid"] = id
				}
			}
		}
	}
	if _, exists := cloud["openid"]; !exists {
		if id := stringFromMap(info, "open_id"); id != "" {
			cloud["openid"] = id
		}
	}
	if nickname := stringFromMap(spec, "cloudNickname"); nickname != "" {
		info, _ := cloud["userInfo"].(map[string]interface{})
		if info == nil {
			info = map[string]interface{}{}
		}
		if _, exists := info["nickname"]; !exists {
			info["nickname"] = nickname
		}
		cloud["userInfo"] = info
	}
	if len(cloud) > 0 {
		spec["cloud"] = cloud
	}
	for _, key := range []string{"passwordHash", "cloudId", "cloudOpenid", "cloudNickname", "consoleId", "consoleOpenid", "consoleNickname"} {
		delete(spec, key)
	}
}

// prepareUserIdentity preserves an explicit namespace, including the historical K3k
// label/annotation. Discovery errors must not silently choose a different tenant.
func prepareUserIdentity(ctx context.Context, sdk *k8s.Sdk, obj *unstructured.Unstructured, existing bool) error {
	annotations := obj.GetAnnotations()
	if annotations == nil {
		annotations = map[string]string{}
	}
	if existing && annotations[userv1alpha1.UserFormatAnnotation] != userv1alpha1.UserFormatVersion {
		annotations["w7panel.com/legacy-login-name"] = obj.GetName()
	}
	if annotations[userv1alpha1.UserIDAnnotation] == "" {
		id, err := uuid.NewRandom()
		if err != nil {
			return err
		}
		annotations[userv1alpha1.UserIDAnnotation] = id.String()
	}
	namespace := annotations[userv1alpha1.UserNamespaceAnnotation]
	if namespace == "" {
		namespace = annotations["w7.cc/k3k-namespace"]
		if namespace == "" {
			namespace = obj.GetLabels()["w7.cc/k3k-namespace"]
		}
		if namespace == "" && existing {
			legacy := "k3k-" + obj.GetName()
			_, err := sdk.ClientSet.CoreV1().Namespaces().Get(ctx, legacy, metav1.GetOptions{})
			if err == nil {
				namespace = legacy
			} else if !apierrors.IsNotFound(err) {
				return err
			}
		}
		if namespace == "" {
			namespace = obj.GetName()
		}
	}
	if errs := validation.IsDNS1123Label(namespace); len(errs) > 0 {
		return fmt.Errorf("用户命名空间无效 %q: %s", namespace, strings.Join(errs, ", "))
	}
	annotations[userv1alpha1.UserNamespaceAnnotation] = namespace

	annotations[userv1alpha1.UserFormatAnnotation] = userv1alpha1.UserFormatVersion
	obj.SetAnnotations(annotations)
	return syncUserLoginLabels(obj)
}

func migrateUser(ctx context.Context, sdk *k8s.Sdk, name string) (*unstructured.Unstructured, error) {
	var result *unstructured.Unstructured
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		obj, err := sdk.DynamicClient().Resource(GVR).Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			return err
		}
		before := obj.DeepCopy()
		if err := prepareLegacyBase(ctx, sdk, obj); err != nil {
			return err
		}
		if err := prepareUserIdentity(ctx, sdk, obj, true); err != nil {
			return err
		}
		if reflect.DeepEqual(before.Object, obj.Object) {
			result = obj
			return nil
		}
		result, err = sdk.DynamicClient().Resource(GVR).Update(ctx, obj, metav1.UpdateOptions{})
		return err
	})
	return result, err
}

func MigrateUserFormat(ctx context.Context, sdk *k8s.Sdk) error {
	list, err := sdk.DynamicClient().Resource(GVR).List(ctx, metav1.ListOptions{})
	if err != nil {
		return err
	}
	for _, obj := range list.Items {
		if _, err := migrateUser(ctx, sdk, obj.GetName()); err != nil {
			return fmt.Errorf("迁移用户 %s: %w", obj.GetName(), err)
		}
	}
	return nil
}

// ResolveLogin rejects ambiguous identifiers across nickname, phone and legacy
// resource names. Authentication never picks the first matching account.
func ResolveLogin(ctx context.Context, sdk *k8s.Sdk, identifier string) (*User, error) {
	if identifier == "" {
		return nil, apierrors.NewNotFound(schema.GroupResource{Group: GVR.Group, Resource: GVR.Resource}, identifier)
	}
	candidates := map[string]*User{}
	// Preserve resource-name login without a full list.
	if len(validation.IsDNS1123Subdomain(identifier)) == 0 {
		if user, err := Get(ctx, sdk, identifier); err == nil {
			candidates[user.Name] = user
		} else if !apierrors.IsNotFound(err) {
			return nil, err
		}
	}
	value := userv1alpha1.LoginLabelValue(identifier)
	selectors := []string{
		userv1alpha1.LoginNicknameLabel + "=" + value,
		userv1alpha1.LoginPhoneLabel + "=" + value,
		// Unmigrated/kubectl-created users may not have an index yet.
		"!" + userv1alpha1.LoginIndexLabel,
	}
	for _, selector := range selectors {
		list, err := sdk.DynamicClient().Resource(GVR).List(ctx, metav1.ListOptions{LabelSelector: selector})
		if err != nil {
			return nil, err
		}
		for i := range list.Items {
			u, err := FromUnstructured(&list.Items[i])
			if err != nil {
				return nil, err
			}
			if matchesLogin(u, identifier) {
				candidates[u.Name] = u
			}
		}
	}
	if len(candidates) > 1 {
		return nil, fmt.Errorf("登录标识存在冲突，请联系管理员")
	}
	for name := range candidates {
		return Get(ctx, sdk, name)
	}
	return nil, apierrors.NewNotFound(schema.GroupResource{Group: GVR.Group, Resource: GVR.Resource}, identifier)
}

func matchesLogin(u *User, value string) bool {
	return value != "" && (u.Spec.Base.Login.Nickname == value || u.Spec.Base.Login.Phone == value || u.Name == value)
}

func validateLoginIdentifiers(ctx context.Context, sdk *k8s.Sdk, name string, spec Spec) error {
	list, err := sdk.DynamicClient().Resource(GVR).List(ctx, metav1.ListOptions{})
	if err != nil {
		return err
	}
	for i := range list.Items {
		if list.Items[i].GetName() == name {
			continue
		}
		u, err := FromUnstructured(&list.Items[i])
		if err != nil {
			return err
		}
		for _, value := range []string{name, spec.Base.Login.Nickname, spec.Base.Login.Phone} {
			if matchesLogin(u, value) {
				return fmt.Errorf("登录标识 %q 已被其他用户使用", value)
			}
		}
	}
	return nil
}

// ThirdPartyName preserves ordinary IDs and uses a stable digest when a subject
// cannot be a namespace name. OIDC keys include issuer to isolate providers.
func ThirdPartyName(provider, uid, issuer string) string {
	name := provider + "-" + uid
	if len(validation.IsDNS1123Label(name)) == 0 {
		return name
	}
	digest := sha256.Sum256([]byte(issuer + "\x00" + uid))
	return provider + "-" + hex.EncodeToString(digest[:24])
}

func GetByOIDC(ctx context.Context, sdk *k8s.Sdk, issuer, subject string) (*User, error) {
	if issuer == "" || subject == "" {
		return nil, fmt.Errorf("OIDC 缺少 issuer 或 subject")
	}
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
		if u.Spec.OIDC == nil || u.Spec.OIDC.Issuer != issuer || u.Spec.OIDC.Subject != subject {
			continue
		}
		if found != nil {
			return nil, fmt.Errorf("OIDC 身份绑定冲突")
		}
		found = u
	}
	if found == nil {
		return nil, apierrors.NewNotFound(schema.GroupResource{Group: GVR.Group, Resource: GVR.Resource}, subject)
	}
	return Get(ctx, sdk, found.Name)
}

func PreviewUserMigration(ctx context.Context, sdk *k8s.Sdk) error {
	list, err := sdk.DynamicClient().Resource(GVR).List(ctx, metav1.ListOptions{})
	if err != nil {
		return err
	}
	for _, item := range list.Items {
		obj := item.DeepCopy()
		if err := prepareLegacyBase(ctx, sdk, obj); err != nil {
			return err
		}
		if err := prepareUserIdentity(ctx, sdk, obj, true); err != nil {
			return err
		}
		slog.Info("用户格式迁移预览", "name", obj.GetName(), "namespace", obj.GetAnnotations()[userv1alpha1.UserNamespaceAnnotation], "changed", !reflect.DeepEqual(item.Object, obj.Object))
	}
	return nil
}

// Prefer a third-party nickname when available; a duplicate profile must not
// prevent SSO registration or turn an existing account into that identity.
func AvailableNickname(ctx context.Context, sdk *k8s.Sdk, name, nickname string) (string, error) {
	if nickname == "" {
		return "", nil
	}
	list, err := sdk.DynamicClient().Resource(GVR).List(ctx, metav1.ListOptions{})
	if err != nil {
		return "", err
	}
	for i := range list.Items {
		if list.Items[i].GetName() == name {
			continue
		}
		u, err := FromUnstructured(&list.Items[i])
		if err != nil {
			return "", err
		}
		if matchesLogin(u, nickname) {
			return "", nil
		}
	}
	return nickname, nil
}

// ResolveOIDC binds legacy accounts only through their recorded old resource
// name, never through a matching nickname/phone. New identities use oidc-{sub}.
func ResolveOIDC(ctx context.Context, sdk *k8s.Sdk, issuer, subject, legacyName, nickname string, allowRegistration bool) (*User, error) {
	user, err := GetByOIDC(ctx, sdk, issuer, subject)
	if err == nil || !apierrors.IsNotFound(err) {
		return user, err
	}
	if legacyName != "" {
		old, getErr := Get(ctx, sdk, legacyName)
		if getErr == nil && old.Object.GetAnnotations()["w7panel.com/legacy-login-name"] == legacyName && old.Spec.OIDC == nil {
			old.Spec.OIDC = &OIDCIdentity{Issuer: issuer, Subject: subject}
			return UpdateSpec(ctx, sdk, old.Name, old.Spec)
		}
		if getErr != nil && !apierrors.IsNotFound(getErr) {
			return nil, getErr
		}
	}
	if !allowRegistration {
		return nil, ErrOIDCRegistrationDisabled
	}
	name := ThirdPartyName("oidc", subject, issuer)
	nickname, err = AvailableNickname(ctx, sdk, name, nickname)
	if err != nil {
		return nil, err
	}
	user, err = CreateWithHash(ctx, sdk, name, Spec{
		Base: Base{Login: BaseLogin{Nickname: nickname}}, OIDC: &OIDCIdentity{Issuer: issuer, Subject: subject},
		UserMode: "normal", Role: "normal", PermissionName: "normal",
	})
	if apierrors.IsAlreadyExists(err) {
		existing, getErr := Get(ctx, sdk, name)
		if getErr != nil {
			return nil, getErr
		}
		if existing.Spec.OIDC != nil && existing.Spec.OIDC.Issuer == issuer && existing.Spec.OIDC.Subject == subject {
			return existing, nil
		}
		return nil, fmt.Errorf("OIDC 用户资源名称冲突")
	}
	return user, err
}

func SyncOIDCProfile(ctx context.Context, sdk *k8s.Sdk, user *User, profile *OIDCProfile) (*User, error) {
	if user.Spec.OIDC == nil {
		return nil, fmt.Errorf("用户未绑定 OIDC 身份")
	}
	user.Spec.OIDC.UserInfo = profile
	if user.Spec.Base.Info.Avatar == "" {
		user.Spec.Base.Info.Avatar = profile.Picture
	}
	// Unverified third-party phone numbers must never become local login aliases.
	if user.Spec.Base.Login.Phone == "" && profile.PhoneNumberVerified && profile.PhoneNumber != "" {
		nickname, err := AvailableNickname(ctx, sdk, user.Name, profile.PhoneNumber)
		if err != nil {
			return nil, err
		}
		user.Spec.Base.Login.Phone = nickname
	}
	return UpdateSpec(ctx, sdk, user.Name, user.Spec)
}

func mergeKnownFields(existing, old, next map[string]interface{}) map[string]interface{} {
	if existing == nil {
		existing = map[string]interface{}{}
	}
	for key := range old {
		if _, exists := next[key]; !exists {
			delete(existing, key)
		}
	}
	for key, value := range next {
		nextMap, nextIsMap := value.(map[string]interface{})
		if nextIsMap {
			oldMap, _ := old[key].(map[string]interface{})
			existingMap, _ := existing[key].(map[string]interface{})
			existing[key] = mergeKnownFields(existingMap, oldMap, nextMap)
		} else {
			existing[key] = value
		}
	}
	return existing
}

func validateIdentityBindings(ctx context.Context, sdk *k8s.Sdk, obj *unstructured.Unstructured, spec Spec) error {
	list, err := sdk.DynamicClient().Resource(GVR).List(ctx, metav1.ListOptions{})
	if err != nil {
		return err
	}
	for i := range list.Items {
		item := &list.Items[i]
		if item.GetName() == obj.GetName() {
			continue
		}
		if id := obj.GetAnnotations()[userv1alpha1.UserIDAnnotation]; id != "" && item.GetAnnotations()[userv1alpha1.UserIDAnnotation] == id {
			return fmt.Errorf("userid 已被其他用户使用")
		}
		other, err := FromUnstructured(item)
		if err != nil {
			return err
		}
		if id := spec.CloudUID(); id != "" && other.Spec.CloudUID() == id {
			return fmt.Errorf("cloud 身份已被其他用户绑定")
		}
		if spec.OIDC != nil && other.Spec.OIDC != nil && spec.OIDC.Issuer == other.Spec.OIDC.Issuer && spec.OIDC.Subject == other.Spec.OIDC.Subject {
			return fmt.Errorf("OIDC 身份已被其他用户绑定")
		}
	}
	return nil
}

func prepareLegacyBase(ctx context.Context, sdk *k8s.Sdk, obj *unstructured.Unstructured) error {
	_, hadBase, _ := unstructured.NestedFieldNoCopy(obj.Object, "spec", "base")
	normalizeUserFormat(obj)
	if hadBase {
		return nil
	}
	nickname, _, _ := unstructured.NestedString(obj.Object, "spec", "base", "login", "nickname")
	available, err := AvailableNickname(ctx, sdk, obj.GetName(), nickname)
	if err != nil {
		return err
	}
	if available == "" {
		available = obj.GetName()
	}
	return unstructured.SetNestedField(obj.Object, available, "spec", "base", "login", "nickname")
}
