package webhook

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"slices"

	"github.com/w7panel/w7panel/common/helper"
	"github.com/w7panel/w7panel/common/service/k8s/appgroup"
	"github.com/w7panel/w7panel/common/service/k8s/pid"
	api "github.com/w7panel/w7panel/k8s/pkg/apis/appgroup/v1alpha1"
	admissionv1 "k8s.io/api/admission/v1"
	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"
)

func (m *ResourceMutator) handlePod(ctx context.Context, req admission.Request) admission.Response {
	slog.Info("处理 Pod admission 请求")

	// 解码请求中的 Pod 资源
	pod := &corev1.Pod{}
	if err := (m.decoder).Decode(req, pod); err != nil {
		return admission.Errored(http.StatusBadRequest, err)
	}
	if pod.Annotations != nil {
		val, ok := pod.Annotations["w7.cc/create-pod"]
		if ok && val == "false" {
			return admission.Denied("不允许创建pod")
		}
	}
	if pod.Namespace == "default" {
		pid.WebHookPid(pod.DeepCopy()) //default 命名空间下，才执行 pid 注入
	}

	modified := false
	if req.Operation == admissionv1.Create {
		name := appgroup.SchedulingGroupName(req.Namespace, pod)
		group, err := m.schedulingGroup(ctx, req.Namespace, name, pod)
		if err != nil {
			return admission.Denied(err.Error())
		}
		if group != nil && appgroup.QueueingEnabled(group) {
			if err := m.checkPodAdmission(ctx, group, pod); err != nil {
				return admission.Denied(err.Error())
			}
		}
	}

	if helper.IsLxcfsEnabled() {
		modified = injectLxcfs(pod) || modified
	}
	if isLxcfsAnnotationEnabled(pod) {
		modified = injectLxcfs(pod) || modified
	}
	if isRootCAInjectionEnabled(pod) {
		modified = injectRootCA(pod) || modified
	}
	if !modified {
		return admission.Allowed("Pod cpu memory 无需配置")
	}
	marshaledPod, err := json.Marshal(pod)
	if err != nil {
		return admission.Errored(http.StatusInternalServerError, err)
	}

	// 返回修改后的资源
	return admission.PatchResponseFromRaw(req.Object.Raw, marshaledPod)
}

// checkPodAdmission 只核对已分配给控制器的名额，不在 Webhook 再排一次队。
func (m *ResourceMutator) checkPodAdmission(ctx context.Context, group *api.AppGroup, pod *corev1.Pod) error {
	owner := metav1.GetControllerOfNoCopy(pod)
	if owner == nil || owner.UID == "" {
		return fmt.Errorf("direct grouped Pods are not supported")
	}
	controllers := map[types.UID]bool{owner.UID: true}
	if owner.Kind == "Deployment" {
		return fmt.Errorf("Deployment Pods require a ReplicaSet")
	}
	if owner.Kind == "ReplicaSet" {
		deployment, err := appgroup.ReplicaSetDeployment(ctx, m.liveReader, group.Namespace, owner)
		if err != nil {
			return err
		}
		if deployment == nil {
			return fmt.Errorf("ReplicaSet has no matching Deployment")
		}
		owner = deployment
	}
	item := schedulingItem(group, owner.Kind, owner.Name, owner.UID)
	if item == nil || item.AdmittedReplicas <= 0 {
		return fmt.Errorf("%s %s is waiting for AppGroup admission", owner.Kind, owner.Name)
	}

	var parent client.Object
	var selector **metav1.LabelSelector
	switch owner.Kind {
	case "Deployment":
		d := &appsv1.Deployment{}
		parent, selector = d, &d.Spec.Selector
	case "StatefulSet":
		s := &appsv1.StatefulSet{}
		parent, selector = s, &s.Spec.Selector
	case "Job":
		j := &batchv1.Job{}
		parent, selector = j, &j.Spec.Selector
	case "DaemonSet":
		if !slices.Contains(item.AdmittedNodes, appgroup.DaemonPodNode(pod)) {
			return fmt.Errorf("DaemonSet is waiting for AppGroup node admission")
		}
		d := &appsv1.DaemonSet{}
		parent, selector = d, &d.Spec.Selector
	default:
		return fmt.Errorf("unsupported grouped Pod controller")
	}
	if err := m.liveReader.Get(ctx, client.ObjectKey{Namespace: group.Namespace, Name: owner.Name}, parent); err != nil {
		return err
	}
	if parent.GetUID() != owner.UID || parent.GetDeletionTimestamp() != nil || appgroup.SchedulingGroupName(group.Namespace, parent) != group.Name {
		return fmt.Errorf("Pod controller no longer belongs to AppGroup %s", group.Name)
	}
	if err := appgroup.ValidateTemplate(group, corev1.PodTemplateSpec{ObjectMeta: pod.ObjectMeta, Spec: pod.Spec}); err != nil {
		return err
	}
	opts := []client.ListOption{client.InNamespace(group.Namespace)}
	if *selector != nil {
		filter, err := metav1.LabelSelectorAsSelector(*selector)
		if err != nil {
			return err
		}
		opts = append(opts, client.MatchingLabelsSelector{Selector: filter})
	}
	list := &corev1.PodList{}
	if err := m.liveReader.List(ctx, list, opts...); err != nil {
		return err
	}
	var occupied int32
	for i := range list.Items {
		existing := &list.Items[i]
		controller := metav1.GetControllerOfNoCopy(existing)
		if controller == nil || !appgroup.PodOccupiesSlot(existing) {
			continue
		}
		// 仅在出现其他版本的 Pod 时查对应的 ReplicaSet，所有版本共享名额。
		if _, seen := controllers[controller.UID]; !seen && owner.Kind == "Deployment" && controller.Kind == "ReplicaSet" {
			deployment, err := appgroup.ReplicaSetDeployment(ctx, m.liveReader, group.Namespace, controller)
			if err != nil {
				return err
			}
			controllers[controller.UID] = deployment != nil && deployment.UID == owner.UID
		}
		if !controllers[controller.UID] {
			continue
		}
		occupied++
		if occupied >= item.AdmittedReplicas || owner.Kind == "DaemonSet" && appgroup.DaemonPodNode(existing) == appgroup.DaemonPodNode(pod) {
			return fmt.Errorf("%s %s has no free AppGroup slots", owner.Kind, owner.Name)
		}
	}
	return nil
}

