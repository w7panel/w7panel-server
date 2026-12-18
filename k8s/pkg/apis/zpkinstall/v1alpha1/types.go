// +kubebuilder:object:generate=true
// +groupName=addon.w7panel.com
package v1alpha1

import (
	addon "github.com/w7panel/w7panel/k8s/pkg/apis/addon/v1alpha1"
	appgroup "github.com/w7panel/w7panel/k8s/pkg/apis/appgroup/v1alpha1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// +kubebuilder:object:root=true
// +kubebuilder:resource:scope=Namespaced,shortName=ainstall
// +kubebuilder:subresource:status
// +kubebuilder:printcolumn:name="Phase",type=string,JSONPath=`.status.phase`
type Install struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`
	Spec              ZpkInstallSpec   `json:"spec"`
	Status            ZpkInstallStatus `json:"status,omitempty"`
}

type InstallScheduling struct {
	ResourceLimits InstallResourceLimits `json:"resourceLimits,omitempty"`
}

type InstallResourceLimits struct {
	Resources corev1.ResourceList `json:"resources,omitempty"`
}

type ZpkInstallSpec struct {
	Scheduling      *InstallScheduling           `json:"scheduling,omitempty"`
	Manager         *appgroup.ApplicationManager `json:"manager,omitempty"`
	Enabled         *bool                        `json:"enabled,omitempty"`
	UserRef         *addon.UserReference         `json:"userRef,omitempty"`
	BuyerConsoleUID string                       `json:"buyerConsoleUid,omitempty"`
	Version         string                       `json:"version,omitempty"`
	// UpdatePolicy is Manual, Auto, or Pinned. Empty defaults to Auto.
	UpdatePolicy      string                    `json:"updatePolicy,omitempty"`
	CRDApprovalDigest string                    `json:"crdApprovalDigest,omitempty"`
	RegistryAuthRef   *corev1.SecretKeySelector `json:"registryAuthRef,omitempty"`

	Namespace string `json:"namespace,omitempty"`
	// MaxRetries is the number of additional attempts after the first failed attempt.
	// +kubebuilder:validation:Minimum=0
	MaxRetries int32 `json:"maxRetries,omitempty"`
	// RetryNonce requests another application attempt when changed, preserving the installation configuration.
	// +kubebuilder:validation:MaxLength=128
	RetryNonce string `json:"retryNonce,omitempty"`
	// +kubebuilder:validation:MinLength=1
	RepoURL string `json:"repoUrl"`
	// +kubebuilder:validation:MinLength=1
	ReleaseName          string                    `json:"releaseName"`
	InstallOptions       []InstallOption           `json:"installOptions"`
	Dependencies         []DependencyBinding       `json:"dependencies,omitempty"`
	DNSProfileID         string                    `json:"dnsProfileId,omitempty"`
	AutoResolve          bool                      `json:"autoResolve,omitempty"`
	Reinstall            bool                      `json:"reinstall,omitempty"`
	IngressHost          string                    `json:"ingressHost,omitempty"`
	IngressSeletorName   string                    `json:"ingressSeletorName,omitempty"`
	IngressClassName     string                    `json:"ingressClass,omitempty"`
	IngressForceHTTPS    bool                      `json:"ingressForceHttps,omitempty"`
	IsTrandition         bool                      `json:"isTrandition,omitempty"`
	ZipURL               string                    `json:"zipUrl,omitempty"`
	PanelURL             string                    `json:"panelUrl,omitempty"`
	ThirdpartyCDTokenRef *corev1.SecretKeySelector `json:"thirdpartyCDTokenRef,omitempty"`
}
type DependencyBinding struct {
	Namespace   string `json:"namespace,omitempty"`
	ReleaseName string `json:"releaseName"`
	Identifie   string `json:"identifie,omitempty"`
}
type InstallOption struct {
	HelmValues   map[string]string `json:"helmValues,omitempty"`
	DomainGroups []DomainBinding   `json:"domainGroups,omitempty"`

	Identifie                string               `json:"identifie,omitempty"`
	PvcName                  string               `json:"pvcname,omitempty"`
	DockerRegistry           DockerRegistry       `json:"registry,omitempty"`
	DockerRegistrySecretName string               `json:"dockerRegistrySecretName,omitempty"`
	Namespace                string               `json:"namespace,omitempty"`
	ReleaseName              string               `json:"releaseName,omitempty"` //安装name
	Suffix                   string               `json:"suffix,omitempty"`      //安装后缀 //releasename = root.Identifie+"-"+root.Suffix
	EnvKv                    []EnvKv              `json:"envkv,omitempty"`
	IngressSeletorName       string               `json:"ingressSelectorName,omitempty"` //IngressSelector前端选择的名称
	IngressHost              string               `json:"ingressHost,omitempty"`         //域名
	IngressClassName         string               `json:"ingressClassName,omitempty"`    //ingressclassname
	IngressForceHttps        bool                 `json:"ingressForceHttps,omitempty"`   //ingressclassname
	Replicas                 int32                `json:"replicas,omitempty"`            // 可选安装的数量为0
	IsUpgrade                bool                 `json:"isUpgrade,omitempty"`           //是否更新模式
	Annotations              map[string]string    `json:"annotations,omitempty"`         //注解
	ParentReleaseName        string               `json:"parentReleaseName,omitempty"`   // 父节点发布名
	PreSubPath               map[string]string    `json:"preSubPath,omitempty"`          // 上次安装的子路径
	Cpu                      string               `json:"cpu,omitempty"`
	Memory                   string               `json:"memory,omitempty"`
	Volumes                  []corev1.Volume      `json:"volumes,omitempty"`
	VolumesMounts            []corev1.VolumeMount `json:"volumesMounts,omitempty"`
}
type EnvKv struct {
	Name  string `json:"name,omitempty"`
	Value string `json:"value,omitempty"`
}
type DockerRegistry struct {
	Host      string `json:"host,omitempty"`
	Username  string `json:"username,omitempty"`
	Password  string `json:"password,omitempty"`
	Namespace string `json:"namespace,omitempty"`
}
type ZpkInstallStatus = addon.LifecycleStatus

// DomainBinding matches the public ZPK domain group contract.
type DomainBinding struct {
	Param        string `json:"param"`
	Host         string `json:"host,omitempty"`
	AutoSSL      bool   `json:"autoSSL,omitempty"`
	DNSProfileID string `json:"dnsProfileId,omitempty"`
}

// +kubebuilder:object:root=true
type InstallList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []ZpkInstall `json:"items"`
}

// Deprecated Go aliases keep source compatibility; only addon.w7panel.com is registered.
type ZpkInstall = Install
type ZpkInstallList = InstallList
