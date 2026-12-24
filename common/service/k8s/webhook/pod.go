package webhook

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"slices"

	"github.com/w7panel/w7panel/common/helper"
	"github.com/w7panel/w7panel/common/service/k8s"
	"github.com/w7panel/w7panel/common/service/k8s/appgroup"
	"github.com/w7panel/w7panel/common/service/k8s/pid"
	addon "github.com/w7panel/w7panel/k8s/pkg/apis/addon/v1alpha1"
	api "github.com/w7panel/w7panel/k8s/pkg/apis/appgroup/v1alpha1"
	admissionv1 "k8s.io/api/admission/v1"
	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"
)

func (m *ResourceMutator) handlePod(ctx context.Context, req admission.Request) admission.Response {
	slog.Debug("处理 Pod admission 请求")

	// 解码请求中的 Pod 资源
	pod := &corev1.Pod{}
	if err := (m.decoder).Decode(req, pod); err != nil {
		return admission.Errored(http.StatusBadRequest, err)
	}
	if k8s.PodRuntimeAnnotation(pod, "create-pod") == "false" {
		return admission.Denied("不允许创建pod")
	}
	if pod.Namespace == "default" {
		pid.WebHookPid(pod.DeepCopy()) //default 命名空间下，才执行 pid 注入
	}

	modified := false
	// 注入的初始化容器同样受应用组上限约束。
	if isRootCAInjectionEnabled(pod) {
		modified = injectRootCA(pod)
	}
	if req.Operation == admissionv1.Create {
		var source metav1.Object = pod
		var parent client.Object
		// 早于分组创建的 Helm 模板可能没有归属注解。沿真实属主链查找，不能按名称猜测。
		var owner *metav1.OwnerReference
		if !appgroup.HasSchedulingAnnotations(pod.Annotations) {
			var err error
			parent, owner, err = m.podController(ctx, req.Namespace, pod)
			if err != nil {
				return admission.Errored(http.StatusInternalServerError, err)
			}
			if parent != nil {
				source = parent
			}
		}
		name := appgroup.SchedulingGroupName(req.Namespace, source)
		group, err := m.schedulingGroup(ctx, req.Namespace, name, source)
		if err != nil {
			return admission.Denied(err.Error())
		}
		if group != nil && !appgroup.HasSchedulingAnnotations(pod.Annotations) {
			ensureAnnotations(pod)
			pod.Annotations[api.GroupNameKey] = group.GroupName()
			modified = true
		}
		if group != nil && appgroup.QuotaEnabled(group) {
			if parent == nil {
				parent, owner, err = m.podParent(ctx, group.Namespace, group.GroupName(), pod)
				if err != nil {
					return admission.Denied(err.Error())
				}
			}
			if err := m.checkPodAdmission(ctx, group, pod, parent, owner); err != nil {
				return admission.Denied(err.Error())
			}
		}
	}

	if helper.IsLxcfsEnabled() || isLxcfsAnnotationEnabled(pod) {
		modified = injectLxcfs(pod) || modified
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

// podParent 对正常准入和组删除后的 Helm 归属检查使用同一条属主链。
func (m *ResourceMutator) podParent(ctx context.Context, namespace, group string, pod *corev1.Pod) (client.Object, *metav1.OwnerReference, error) {
	parent, owner, err := m.podController(ctx, namespace, pod)
	if err != nil {
		return nil, nil, err
	}
	if parent == nil || appgroup.SchedulingGroupName(namespace, parent) != group {
		return nil, nil, fmt.Errorf("Pod controller does not belong to AppGroup %s", group)
	}
	return parent, owner, nil
}

// 未指定组名的独立 Pod 或其他控制器不参与归组。显式归组由 podParent 强制要求属主匹配。
func (m *ResourceMutator) podController(ctx context.Context, namespace string, pod *corev1.Pod) (client.Object, *metav1.OwnerReference, error) {
	owner := metav1.GetControllerOfNoCopy(pod)
	if owner == nil || owner.UID == "" {
		return nil, nil, nil
	}
	version := "apps/v1"
	if owner.Kind == "Job" {
		version = "batch/v1"
	}
	if owner.APIVersion != "" && owner.APIVersion != version {
		return nil, nil, nil
	}
	var parent client.Object
	switch owner.Kind {
	case "ReplicaSet":
		deployment, err := appgroup.ReplicaSetDeployment(ctx, m.liveReader, namespace, owner)
		if err != nil || deployment == nil || deployment.UID == "" {
			return nil, nil, err
		}
		owner, parent = deployment, &appsv1.Deployment{}
	case "StatefulSet":
		parent = &appsv1.StatefulSet{}
	case "Job":
		parent = &batchv1.Job{}
	case "DaemonSet":
		parent = &appsv1.DaemonSet{}
	default:
		return nil, nil, nil
	}
	if err := m.liveReader.Get(ctx, client.ObjectKey{Namespace: namespace, Name: owner.Name}, parent); err != nil {
		return nil, nil, client.IgnoreNotFound(err)
	}
	if parent.GetUID() != owner.UID || parent.GetDeletionTimestamp() != nil {
		return nil, nil, nil
	}
	return parent, owner, nil
}

func (m *ResourceMutator) checkPodAdmission(ctx context.Context, group *api.AppGroup, pod *corev1.Pod, parent client.Object, owner *metav1.OwnerReference) error {
	if parent.GetAnnotations()[addon.ResumeAnnotation] != "" {
		return fmt.Errorf("%s %s is suspended", owner.Kind, owner.Name)
	}
	var template *corev1.PodTemplateSpec
	var selector *metav1.LabelSelector
	var target int32
	item := schedulingItem(group, owner.Kind, owner.Name, owner.UID)
	var daemonNode string
	switch v := parent.(type) {
	case *appsv1.Deployment:
		selector, template = v.Spec.Selector, &v.Spec.Template
		target = ptr.Deref(v.Spec.Replicas, 1)
	case *appsv1.StatefulSet:
		selector, template = v.Spec.Selector, &v.Spec.Template
		target = ptr.Deref(v.Spec.Replicas, 1)
	case *batchv1.Job:
		selector, template = v.Spec.Selector, &v.Spec.Template
		if !ptr.Deref(v.Spec.Suspend, false) && !appgroup.Terminal(v) {
			target = ptr.Deref(v.Spec.Parallelism, 1)
		}
	case *appsv1.DaemonSet:
		selector, template = v.Spec.Selector, &v.Spec.Template
		daemonNode = appgroup.DaemonPodNode(pod)
		if item == nil || daemonNode == "" || !slices.Contains(item.AdmittedNodes, daemonNode) ||
			appgroup.DaemonWaiting(v) {
			return fmt.Errorf("DaemonSet %s is waiting for AppGroup node admission", owner.Name)
		}
		target = item.AdmittedReplicas
	default:
		return fmt.Errorf("unsupported grouped Pod controller")
	}
	var slots int32
	if item != nil {
		slots = item.AdmittedReplicas
	}
	if job, ok := parent.(*batchv1.Job); ok && slots < target {
		slots = max(slots, appgroup.ReservedJobReplicas(group, job))
	}
	if slots <= 0 || target <= 0 {
		return fmt.Errorf("%s %s is waiting for AppGroup admission", owner.Kind, owner.Name)
	}
	if err := appgroup.ValidateAdmittedPod(group, *template, pod); err != nil {
		return err
	}
	opts := []client.ListOption{client.InNamespace(group.Namespace)}
	if selector != nil {
		filter, err := metav1.LabelSelectorAsSelector(selector)
		if err != nil {
			return err
		}
		opts = append(opts, client.MatchingLabelsSelector{Selector: filter})
	}
	list := &corev1.PodList{}
	if err := m.liveReader.List(ctx, list, opts...); err != nil {
		return err
	}
	controllers := map[types.UID]bool{metav1.GetControllerOfNoCopy(pod).UID: true}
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
		if occupied >= slots || daemonNode != "" && appgroup.DaemonPodNode(existing) == daemonNode {
			return fmt.Errorf("%s %s has no free AppGroup slots", owner.Kind, owner.Name)
		}
	}
	return nil
}

func isLxcfsAnnotationEnabled(pod *corev1.Pod) bool {
	return k8s.PodRuntimeAnnotation(pod, "lxcfs") == "true"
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
