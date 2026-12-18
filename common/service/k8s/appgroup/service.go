package appgroup

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/client-go/kubernetes"
)

func (d *WorkloadManager) createOrUpdateSvc(svcName, svcNamespace string, svcPorts []corev1.ServicePort, selector map[string]string, svcType corev1.ServiceType, headless bool) error {
	svc, err := d.sdk.ClientSet.CoreV1().Services(svcNamespace).Get(context.TODO(), svcName, metav1.GetOptions{})
	if err != nil {
		if apierrors.IsNotFound(err) {
			svc = &corev1.Service{
				ObjectMeta: metav1.ObjectMeta{
					Name:      svcName,
					Namespace: svcNamespace,
				},
				Spec: corev1.ServiceSpec{
					Ports:    svcPorts,
					Selector: selector,
					Type:     svcType,
				},
				TypeMeta: metav1.TypeMeta{
					Kind:       "Service",
					APIVersion: "v1",
				},
			}
			if headless {
				svc.Spec.ClusterIP = "None"
			}
			_, err := d.sdk.ClientSet.CoreV1().Services(svcNamespace).Create(context.TODO(), svc, metav1.CreateOptions{})
			if err != nil {
				return fmt.Errorf("create service %s/%s: %w", svcNamespace, svcName, err)
			}
			return nil
		}
		return fmt.Errorf("get service %s/%s: %w", svcNamespace, svcName, err)
	}
	if svc != nil {
		if headless {
			svc.Spec.ClusterIP = "None"
		}
		// 同步 Headless 服务时保留已有同名的非 ClusterIP 服务。
		if svcType != corev1.ServiceTypeLoadBalancer && svc.Spec.Type != corev1.ServiceTypeClusterIP {
			return nil
		}
		svc.Spec.Ports = svcPorts
		_, err := d.sdk.ClientSet.CoreV1().Services(svcNamespace).Update(context.TODO(), svc, metav1.UpdateOptions{})
		if err != nil {
			return fmt.Errorf("update service %s/%s: %w", svcNamespace, svcName, err)
		}
	}
	return nil
}

func (d *WorkloadManager) delSvc(svcName, svcNamespace string) {
	_ = d.sdk.ClientSet.CoreV1().Services(svcNamespace).Delete(context.TODO(), svcName, metav1.DeleteOptions{})
}

func (d *WorkloadManager) fixSvc(ds WorkloadWrapperInterface, delete bool) error {
	if delete {
		d.delSvc(ds.Name()+"-lb", ds.Namespace())
		d.delSvc(ds.Name()+"-headless", ds.Namespace())
		return nil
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
	if len(servicePorts) == 0 {
		err := d.sdk.ClientSet.CoreV1().Services(ds.Namespace()).Delete(context.TODO(), ds.Name()+"-lb", metav1.DeleteOptions{})
		if err != nil && !apierrors.IsNotFound(err) {
			slog.Error("failed to delete service lb", slog.String("error", err.Error()))
		}
		return nil
	}
	return d.createOrUpdateSvc(ds.Name()+"-lb", ds.Namespace(), servicePorts, template.Labels, corev1.ServiceTypeLoadBalancer, false)
}

func (d *WorkloadManager) fixHeadlessSvc(ds WorkloadWrapperInterface) error {
	createHdSvc, headlessOk := ds.Annotations()["w7.cc/create-headless-svc"]
	if !headlessOk {
		return nil
	}
	if createHdSvc != "true" {
		d.delSvc(ds.Name()+"-headless", ds.Namespace())
		return nil
	}

	ports := ds.ContainerPorts()
	if len(ports) == 0 {
		d.delSvc(ds.Name()+"-headless", ds.Namespace())
		return nil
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
	return d.createOrUpdateSvc(ds.Name()+"-headless", ds.Namespace(), servicePorts, template.Labels, corev1.ServiceTypeClusterIP, true)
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

func ListAppGroupServices(ctx context.Context, client kubernetes.Interface, namespace, group string) ([]corev1.Service, error) {
	list, err := client.CoreV1().Services(metav1.NamespaceAll).List(ctx, metav1.ListOptions{})
	if apierrors.IsForbidden(err) {
		list, err = client.CoreV1().Services(namespace).List(ctx, metav1.ListOptions{})
	}
	if err != nil {
		return nil, err
	}
	result := make([]corev1.Service, 0)
	for _, service := range list.Items {
		if slices.Contains(resourceGroupKeys(&service), namespace+"/"+group) {
			result = append(result, service)
		}
	}
	return result, nil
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
		return nil, services.Delete(ctx, name, metav1.DeleteOptions{})
	}
	if len(template.Labels) == 0 {
		return nil, fmt.Errorf("workload pod labels are required")
	}
	if current == nil {
		labels := map[string]string{panelServiceLabel: "true"}
		for _, key := range []string{"w7panel.com/group-name", "w7panel.com/release-name", "w7panel.com/suffix", "app.kubernetes.io/instance"} {
			if value := workload.GetLabels()[key]; value != "" {
				labels[key] = value
			}
		}
		group := getResourceGroupName(workload.GetLabels())
		if group == "" {
			group = workload.GetAnnotations()["meta.helm.sh/release-name"]
		}
		if group == "" {
			group = workload.GetName()
		}
		labels["group"] = group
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
