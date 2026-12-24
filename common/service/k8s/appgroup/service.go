package appgroup

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strconv"
	"strings"

	appv1 "github.com/w7panel/w7panel/k8s/pkg/apis/appgroup/v1alpha1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/client-go/kubernetes"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// syncWorkloadService manages the workload's generated -lb and -headless services.
// Only a workload and a Service with the same explicit group can be synced.
func (d *WorkloadManager) syncWorkloadService(ds WorkloadWrapperInterface, suffix string, ports []corev1.ServicePort, selector map[string]string) error {
	groupName := ds.Labels()[groupNameKey]
	if groupName == "" {
		return nil
	}
	namespace, name := ds.Namespace(), ds.Name()+suffix
	services := d.sdk.ClientSet.CoreV1().Services(namespace)
	ctx := d.sdk.Ctx
	svc, err := services.Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) && len(ports) == 0 {
		return nil
	}
	if apierrors.IsNotFound(err) {
		svc = &corev1.Service{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace, Labels: map[string]string{groupNameKey: groupName}},
			Spec:       corev1.ServiceSpec{Ports: ports, Selector: selector, Type: corev1.ServiceTypeLoadBalancer},
		}
		if suffix == "-headless" {
			svc.Spec.Type = corev1.ServiceTypeClusterIP
			svc.Spec.ClusterIP = corev1.ClusterIPNone
		}
		_, err = services.Create(ctx, svc, metav1.CreateOptions{})
		return err
	}
	if err != nil {
		return err
	}
	if svc.Labels[groupNameKey] != groupName {
		return nil
	}
	if explicit := svc.Annotations[groupNameKey]; explicit != "" && explicit != groupName {
		return nil
	}
	if svc.Annotations["meta.helm.sh/release-name"] != "" || len(svc.OwnerReferences) > 0 {
		return nil
	}
	if len(ports) == 0 {
		err = services.Delete(ctx, name, metav1.DeleteOptions{Preconditions: &metav1.Preconditions{UID: &svc.UID}})
		return client.IgnoreNotFound(err)
	}
	if suffix == "-headless" {
		if svc.Spec.Type != corev1.ServiceTypeClusterIP {
			return nil
		}
		svc.Spec.ClusterIP = corev1.ClusterIPNone
	}
	svc.Spec.Ports = ports
	_, err = services.Update(ctx, svc, metav1.UpdateOptions{})
	return err
}

func (d *WorkloadManager) fixSvc(ds WorkloadWrapperInterface, delete bool) error {
	if delete {
		if err := d.syncWorkloadService(ds, "-lb", nil, nil); err != nil {
			return err
		}
		return d.syncWorkloadService(ds, "-headless", nil, nil)
	}
	if err := d.fixHeadlessSvc(ds); err != nil {
		return err
	}
	return d.fixLbSvc(ds)
}

func (d *WorkloadManager) fixLbSvc(ds WorkloadWrapperInterface) error {
	lbPortstr, ok := ds.Annotations()["w7.cc.app/ports"]
	if !ok {
		return nil
	}
	var lbPorts map[string]int32
	if err := json.Unmarshal([]byte(lbPortstr), &lbPorts); err != nil {
		slog.Error("failed to unmarshal ports", slog.String("error", err.Error()))
		return nil
	}
	ports := ds.ContainerPorts()
	if len(ports) == 0 {
		return nil
	}
	template := ds.PodTemplate()
	if template == nil {
		return nil
	}
	servicePorts := make([]corev1.ServicePort, 0)

	for _, port := range ports {

		p := strconv.Itoa(int(port.ContainerPort))
		lbPort, ok := lbPorts[p]
		if !ok {
			continue
		}
		if lbPort == 0 {
			continue
		}
		servicePorts = append(servicePorts, corev1.ServicePort{
			Name:     servicePortName(port),
			Protocol: port.Protocol,
			Port:     lbPort,
			TargetPort: intstr.IntOrString{
				IntVal: port.ContainerPort,
			},
		})
	}
	return d.syncWorkloadService(ds, "-lb", servicePorts, template.Labels)
}

