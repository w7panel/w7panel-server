package v1alpha1

import (
	addon "github.com/w7panel/w7panel/k8s/pkg/apis/addon/v1alpha1"
	appgroup "github.com/w7panel/w7panel/k8s/pkg/apis/appgroup/v1alpha1"
	install "github.com/w7panel/w7panel/k8s/pkg/apis/zpkinstall/v1alpha1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const (
	InstallationFinalizer = addon.Finalizer
)

type ArtifactType string

const ArtifactTypeZPK ArtifactType = "ZPK"

type BootstrapPhase = string

const (
	BootstrapPhasePending    BootstrapPhase = "Pending"
	BootstrapPhaseInstalling BootstrapPhase = "Installing"
	BootstrapPhaseReady      BootstrapPhase = "Ready"
	BootstrapPhaseFailed     BootstrapPhase = "Failed"
	BootstrapPhaseBlocked    BootstrapPhase = "Blocked"
)

type BootstrapStrategy struct {
	MaxConcurrent      int32           `json:"maxConcurrent,omitempty"`
	TimeoutPerArtifact metav1.Duration `json:"timeoutPerArtifact,omitempty"`
	MaxRetries         *int32          `json:"maxRetries,omitempty"`
}

type BootstrapInstallOptions struct {
	Items []install.InstallOption `json:"items,omitempty"`

	HelmValues map[string]string `json:"helmValues,omitempty"`
}

type ArtifactReference struct {
	Name      string       `json:"name"`
	Type      ArtifactType `json:"type,omitempty"`
	Identifie string       `json:"identifie"`
	Source    string       `json:"source"`
	// Version pins an exact target version. Empty or "latest" tracks the latest available version.
	Version string `json:"version,omitempty"`
}

type ArtifactTarget struct {
	ReleaseName string `json:"releaseName"`
	// Namespace defaults to default when omitted.
	// +kubebuilder:default=default
	Namespace string `json:"namespace,omitempty"`
}

// +genclient
// +genclient:nonNamespaced
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
// +kubebuilder:object:root=true
// +kubebuilder:resource:scope=Cluster,shortName=binstall
// +kubebuilder:subresource:status
// +kubebuilder:printcolumn:name="Phase",type=string,JSONPath=`.status.phase`
type BootstrapInstall struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`
	Spec              BootstrapInstallationSpec   `json:"spec"`
	Status            BootstrapInstallationStatus `json:"status,omitempty"`
}

type BootstrapInstallationSpec struct {
	Scheduling      *install.InstallScheduling   `json:"scheduling,omitempty"`
	Manager         *appgroup.ApplicationManager `json:"manager,omitempty"`
	Enabled         *bool                        `json:"enabled,omitempty"`
	UserRef         *addon.UserReference         `json:"userRef,omitempty"`
	BuyerConsoleUID string                       `json:"buyerConsoleUid,omitempty"`
	// Empty retains the bootstrap Auto update behavior.
	UpdatePolicy         string                    `json:"updatePolicy,omitempty"`
	CRDApprovalDigest    string                    `json:"crdApprovalDigest,omitempty"`
	ThirdpartyCDTokenRef *corev1.SecretKeySelector `json:"thirdpartyCDTokenRef,omitempty"`
	RegistryAuthRef      *corev1.SecretKeySelector `json:"registryAuthRef,omitempty"`
	// Request retains the namespaced Install's complete installation contract.
	Request *install.ZpkInstallSpec `json:"-"`

	Strategy       BootstrapStrategy       `json:"strategy,omitempty"`
	Artifact       ArtifactReference       `json:"artifact"`
	Target         ArtifactTarget          `json:"target"`
	InstallOptions BootstrapInstallOptions `json:"installOptions,omitempty"`
}

type ArtifactAppGroupStatus = addon.AppGroupReference
type BootstrapInstallationStatus = addon.LifecycleStatus

// +kubebuilder:object:root=true
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
type BootstrapInstallList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []BootstrapInstallation `json:"items"`
}

// Deprecated Go aliases; the registered Kind is BootstrapInstall.
type BootstrapInstallation = BootstrapInstall
type BootstrapInstallationList = BootstrapInstallList
