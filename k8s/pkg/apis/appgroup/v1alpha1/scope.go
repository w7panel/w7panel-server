package v1alpha1

import (
	"fmt"
	"strings"

	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/validation"
)

const NamespaceLabel = "w7panel.com/namespace"

// Namespace names cannot contain dots. The release name may contain them.
func ClusterName(namespace, name string) string {
	if name == "" || namespace == "" || namespace == "default" {
		return name
	}
	return namespace + "." + name
}

func ValidateGroupLabel(name string) error {
	if name == "" || len(validation.IsValidLabelValue(name)) != 0 {
		return fmt.Errorf("AppGroup 名称 %q 无法用作 Kubernetes 标签值，最长 63 个字符", name)
	}
	return nil
}

func ClusterKey(namespace, name string) types.NamespacedName {
	return types.NamespacedName{Name: ClusterName(namespace, name)}
}

func LogicalName(namespace, name string) string {
	if namespace == "" || namespace == "default" {
		return name
	}
	return strings.TrimPrefix(name, namespace+".")
}

// GroupName returns metadata.name for both stored AppGroups and logical controller copies.
func (g *AppGroup) GroupName() string {
	if g.Namespace == "" {
		return g.Name
	}
	if g.groupName != "" {
		return g.groupName
	}
	return ClusterName(g.Namespace, g.Name)
}

// HelmReleaseName is only for a Helm operation. Older groups may have no
// Helm annotations and retain their original namespace-local release name.
func (g *AppGroup) HelmReleaseName() string {
	namespace := g.Namespace
	if namespace == "" {
		namespace = g.Labels[NamespaceLabel]
	}
	if name := g.Annotations["meta.helm.sh/release-name"]; name != "" && g.Annotations["meta.helm.sh/release-namespace"] == namespace {
		return name
	}
	if g.Namespace != "" {
		return g.Name
	}
	return LogicalName(namespace, g.Name)
}

// A dotted default name can coincide with a different namespace's cluster key.
func (g *AppGroup) CheckNamespace(namespace string) error {
	if namespace == "" {
		namespace = "default"
	}
	if g.Labels[NamespaceLabel] != namespace {
		return fmt.Errorf("AppGroup %s 不属于命名空间 %s", g.Name, namespace)
	}
	return nil
}

// LogicalCopy is for Helm and legacy business logic only. Never mutate cache objects.
func (g *AppGroup) LogicalCopy() *AppGroup {
	if g == nil {
		return nil
	}
	out := g.DeepCopy()
	if out.Namespace == "" {
		out.Namespace = out.Labels[NamespaceLabel]
		out.groupName = g.Name
		out.Name = LogicalName(out.Namespace, out.Name)
	}
	return out
}

func (g *AppGroup) ClusterCopy() *AppGroup {
	out := g.DeepCopy()
	if out.Namespace != "" {
		if out.Labels == nil {
			out.Labels = map[string]string{}
		}
		out.Labels[NamespaceLabel] = out.Namespace
		out.Name = g.GroupName()
		out.groupName = ""
		out.Namespace = ""
	}
	return out
}

// RestoreNamesAndNamespaces 将查询结果中的集群资源名还原为空间内的组名，并补回命名空间。
func (l *AppGroupList) RestoreNamesAndNamespaces() {
	for i := range l.Items {
		l.Items[i] = *l.Items[i].LogicalCopy()
	}
}