func (d *WorkloadManager) fixHeadlessSvc(ds WorkloadWrapperInterface) error {
	createHdSvc, headlessOk := ds.Annotations()["w7.cc/create-headless-svc"]
	if !headlessOk {
		return nil
	}
	ports := ds.ContainerPorts()
	if createHdSvc != "true" || len(ports) == 0 {
		return d.syncWorkloadService(ds, "-headless", nil, nil)
	}
	template := ds.PodTemplate()
	if template == nil {
		return nil
	}
	servicePorts := make([]corev1.ServicePort, 0)
	for _, port := range ports {
		servicePorts = append(servicePorts, corev1.ServicePort{
			Name:     servicePortName(port),
			Protocol: port.Protocol,
			Port:     port.ContainerPort,
			TargetPort: intstr.IntOrString{
				IntVal: port.ContainerPort,
			},
		})
	}
	return d.syncWorkloadService(ds, "-headless", servicePorts, template.Labels)
}

func servicePortName(port corev1.ContainerPort) string {
	if port.Name != "" {
		return port.Name
	}
	protocol := strings.ToLower(string(port.Protocol))
	if protocol == "" {
		protocol = "tcp"
	}
	return protocol + "-" + strconv.Itoa(int(port.ContainerPort))
}

const panelServiceLabel = "w7.cc/panel-service"

func PanelServiceName(name string, uid string) string {
	suffix := strings.ReplaceAll(uid, "-", "")
	if len(suffix) > 12 {
		suffix = suffix[:12]
	}
	base := name
	if len(base) > 47 {
		base = strings.TrimRight(base[:47], "-")
	}
	return base + "-w7-" + suffix
}

// The selector establishes group membership. A cross-namespace Service also
// needs a complete Helm owner reference to establish the owning namespace.
func serviceOwnerNamespace(svc *corev1.Service) string {
	if ns := svc.Annotations["meta.helm.sh/release-namespace"]; ns != "" && svc.Annotations["meta.helm.sh/release-name"] != "" {
		return ns
	}
	return svc.Namespace
}

// ServiceGroup returns the owning namespace and the exact cluster-scoped group name.
func ServiceGroup(svc *corev1.Service) (string, string) {
	namespace := serviceOwnerNamespace(svc)
	name, bound := svc.Labels[groupNameKey]
	if !bound && namespace == metav1.NamespaceDefault && svc.Namespace == metav1.NamespaceDefault {
		name = svc.Labels["group"]
	}
	return namespace, name
}

func ListAppGroupServices(ctx context.Context, client kubernetes.Interface, namespace, groupName string) ([]corev1.Service, error) {
	if err := appv1.ValidateGroupLabel(groupName); err != nil {
		return nil, err
	}
	options := metav1.ListOptions{LabelSelector: labels.Set{groupNameKey: groupName}.AsSelector().String()}
	list, err := client.CoreV1().Services(metav1.NamespaceAll).List(ctx, options)
	if apierrors.IsForbidden(err) {
		list, err = client.CoreV1().Services(namespace).List(ctx, options)
	}
	if err != nil {
		return nil, err
	}
	// Older panel-created Services in default only carried the "group" label.
	// A current binding always wins, including when a Service has moved groups.
	if namespace == metav1.NamespaceDefault {
		legacy, err := client.CoreV1().Services(namespace).List(ctx, metav1.ListOptions{
			LabelSelector: "group=" + groupName + ",!" + groupNameKey,
		})
		if err != nil {
			return nil, err
		}
		list.Items = append(list.Items, legacy.Items...)
	}
	result := make([]corev1.Service, 0)
	for _, service := range list.Items {
		owner, name := ServiceGroup(&service)
		if service.DeletionTimestamp == nil && owner == namespace && name == groupName {
			result = append(result, service)
		}
	}
	return result, nil
}

