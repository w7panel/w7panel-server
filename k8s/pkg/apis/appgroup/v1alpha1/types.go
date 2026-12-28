package v1alpha1

import (
	"fmt"
	"strings"

	"github.com/samber/lo"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/validation"
)

var GROUPTYPE string

const GroupNameKey = "w7panel.com/group-name"
const ImageBuildGroupName = "image-build"
const SkipAppGroupScheduling = "w7panel.com/skip-appgroup-scheduling"
const Finalizer = "w7panel.com/finalizer"
const ResourceTypeLabel = "w7panel.com/resource-type"
const ManagerLabel = "w7panel.com/manager"

const (
	CUSTOM = "custom"
	HELM   = "helm"
	ZPK    = "zpk"
)

var WORKLOADSTATUS string

const (
	// StatusUnknown indicates that a release is in an uncertain state.
	StatusUnknown = "unknown"
	// StatusDeployed indicates that the release has been pushed to Kubernetes.
	StatusDeployed = "deployed"
	// StatusFailed indicates that the release was not successfully deployed.
	StatusFailed = "failed"
	// StatusUninstalling indicates that a uninstall operation is underway.
	StatusPendingInstall = "deploying"

	StatusDeploying = "deploying"
)

type InstallJobRef struct {
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
}

type AkName struct {
	ApiVersion string `json:"groupVersion"`
	Kind       string `json:"kind"`
	Name       string `json:"name"`
}

// +genclient
// +genclient:nonNamespaced
// +kubebuilder:resource:scope=Cluster
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object

type AppGroup struct {
	// Keep the original metadata.name on in-memory controller copies only.
	groupName string `json:"-"`

	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   AppGroupSpec   `json:"spec"`
	Status AppGroupStatus `json:"status,omitempty"`
}

type ApplicationType string

const (
	ApplicationTypeHelm    ApplicationType = "helm"    //helm chart
	ApplicationTypeZpk     ApplicationType = "zpk"     //zpk 制品库
	ApplicationTypeCustom  ApplicationType = "custom"  //自定义应用
	ApplicationTypeConsole ApplicationType = "console" //控制台应用
)

type HelmConfig struct {
	ChartName  string `json:"chartName"`  //helm chart name
	Repository string `json:"repository"` //helm chart repository
	Version    string `json:"version"`    //版本号
}

type AppCredentials struct {
	AppId     string `json:"appId"`     //应用AppId
	AppSecret string `json:"appSecret"` //应用AppSecret
}

// AppGroupDependency records a logical dependency on another AppGroup.
type AppGroupDependency struct {
	Namespace       string `json:"namespace,omitempty"`
	Name            string `json:"name"`
	Identifie       string `json:"identifie"`
	ApplicationType string `json:"applicationType"`
}

const DependencyLabelPrefix = MetadataPrefix + "depends.appgroup."

func DependencyLabelKey(groupName string) (string, error) {
	name := strings.TrimSpace(groupName)
	key := DependencyLabelPrefix + name
	if errs := validation.IsQualifiedName(key); len(errs) > 0 {
		return "", fmt.Errorf("invalid dependency AppGroup name %q: %s", groupName, strings.Join(errs, "; "))
	}
	if errs := validation.IsDNS1123Subdomain(name); len(errs) > 0 {
		return "", fmt.Errorf("invalid dependency AppGroup name %q: %s", groupName, strings.Join(errs, "; "))
	}
	return key, nil
}

func DesiredDependencyLabels(dependencies []AppGroupDependency) (map[string]string, error) {
	desired := make(map[string]string, len(dependencies))
	for _, dependency := range dependencies {
		key, err := DependencyLabelKey(dependency.Name)
		if err != nil {
			return nil, err
		}
		desired[key] = "true"
	}
	return desired, nil
}

