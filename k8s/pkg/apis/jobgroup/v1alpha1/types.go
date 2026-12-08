package v1alpha1

import (
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const Annotation = "w7panel.com/jobgroup"
const Finalizer = "w7panel.com/jobgroup-cleanup"

// +genclient
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:scope=Namespaced
type JobGroup struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`
	Spec              JobGroupSpec   `json:"spec,omitempty"`
	Status            JobGroupStatus `json:"status,omitempty"`
}

type JobGroupSpec struct {
	NodeLabels     map[string]string   `json:"nodeLabels,omitempty"`
	Tolerations    []corev1.Toleration `json:"tolerations,omitempty"`
	ResourceLimits ResourceLimits      `json:"resourceLimits,omitempty"`
	// +kubebuilder:validation:Enum=binpack;spread
	// +kubebuilder:default=binpack
	PlacementStrategy string `json:"placementStrategy,omitempty"`
	// +kubebuilder:validation:Enum=Disabled;BestEffortFIFO;StrictFIFO
	// +kubebuilder:default=BestEffortFIFO
	QueueingStrategy string `json:"queueingStrategy,omitempty"`
}

type ResourceLimits struct {
	CoveredResources []corev1.ResourceName `json:"coveredResources,omitempty"`
	Resources        corev1.ResourceList   `json:"resources,omitempty"`
}

type JobGroupItem struct {
	APIVersion       string   `json:"apiVersion"`
	Kind             string   `json:"kind"`
	Name             string   `json:"name"`
	UID              string   `json:"uid"`
	Ready            bool     `json:"ready"`
	Phase            string   `json:"phase,omitempty"`
	DesiredReplicas  int32    `json:"desiredReplicas,omitempty"`
	DesiredSuspend   bool     `json:"desiredSuspend,omitempty"`
	AdmittedReplicas int32    `json:"admittedReplicas,omitempty"`
	AdmittedNodes    []string `json:"admittedNodes,omitempty"`
}

type JobGroupStatus struct {
	Items     []JobGroupItem `json:"items,omitempty"`
	Ready     bool           `json:"ready"`
	Phase     string         `json:"phase,omitempty"`
	Resources *ResourceUsage `json:"resources,omitempty"`
}

type ResourceUsage struct {
	Allocated corev1.ResourceList `json:"allocated,omitempty"`
	Used      corev1.ResourceList `json:"used,omitempty"`
	Remaining corev1.ResourceList `json:"remaining,omitempty"`
	Pending   corev1.ResourceList `json:"pending,omitempty"`
}

// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
// +kubebuilder:object:root=true
type JobGroupList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []JobGroup `json:"items"`
}

// +genclient
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:scope=Namespaced
type Workload struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`
	Spec              WorkloadSpec   `json:"spec,omitempty"`
	Status            WorkloadStatus `json:"status,omitempty"`
}

type WorkloadSpec struct {
	// +kubebuilder:default=true
	Active  *bool    `json:"active,omitempty"`
	PodSets []PodSet `json:"podSets"`
}

type PodSet struct {
	Name     string                 `json:"name"`
	Replicas int32                  `json:"replicas"`
	Template corev1.PodTemplateSpec `json:"template"`
}

type WorkloadStatus struct {
	Phase      string       `json:"phase,omitempty"`
	Reason     string       `json:"reason,omitempty"`
	AdmittedAt *metav1.Time `json:"admittedAt,omitempty"`
}

// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
// +kubebuilder:object:root=true
type WorkloadList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []Workload `json:"items"`
}