// Only remove services owned by this group in its own namespace. Helm manages
// any cross-namespace resources. UID preconditions protect replacement services.
func cleanGroupServices(ctx context.Context, client kubernetes.Interface, namespace, groupName string) error {
	if err := appv1.ValidateGroupLabel(groupName); err != nil {
		return err
	}
	services := client.CoreV1().Services(namespace)
	list, err := services.List(ctx, metav1.ListOptions{LabelSelector: labels.Set{groupNameKey: groupName}.AsSelector().String()})
	if err != nil {
		return err
	}
	for i := range list.Items {
		svc := &list.Items[i]
		if serviceOwnerNamespace(svc) != namespace {
			continue
		}
		if err := services.Delete(ctx, svc.Name, metav1.DeleteOptions{Preconditions: &metav1.Preconditions{UID: &svc.UID}}); err != nil && !apierrors.IsNotFound(err) {
			return err
		}
	}
	return nil
}

// ReconcilePanelService is called only after a user saves ports in the panel UI.
func ReconcilePanelService(ctx context.Context, client kubernetes.Interface, workload metav1.Object, kind string, template corev1.PodTemplateSpec) (*corev1.Service, error) {
	if workload.GetUID() == "" {
		return nil, fmt.Errorf("workload UID is required")
	}
	name := PanelServiceName(workload.GetName(), string(workload.GetUID()))
	services := client.CoreV1().Services(workload.GetNamespace())
	current, err := services.Get(ctx, name, metav1.GetOptions{})
	if err != nil && !apierrors.IsNotFound(err) {
		return nil, err
	}
	if apierrors.IsNotFound(err) {
		current = nil
	}
	if err == nil && (current.Labels[panelServiceLabel] != "true" || len(current.OwnerReferences) != 1 || current.OwnerReferences[0].UID != workload.GetUID()) {
		return nil, fmt.Errorf("service %s is not owned by this workload", name)
	}
	ports := make([]corev1.ServicePort, 0)
	seen := map[string]bool{}
	for _, container := range template.Spec.Containers {
		for _, port := range container.Ports {
			if port.ContainerPort < 1 || port.ContainerPort > 65535 {
				return nil, fmt.Errorf("invalid container port %d", port.ContainerPort)
			}
			protocol := port.Protocol
			if protocol == "" {
				protocol = corev1.ProtocolTCP
			}
			key := fmt.Sprintf("%s-%d", protocol, port.ContainerPort)
			if seen[key] {
				continue
			}
			seen[key] = true
			ports = append(ports, corev1.ServicePort{Name: strings.ToLower(key), Port: port.ContainerPort, Protocol: protocol})
		}
	}
	if len(ports) == 0 {
		if current == nil {
			return nil, nil
		}
		return nil, services.Delete(ctx, name, metav1.DeleteOptions{Preconditions: &metav1.Preconditions{UID: &current.UID}})
	}
	if len(template.Labels) == 0 {
		return nil, fmt.Errorf("workload pod labels are required")
	}
	if current == nil {
		labels := map[string]string{panelServiceLabel: "true"}
		if groupName := workload.GetLabels()[groupNameKey]; groupName != "" {
			labels[groupNameKey] = groupName
		}
		owner := metav1.OwnerReference{APIVersion: "apps/v1", Kind: kind, Name: workload.GetName(), UID: workload.GetUID()}
		return services.Create(ctx, &corev1.Service{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: workload.GetNamespace(), Labels: labels, OwnerReferences: []metav1.OwnerReference{owner}},
			Spec:       corev1.ServiceSpec{Type: corev1.ServiceTypeClusterIP, Selector: template.Labels, Ports: ports},
		}, metav1.CreateOptions{})
	}
	current.Spec.Selector = template.Labels
	current.Spec.Ports = ports
	return services.Update(ctx, current, metav1.UpdateOptions{})
}