// ApplicationManager links a business application to its independently installed management UI.
// It is metadata, not an installation or lifecycle dependency.
type ApplicationManager struct {
	// +kubebuilder:validation:MaxLength=63
	// +kubebuilder:validation:Pattern=`^[a-zA-Z0-9]([a-zA-Z0-9_.-]*[a-zA-Z0-9])?$`
	AppGroup string `json:"appgroup"`
	// Namespace defaults to default for founder-installed platform applications.
	Namespace string `json:"namespace,omitempty"`
	AddonURL  string `json:"addonUrl"`
}

type AppGroupSpec struct {
	Source         string               `json:"source,omitempty"`
	Identifie      string               `json:"identifie,omitempty"`
	Suffix         string               `json:"suffix,omitempty"`
	Info           EditableInfo         `json:"info"`
	Addon          *AddonInfo           `json:"addon,omitempty"`
	Install        *InstallSpec         `json:"install,omitempty"`
	AppCredentials *AppCredentials      `json:"appCredentials,omitempty"`
	Manager        *ApplicationManager  `json:"manager,omitempty"`
	Dependencies   []AppGroupDependency `json:"dependencies,omitempty"`
	Scheduling     *SchedulingSpec      `json:"scheduling,omitempty"`
	Network        *NetworkSpec         `json:"network,omitempty"`
}

type NetworkSpec struct {
	// DomainTemplate reserves one editable fragment within a DNS label.
	// +kubebuilder:validation:MaxLength=253
	// +kubebuilder:validation:Pattern=`^$|^[a-z0-9.-]*\*[a-z0-9.-]*$`
	DomainTemplate string `json:"domainTemplate,omitempty"`
}

type InstallSpec struct {
	Type   string `json:"type,omitempty"`
	IsHelm bool   `json:"isHelm,omitempty"`
	// Version is the requested application version, independent of the chart version.
	Version    string      `json:"version,omitempty"`
	ZpkUrl     string      `json:"zpkUrl,omitempty"`
	HelmConfig *HelmConfig `json:"helmConfig,omitempty"`
}

type SchedulingSpec struct {
	NodeLabels        map[string]string   `json:"nodeLabels,omitempty"`
	Tolerations       []corev1.Toleration `json:"tolerations,omitempty"`
	ResourceLimits    ResourceLimits      `json:"resourceLimits,omitempty"`
	PlacementStrategy string              `json:"placementStrategy,omitempty"`
	QueueingStrategy  string              `json:"queueingStrategy,omitempty"`
}

// Installation returns the declared installation settings for read-only use.
func (s *AppGroupSpec) Installation() InstallSpec {
	if s.Install == nil {
		return InstallSpec{}
	}
	return *s.Install
}

func (s *AppGroupSpec) SchedulingPolicy() SchedulingSpec {
	if s.Scheduling == nil {
		return SchedulingSpec{}
	}
	return *s.Scheduling
}

// ApplicationItemStatus 用于记录单个应用的部署状态信息
type AppGroupItemStatus struct {
	Namespace         string      `json:"namespace,omitempty"`
	Kind              string      `json:"kind"` // "helm" or "deployment" or "statefulset" or "daemonset" or "job"
	ApiVersion        string      `json:"apiVersion"`
	Name              string      `json:"name"`
	Title             string      `json:"title"`
	Ready             bool        `json:"ready"`
	IsHelmWorkLoad    bool        `json:"isHelmWorkLoad"` //是否为helm应用
	CreationTimestamp metav1.Time `json:"creationTimestamp,omitempty" protobuf:"bytes,8,opt,name=creationTimestamp"`
	DeployStatus      string      `json:"deployStatus"`
	IsZeroReplicas    bool        `json:"isZeroReplicas"`       //是否暂停部署 只有一个应用并且replicas为0
	DenyDelete        bool        `json:"denyDelete,omitempty"` //是否允许删除
}

// AppGroupSummary contains access URLs derived from the group's routes.
type AppGroupSummary struct {
	Domains       []string `json:"domains"`
	DefaultDomain string   `json:"defaultDomain,omitempty"`
}

