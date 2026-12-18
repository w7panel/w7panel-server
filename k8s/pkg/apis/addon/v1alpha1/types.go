// Package v1alpha1 contains shared addon lifecycle and identity contracts.
package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
)

const (
	Group            = "addon.w7panel.com"
	Finalizer        = "addon.w7panel.com/uninstall"
	MigrationHold    = "addon.w7panel.com/migration-hold"
	RecordAnnotation = "w7panel.com/addon-record"
	ResumeAnnotation = Group + "/resume"
)

type UserReference struct {
	Name string    `json:"name"`
	UID  types.UID `json:"uid"`
}

type AppGroupReference struct {
	Namespace string `json:"namespace,omitempty"`
	// Name is the cluster-scoped AppGroup metadata.name.
	Name string `json:"name,omitempty"`
	// ReleaseName is the actual release resolved by the installer.
	ReleaseName string `json:"releaseName,omitempty"`
}

// RecordReference identifies the declaration that submitted an installation attempt.
type RecordReference struct {
	Resource  string    `json:"resource"`
	Namespace string    `json:"namespace,omitempty"`
	Name      string    `json:"name"`
	UID       types.UID `json:"uid"`
}

// LifecycleStatus is shared by both scopes. InstallID identifies the submitted
// attempt; other legacy execution fields remain readable for migration reports.
type LifecycleStatus struct {
	// Only a completed deployment promotes the submitted digest to AppliedConfigDigest.
	AppliedConfigDigest string `json:"appliedConfigDigest,omitempty"`
	PendingConfigDigest string `json:"pendingConfigDigest,omitempty"`
	SuspendedHPAs       string `json:"suspendedHPAs,omitempty"`
	SuspendedPods       string `json:"suspendedPods,omitempty"`
	// SuspendedSpecDigest records installation intent before suspension, excluding lifecycle controls.
	SuspendedSpecDigest string            `json:"suspendedSpecDigest,omitempty"`
	Phase               string            `json:"phase,omitempty"`
	InstalledVersion    string            `json:"installedVersion,omitempty"`
	AvailableVersion    string            `json:"availableVersion,omitempty"`
	ObservedGeneration  int64             `json:"observedGeneration,omitempty"`
	AppGroup            AppGroupReference `json:"appGroup,omitempty"`
	OperationID         string            `json:"operationID,omitempty"`
	RetryCount          int32             `json:"retryCount,omitempty"`
	Reason              string            `json:"reason,omitempty"`
	Message             string            `json:"message,omitempty"`
	StartedAt           *metav1.Time      `json:"startedAt,omitempty"`
	CompletedAt         *metav1.Time      `json:"completedAt,omitempty"`
	ExecutionID         string            `json:"executionId,omitempty"`
	HeartbeatAt         *metav1.Time      `json:"heartbeatAt,omitempty"`
	ReleaseName         string            `json:"releaseName,omitempty"`
	Namespace           string            `json:"namespace,omitempty"`
	InstallID           string            `json:"installId,omitempty"`
}

func (in *LifecycleStatus) DeepCopyInto(out *LifecycleStatus) {
	*out = *in
	if in.StartedAt != nil {
		out.StartedAt = in.StartedAt.DeepCopy()
	}
	if in.CompletedAt != nil {
		out.CompletedAt = in.CompletedAt.DeepCopy()
	}
	if in.HeartbeatAt != nil {
		out.HeartbeatAt = in.HeartbeatAt.DeepCopy()
	}
}
func (in *LifecycleStatus) DeepCopy() *LifecycleStatus {
	if in == nil {
		return nil
	}
	out := new(LifecycleStatus)
	in.DeepCopyInto(out)
	return out
}