func isLxcfsAnnotationEnabled(pod *corev1.Pod) bool {
	if pod.Annotations == nil {
		return false
	}
	return pod.Annotations["w7.cc/lxcfs"] == "true"
}

func injectLxcfs(pod *corev1.Pod) bool {
	modified := false
	// https://github.com/ymping/lxcfs-admission-webhook/blob/main/cmd/volume.go
	for _, volume := range volumesTemplate {
		if !hasVolume(pod.Spec.Volumes, volume.Name) {
			pod.Spec.Volumes = append(pod.Spec.Volumes, volume)
			modified = true
		}
	}
	for i := range pod.Spec.Containers {
		for _, volumeMount := range volumeMountsTemplate {
			if !hasVolumeMount(pod.Spec.Containers[i].VolumeMounts, volumeMount.Name, volumeMount.MountPath) {
				pod.Spec.Containers[i].VolumeMounts = append(pod.Spec.Containers[i].VolumeMounts, volumeMount)
				modified = true
			}
		}
	}
	return modified
}

func hasVolume(volumes []corev1.Volume, name string) bool {
	for _, volume := range volumes {
		if volume.Name == name {
			return true
		}
	}
	return false
}

func hasVolumeMount(volumeMounts []corev1.VolumeMount, name string, mountPath string) bool {
	for _, volumeMount := range volumeMounts {
		if volumeMount.Name == name || volumeMount.MountPath == mountPath {
			return true
		}
	}
	return false
}

var volumeMountsTemplate = []corev1.VolumeMount{

	{
		Name:      "lxcfs-proc-cpuinfo",
		MountPath: "/proc/cpuinfo",
		ReadOnly:  true,
	},
	{
		Name:      "lxcfs-proc-meminfo",
		MountPath: "/proc/meminfo",
		ReadOnly:  true,
	},
	{
		Name:      "lxcfs-proc-diskstats",
		MountPath: "/proc/diskstats",
		ReadOnly:  true,
	},
	{
		Name:      "lxcfs-proc-stat",
		MountPath: "/proc/stat",
		ReadOnly:  true,
	},
	{
		Name:      "lxcfs-proc-swaps",
		MountPath: "/proc/swaps",
		ReadOnly:  true,
	},
	{
		Name:      "lxcfs-proc-uptime",
		MountPath: "/proc/uptime",
		ReadOnly:  true,
	},
	{
		Name:      "lxcfs-proc-loadavg",
		MountPath: "/proc/loadavg",
		ReadOnly:  true,
	},
	{
		Name:      "lxcfs-sys-devices-system-cpu-online",
		MountPath: "/sys/devices/system/cpu/online",
		ReadOnly:  true,
	},
}
var hostfiletype corev1.HostPathType

func init() {
	hostfiletype = corev1.HostPathFile
}

var volumesTemplate = []corev1.Volume{
	{
		Name: "lxcfs-proc-cpuinfo",
		VolumeSource: corev1.VolumeSource{
			HostPath: &corev1.HostPathVolumeSource{
				Path: "/var/lib/lxcfs/proc/cpuinfo",
				Type: &hostfiletype,
			},
		},
	},
	{
		Name: "lxcfs-proc-diskstats",
		VolumeSource: corev1.VolumeSource{
			HostPath: &corev1.HostPathVolumeSource{
				Path: "/var/lib/lxcfs/proc/diskstats",
				Type: &hostfiletype,
			},
		},
	},
	{
		Name: "lxcfs-proc-meminfo",
		VolumeSource: corev1.VolumeSource{
			HostPath: &corev1.HostPathVolumeSource{
				Path: "/var/lib/lxcfs/proc/meminfo",
				Type: &hostfiletype,
			},
		},
	},
	{
		Name: "lxcfs-proc-stat",
		VolumeSource: corev1.VolumeSource{
			HostPath: &corev1.HostPathVolumeSource{
				Path: "/var/lib/lxcfs/proc/stat",
				Type: &hostfiletype,
			},
		},
	},
	{
		Name: "lxcfs-proc-swaps",
		VolumeSource: corev1.VolumeSource{
			HostPath: &corev1.HostPathVolumeSource{
				Path: "/var/lib/lxcfs/proc/swaps",
				Type: &hostfiletype,
			},
		},
	},
	{
		Name: "lxcfs-proc-uptime",
		VolumeSource: corev1.VolumeSource{
			HostPath: &corev1.HostPathVolumeSource{
				Path: "/var/lib/lxcfs/proc/uptime",
				Type: &hostfiletype,
			},
		},
	},
	{
		Name: "lxcfs-proc-loadavg",
		VolumeSource: corev1.VolumeSource{
			HostPath: &corev1.HostPathVolumeSource{
				Path: "/var/lib/lxcfs/proc/loadavg",
				Type: &hostfiletype,
			},
		},
	},
	{
		Name: "lxcfs-sys-devices-system-cpu-online",
		VolumeSource: corev1.VolumeSource{
			HostPath: &corev1.HostPathVolumeSource{
				Path: "/var/lib/lxcfs/sys/devices/system/cpu/online",
				Type: &hostfiletype,
			},
		},
	},
}