type AppGroupStatus struct {
	Summary    *AppGroupSummary  `json:"summary,omitempty"`
	Install    InstallStatus     `json:"install"`
	Runtime    RuntimeStatus     `json:"runtime"`
	Scheduling *SchedulingStatus `json:"scheduling,omitempty"`
}

type InstallStatus struct {
	// ID identifies this install or upgrade attempt, including retries.
	ID string `json:"id,omitempty"`
	// Version is the last successfully deployed application version.
	Version string         `json:"version,omitempty"`
	Phase   string         `json:"phase"`
	Job     *InstallJobRef `json:"job,omitempty"`
}

type RuntimeStatus struct {
	Ready          bool                 `json:"ready"`
	IsZeroReplicas bool                 `json:"isZeroReplicas"` // 存在 Deployment 且所有 Deployment 均为零副本
	Items          []AppGroupItemStatus `json:"items"`
}

type AddonInfo struct {
	Type        string `json:"type,omitempty"`
	Title       string `json:"title,omitempty"`
	Name        string `json:"name,omitempty"`
	Description string `json:"description,omitempty"`
	IconURL     string `json:"iconUrl,omitempty"`
	RepoURL     string `json:"repoUrl,omitempty"`
}

type EditableInfo struct {
	Title       string `json:"title,omitempty"`
	Name        string `json:"name,omitempty"`
	Description string `json:"description,omitempty"`
	Icon        string `json:"icon,omitempty"`
}

// SetInstallPhase records an explicit result from the installer or its Job.
func (g *AppGroup) SetInstallPhase(phase string) {
	install := &g.Status.Install
	if install.Phase == phase {
		return
	}
	install.Phase = phase
	if phase == StatusDeployed && g.Spec.Install != nil && g.Spec.Install.Version != "" {
		install.Version = g.Spec.Install.Version
	}
}

func (g *AppGroup) ComputeStatus() {
	runtime := &g.Status.Runtime
	runtime.Ready = true
	hasDeployment, allPaused := false, true
	for _, item := range runtime.Items {
		runtime.Ready = runtime.Ready && (item.Ready || item.IsZeroReplicas)
		if item.Kind == "Deployment" {
			hasDeployment = true
			allPaused = allPaused && item.IsZeroReplicas
		}
	}
	runtime.IsZeroReplicas = hasDeployment && allPaused
}

func (g *AppGroup) GetDomains() []string {
	if g.Status.Summary == nil || g.Status.Summary.Domains == nil {
		return []string{}
	}
	return g.Status.Summary.Domains
}

func (g *AppGroup) GetDefaultDomain() string {
	if g.Status.Summary == nil {
		return ""
	}
	return g.Status.Summary.DefaultDomain
}

func (g *AppGroup) SetDomain(domains []string) {
	if g.Status.Summary == nil {
		g.Status.Summary = &AppGroupSummary{}
	}
	g.Status.Summary.Domains = domains
}

func (g *AppGroup) AppendDomain(url string) {
	domains := g.GetDomains()
	domains = append(domains, url)
	g.SetDomain(lo.Uniq(domains))
}

func (g *AppGroup) DeleteDomain(url string) {
	domains := g.GetDomains()
	domains = lo.Filter(domains, func(item string, index int) bool {
		return item != url
	})
	g.SetDomain(domains)
}

// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object

type AppGroupList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata"`

	Items []AppGroup `json:"items"`
}

type ResourceLimits struct {
	CoveredResources []corev1.ResourceName `json:"coveredResources,omitempty"`
	Resources        corev1.ResourceList   `json:"resources,omitempty"`
}

type AppGroupItem struct {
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

type SchedulingStatus struct {
	Items     []AppGroupItem `json:"items,omitempty"`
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
// +kubebuilder:resource:scope=Cluster
// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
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
