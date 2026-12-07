package v1alpha1

import (
	cloudservice "github.com/w7corp/sdk-open-cloud-go/service"
	configv1alpha1 "github.com/w7panel/w7panel/k8s/pkg/apis/config/v1alpha1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

var GVR = SchemeGroupVersion.WithResource("users")

type UserSpec struct {
	Base            UserBase                           `json:"base,omitempty"`
	OIDC            *OIDCIdentity                      `json:"oidc,omitempty"`
	UserMode        string                             `json:"userMode,omitempty"`
	Role            string                             `json:"role,omitempty"`
	PermissionName  string                             `json:"permissionName,omitempty"`
	MenuRules       []string                           `json:"menuRules,omitempty"`
	APIRules        []configv1alpha1.PermissionAPIRule `json:"apiRules,omitempty"`
	Features        configv1alpha1.PermissionFeatures  `json:"features,omitempty"`
	DomainWhiteList []configv1alpha1.DomainWhiteItem   `json:"domainWhiteList,omitempty"`
	DemoUser        bool                               `json:"demoUser,omitempty"`
	Cloud           *W7Config                          `json:"cloud,omitempty"`
	License         *LicenseSpec                       `json:"license,omitempty"`
	LoginTime       string                             `json:"loginTime,omitempty"`
}

// UserBase separates login identifiers from display information and credentials.
type UserBase struct {
	Login        UserLogin `json:"login,omitempty"`
	Info         UserInfo  `json:"info,omitempty"`
	PasswordHash string    `json:"passwordHash,omitempty"`
}

type UserLogin struct {
	Nickname string `json:"nickname,omitempty"`
	Phone    string `json:"phone,omitempty"`
}

type UserInfo struct {
	Avatar string `json:"avatar,omitempty"`
}

type OIDCIdentity struct {
	Issuer   string       `json:"issuer"`
	Subject  string       `json:"subject"`
	UserInfo *OIDCProfile `json:"userInfo,omitempty"`
}

type OIDCProfile struct {
	PreferredUsername   string `json:"preferredUsername,omitempty"`
	Name                string `json:"name,omitempty"`
	Email               string `json:"email,omitempty"`
	EmailVerified       bool   `json:"emailVerified,omitempty"`
	PhoneNumber         string `json:"phoneNumber,omitempty"`
	PhoneNumberVerified bool   `json:"phoneNumberVerified,omitempty"`
	Picture             string `json:"picture,omitempty"`
}

const (
	UserNamespaceAnnotation = "w7panel.com/namespace"
	UserIDAnnotation        = "w7panel.com/userid"
	UserFormatAnnotation    = "w7panel.com/user-format"
	UserFormatVersion       = "2"
)

func (s UserSpec) CloudUID() string {
	if s.Cloud == nil {
		return ""
	}
	return s.Cloud.UID
}
func (s UserSpec) CloudOpenID() string {
	if s.Cloud == nil {
		return ""
	}
	return s.Cloud.OpenID
}

type LicenseSpec struct {
	AppId         string `json:"appId"`
	AppSecret     string `json:"appSecret"`
	FounderSaName string `json:"founderSaName"`
	License       string `json:"license,omitempty"`
}

type W7Config struct {
	UID               string                       `json:"uid,omitempty"`
	OpenID            string                       `json:"openid,omitempty"`
	RefreshToken      string                       `json:"refreshToken,omitempty"`
	ThirdpartyCDToken string                       `json:"thirdpartyCDToken,omitempty"`
	CDTokenExpireTime int                          `json:"cdTokenExpireTime,omitempty"`
	ClusterId         string                       `json:"clusterId,omitempty"`
	OfflineUrl        string                       `json:"offlineUrl,omitempty"`
	AccessToken       string                       `json:"accessToken,omitempty"`
	ExpireTime        int                          `json:"expireTime,omitempty"`
	ApiServerUrl      string                       `json:"apiServerUrl,omitempty"`
	UserInfo          *cloudservice.ResultUserinfo `json:"userInfo,omitempty"`
	License           string                       `json:"license,omitempty"`
	DebugValue        string                       `json:"debugValue,omitempty"`
}

// +genclient
// +genclient:nonNamespaced
// +kubebuilder:resource:path=users,scope=Cluster
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
type User struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`
	Spec              UserSpec `json:"spec"`
}

// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
type UserList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata"`

	Items []User `json:"items"`
}

// BusinessNamespace resolves panel metadata first, then older stored formats.
// The legacy fallback is read compatibility, not a default for generic CRD writes.
func (u *User) BusinessNamespace() string {
	if namespace := u.Annotations[UserNamespaceAnnotation]; namespace != "" {
		return namespace
	}
	if namespace := u.Annotations["w7.cc/k3k-namespace"]; namespace != "" {
		return namespace
	}
	if namespace := u.Labels["w7.cc/k3k-namespace"]; namespace != "" {
		return namespace
	}
	if u.Annotations[UserFormatAnnotation] == UserFormatVersion {
		return u.Name
	}
	return "k3k-" + u.Name
}
