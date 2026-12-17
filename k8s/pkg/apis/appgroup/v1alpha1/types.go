package v1alpha1

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/samber/lo"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/validation"
)

var GROUPTYPE string

const GroupNameKey = "w7panel.com/group-name"
const Finalizer = "w7panel.com/appgroup-cleanup"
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

type ResourceInfo struct {
	Name         string `json:"name"`
	Namespace    string `json:"namespace"`
	ApiVersion   string `json:"apiVersion"`
	Kind         string `json:"kind"`
	DeployStatus string `json:"deployStatus"` //是否部署成功 ready
	DeployTitle  string `json:"deployTitle"`  //部署标题
}

func (info ResourceInfo) IsWorkLoad() bool {
	if info.Kind == "Deployment" || info.Kind == "StatefulSet" || info.Kind == "DaemonSet" || info.Kind == "Job" || info.Kind == "CronJob" {
		return true
	}
	return false
}

type AkName struct {
	ApiVersion string `json:"groupVersion"`
	Kind       string `json:"kind"`
	Name       string `json:"name"`
}

type DeployItem struct {
	Identifie    string         `json:"identifie"`     //应用标识
	Title        string         `json:"title"`         //应用标题
	ResourceList []ResourceInfo `json:"resourcesList"` //资源列表
	DeployStatus string         `json:"deployStatus"`  //部署状态
}

func (d DeployItem) ComputeIsFailed() bool {
	workList := lo.Filter(d.ResourceList, func(r ResourceInfo, _ int) bool {
		return r.IsWorkLoad()
	})
	return lo.ContainsBy(workList, func(r ResourceInfo) bool {
		return r.DeployStatus == "failed"
	})
}
func (d DeployItem) ComputeIsReady() bool {
	workList := lo.Filter(d.ResourceList, func(r ResourceInfo, _ int) bool {
		return r.IsWorkLoad()
	})
	deployedCount := lo.CountBy(workList, func(r ResourceInfo) bool {
		return r.DeployStatus == StatusDeployed
	})
	return len(workList) == deployedCount
}
func (d DeployItem) ComputeDeployStatus() string {
	if d.ComputeIsFailed() {
		return StatusFailed
	} else if lo.ContainsBy(d.ResourceList, func(r ResourceInfo) bool {
		return r.IsWorkLoad() && r.DeployStatus == StatusUnknown
	}) {
		return StatusUnknown
	} else if !d.ComputeIsReady() {
		return StatusDeploying
	} else {
		return StatusDeployed
	}
}
func (d DeployItem) ComputeChangeStatus() {
	d.DeployStatus = d.ComputeDeployStatus()
}

// +genclient
// +genclient:nonNamespaced
// +kubebuilder:resource:scope=Cluster
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object

type AppGroup struct {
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

const DependencyLabelPrefix = MetadataPrefix + "depends-"

func DependencyLabelKey(releaseName string) (string, error) {
	key := DependencyLabelPrefix + strings.TrimSpace(releaseName)
	if errs := validation.IsQualifiedName(key); len(errs) > 0 {
		return "", fmt.Errorf("invalid dependency release name %q: %s", releaseName, strings.Join(errs, "; "))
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

type AppGroupStatus struct {
	// Version is the last successfully deployed application version.
	Version        string               `json:"version,omitempty"`
	Scheduling     *SchedulingStatus    `json:"scheduling,omitempty"`
	Items          []AppGroupItemStatus `json:"items"`
	DeployItems    []DeployItem         `json:"deployInfo"`
	DeployStatus   string               `json:"deployStatus"`
	Ready          bool                 `json:"ready"`
	IsZeroReplicas bool                 `json:"isZeroReplicas"` //存在 Deployment 且所有 Deployment 均为零副本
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

func (s AppGroupStatus) ComputeDeployIsFailed() bool {
	return lo.ContainsBy(s.DeployItems, func(r DeployItem) bool {
		return r.ComputeIsFailed()
	})
}
func (s AppGroupStatus) ComputeDeployIsReady() bool {
	deployedCount := lo.CountBy(s.DeployItems, func(r DeployItem) bool {
		return r.ComputeIsReady()
	})
	return len(s.DeployItems) == deployedCount
}
func (s AppGroupStatus) ComputeDeployStatus() string {
	if s.ComputeDeployIsFailed() {
		return StatusFailed
	} else if lo.ContainsBy(s.DeployItems, func(d DeployItem) bool {
		return d.ComputeDeployStatus() == StatusUnknown
	}) {
		return StatusUnknown
	} else if !s.ComputeDeployIsReady() {
		return StatusDeploying
	} else {
		return StatusDeployed
	}
}

func (g *AppGroup) ComputeStatus() {
	for in, v1 := range g.Status.DeployItems {
		if v1.DeployStatus != StatusDeployed {
			g.Status.DeployItems[in].DeployStatus = g.Status.DeployItems[in].ComputeDeployStatus()
		}
	}
	if g.Status.DeployStatus != StatusDeployed {
		g.Status.DeployStatus = g.Status.ComputeDeployStatus()
		if g.Status.DeployStatus == StatusDeployed && g.Spec.Install != nil && g.Spec.Install.Version != "" {
			g.Status.Version = g.Spec.Install.Version
		}
	}
	g.Status.IsZeroReplicas = false

	if len(g.Status.Items) > 0 {
		ready := lo.EveryBy(g.Status.Items, func(v AppGroupItemStatus) bool {
			return v.Ready || v.IsZeroReplicas
		})
		g.Status.Ready = ready
	}
	if len(g.Status.Items) == 0 {
		g.Status.Ready = true
	}
	deployments := lo.Filter(g.Status.Items, func(v AppGroupItemStatus, _ int) bool {
		return v.Kind == "Deployment"
	})
	if len(deployments) > 0 {
		allZero := lo.EveryBy(deployments, func(v AppGroupItemStatus) bool {
			return v.IsZeroReplicas
		})
		g.Status.IsZeroReplicas = allZero
	}
}

func (g *AppGroup) GetDomains() []string {
	var result []string
	if raw := g.Annotations[DomainsAnnotation]; raw != "" && json.Unmarshal([]byte(raw), &result) == nil && result != nil {
		return result
	}
	return []string{}
}

func (g *AppGroup) GetDefaultDomain() string {
	return g.Annotations[DefaultDomainAnnotation]
}

func (g *AppGroup) SetDomain(domains []string) {
	if g.Annotations == nil {
		g.Annotations = make(map[string]string)
	}
	data, err := json.Marshal(domains)
	if err == nil {
		g.Annotations[DomainsAnnotation] = string(data)
	}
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
