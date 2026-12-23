package appgroup

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	api "github.com/w7panel/w7panel/k8s/pkg/apis/appgroup/v1alpha1"
	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apiequality "k8s.io/apimachinery/pkg/api/equality"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// 准入到父对象落库之间不能只依赖上次调度的 remaining。
// 在组上带版本写入增量，调度器观察到对应 UID、规格和卷后与新用量一起结算。
// 外层请求若被其他准入器拒绝，超时后自动收回未落地的预留。
const templateReservationsKey = "w7panel.com/template-reservations"

type templateReservation struct {
	Target   corev1.ResourceList `json:"target"`
	Volume   string              `json:"volume,omitempty"`
	Delta    corev1.ResourceList `json:"delta"`
	Replicas int32               `json:"replicas"`
	Expires  int64               `json:"expires"`
}

type templateReservations map[types.UID]templateReservation

func readReservations(group *api.AppGroup) (templateReservations, error) {
	pending := templateReservations{}
	if raw := group.Annotations[templateReservationsKey]; raw != "" {
		if err := json.Unmarshal([]byte(raw), &pending); err != nil || pending == nil {
			return nil, fmt.Errorf("应用组 %s 的模板预留记录无效", group.Name)
		}
	}
	return pending, nil
}

func (pending templateReservations) write(group *api.AppGroup) error {
	if len(pending) == 0 {
		delete(group.Annotations, templateReservationsKey)
		return nil
	}
	data, err := json.Marshal(pending)
	if err != nil {
		return err
	}
	if group.Annotations == nil {
		group.Annotations = map[string]string{}
	}
	group.Annotations[templateReservationsKey] = string(data)
	return nil
}

// Webhook 使用上次快照对应的增量。调度时以本轮包含候选副本的卷容量为基线，
// 仅保留还未覆盖的部分，避免同卷扩容和新增副本分别占用同一笔额度。
func (pending templateReservations) total(allocated diskVolumes) corev1.ResourceList {
	amount := corev1.ResourceList{}
	volumes := diskVolumes{}
	for _, change := range pending {
		for name, q := range change.Delta {
			if name == corev1.ResourceEphemeralStorage && change.Volume != "" {
				if allocated != nil {
					q = change.Target[name].DeepCopy()
					q.Sub(allocated[change.Volume])
				}
				q = volumes.increase(change.Volume, q)
			}
			addResources(amount, corev1.ResourceList{name: q})
		}
	}
	return amount
}

func (pending templateReservations) settle(group *api.AppGroup, entries []*groupedResource) error {
	if len(pending) == 0 {
		return nil
	}
	now := time.Now().Unix()
	for uid, change := range pending {
		if !QuotaEnabled(group) || change.Expires <= now {
			delete(pending, uid)
		}
	}
	for _, entry := range entries {
		uid := entry.object.GetUID()
		change, ok := pending[uid]
		job, isJob := entry.object.(*batchv1.Job)
		if !ok && isJob {
			uid = types.UID("Job/" + job.Name)
			change, ok = pending[uid]
		}
		if !ok {
			continue
		}
		if isJob {
			if Terminal(job) {
				delete(pending, uid)
				continue
			}
			// 恢复和增加并行数都不会改变 Pod 模板。看到新的并行数后才能结算。
			if entry.admitted != change.Replicas {
				continue
			}
		}
		current, err := podResources(entry.template)
		if err != nil {
			return err
		}
		if change.Volume == entry.template.Annotations[rootfsVolumeAnnotation] && apiequality.Semantic.DeepEqual(current, change.Target) {
			delete(pending, uid)
		}
	}
	return pending.write(group)
}

// Used 为空也可能是没有运行中的 Pod。只在缺少本次增配所需的指标时核对 Pod。
func checkResizeMetrics(ctx context.Context, reader client.Reader, group *api.AppGroup, increase corev1.ResourceList) error {
	status := group.Status.Scheduling
	if status == nil {
		return nil
	}
	missing := false
	for _, name := range []corev1.ResourceName{corev1.ResourceCPU, corev1.ResourceMemory} {
		if q := increase[name]; q.Sign() <= 0 {
			continue
		}
		if status.Resources != nil {
			if _, ok := status.Resources.Used[name]; ok {
				continue
			}
		}
		missing = true
	}
	if !missing {
		return nil
	}
	for _, item := range status.Items {
		if item.Kind != "Pod" {
			continue
		}
		pod := &corev1.Pod{}
		if err := reader.Get(ctx, client.ObjectKey{Namespace: group.Namespace, Name: item.Name}, pod); err != nil {
			if client.IgnoreNotFound(err) != nil {
				return err
			}
			continue
		}
		if (item.UID == "" || item.UID == string(pod.UID)) && activePod(*pod) && pod.Status.Phase == corev1.PodRunning && !countOnlyPod(group, pod) {
			return fmt.Errorf("应用组 %s 的 CPU 或内存指标缺失，请在指标恢复后再提高规格", group.Name)
		}
	}
	return nil
}

// 共享卷可能已由另一个工作负载按更大的容量预留。按 UID 核对缓存中的模板，
// 避免把同一份容量重复申请。
func reservedDisk(ctx context.Context, reader client.Reader, group *api.AppGroup, volume string, pending templateReservations) (resource.Quantity, error) {
	var largest resource.Quantity
	if group.Status.Scheduling == nil {
		return largest, nil
	}
	for _, item := range group.Status.Scheduling.Items {
		if _, held := pending[types.UID(item.UID)]; held || item.AdmittedReplicas == 0 && item.Kind != "Pod" {
			continue
		}
		var obj client.Object
		var metadata *metav1.ObjectMeta
		var spec *corev1.PodSpec
		switch item.Kind {
		case "Deployment":
			d := &appsv1.Deployment{}
			obj, metadata, spec = d, &d.Spec.Template.ObjectMeta, &d.Spec.Template.Spec
		case "StatefulSet":
			st := &appsv1.StatefulSet{}
			obj, metadata, spec = st, &st.Spec.Template.ObjectMeta, &st.Spec.Template.Spec
		case "DaemonSet":
			ds := &appsv1.DaemonSet{}
			obj, metadata = ds, &ds.Spec.Template.ObjectMeta
		case "Job":
			j := &batchv1.Job{}
			obj, metadata, spec = j, &j.Spec.Template.ObjectMeta, &j.Spec.Template.Spec
		case "Pod":
			pod := &corev1.Pod{}
			obj, metadata = pod, &pod.ObjectMeta
		default:
			continue
		}
		if err := reader.Get(ctx, client.ObjectKey{Namespace: group.Namespace, Name: item.Name}, obj); err != nil {
			if client.IgnoreNotFound(err) != nil {
				return largest, err
			}
			continue
		}
		if string(obj.GetUID()) != item.UID || SchedulingGroupName(group.Namespace, obj) != group.GroupName() {
			continue
		}
		if spec != nil && CountPodsOnly(group, spec) {
			continue
		}
		if pod, ok := obj.(*corev1.Pod); ok && (!activePod(*pod) || countOnlyPod(group, pod)) {
			continue
		}
		annotations := metadata.Annotations
		if annotations[rootfsVolumeAnnotation] == volume {
			if value, err := resource.ParseQuantity(annotations[rootfsSizeAnnotation]); err == nil && value.Cmp(largest) > 0 {
				largest = value
			}
		}
	}
	return largest, nil
}

// ReserveTemplateChange 校验已占用名额的资源增量。新增副本仍由调度器逐个申请。
// 同一共享卷只补差额，换卷时旧 Pod 尚未退出，新卷需要单独预留。
func ReserveTemplateChange(ctx context.Context, reader client.Reader, writer client.Client, group *api.AppGroup, uid types.UID, old, next corev1.PodTemplateSpec, replicas int32, dryRun bool) error {
	return reserveChange(ctx, reader, writer, group, uid, old, next, replicas, replicas, dryRun)
}

// ReserveJob 在 Job 落库前按组版本占用额度，防止同时提交的任务使用同一份剩余额度。
// 新建和恢复按完整并行数申请，运行中增加并行数只补差额。
func ReserveJob(ctx context.Context, reader client.Reader, writer client.Client, group *api.AppGroup, job *batchv1.Job, previous int32, dryRun bool) error {
	uid := job.UID
	if uid == "" {
		// CREATE 准入时可能尚未分配 UID。同空间同名 Job 只能创建一次。
		if job.Name == "" {
			return fmt.Errorf("无法确定待准入 Job 的名称")
		}
		uid = types.UID("Job/" + job.Name)
	}
	return reserveChange(ctx, reader, writer, group, uid, job.Spec.Template, job.Spec.Template, previous, ptr.Deref(job.Spec.Parallelism, 1), dryRun)
}

// ReservedJobReplicas 允许已预留的 Job 在调度状态同步前创建 Pod。控制器确认后，
// 预留和正式名额在同一次 AppGroup 更新中交接。
func ReservedJobReplicas(group *api.AppGroup, job *batchv1.Job) int32 {
	if ptr.Deref(job.Spec.Suspend, false) || Terminal(job) {
		return 0
	}
	pending, err := readReservations(group)
	if err != nil {
		return 0
	}
	change, ok := pending[job.UID]
	if !ok {
		change, ok = pending[types.UID("Job/"+job.Name)]
	}
	if !ok || change.Expires <= time.Now().Unix() || change.Replicas != ptr.Deref(job.Spec.Parallelism, 1) ||
		change.Volume != job.Spec.Template.Annotations[rootfsVolumeAnnotation] {
		return 0
	}
	target, err := podResources(job.Spec.Template)
	if err != nil || !apiequality.Semantic.DeepEqual(target, change.Target) {
		return 0
	}
	return change.Replicas
}

func reserveChange(ctx context.Context, reader client.Reader, writer client.Client, group *api.AppGroup, uid types.UID, old, next corev1.PodTemplateSpec, previousReplicas, replicas int32, dryRun bool) error {
	if !QuotaEnabled(group) || replicas <= 0 || CountPodsOnly(group, &next.Spec) {
		return nil
	}
	limits := group.Spec.Scheduling.ResourceLimits
	var before corev1.ResourceList
	repairing := false
	if previousReplicas > 0 && CountPodsOnly(group, &old.Spec) {
		before = podCount(previousReplicas)
	} else if previousReplicas > 0 {
		repairing = cleanStoredQuantities(&old.Annotations, limits.CoveredResources, string(uid))
		var err error
		before, err = demand([]api.PodSet{{Replicas: previousReplicas, Template: old}}, diskVolumes{})
		if err != nil {
			return err
		}
	}
	after, err := demand([]api.PodSet{{Replicas: replicas, Template: next}}, diskVolumes{})
	if err != nil {
		return err
	}
	pending, err := readReservations(group)
	if err != nil {
		return err
	}
	target, err := podResources(next)
	if err != nil {
		return err
	}
	volume := next.Annotations[rootfsVolumeAnnotation]
	previous, held := pending[uid]
	if held && previous.Replicas == replicas && previous.Volume == volume && apiequality.Semantic.DeepEqual(previous.Target, target) {
		return nil // 同一个 UPDATE 可能经过两个 Webhook
	}
	reservation := templateReservation{Replicas: replicas, Target: target, Volume: volume, Delta: corev1.ResourceList{}, Expires: time.Now().Add(time.Minute).Unix()}
	used := pending.total(nil)
	for _, name := range limits.CoveredResources {
		extra := after[name].DeepCopy()
		if name != corev1.ResourceEphemeralStorage || old.Annotations[rootfsVolumeAnnotation] == next.Annotations[rootfsVolumeAnnotation] {
			extra.Sub(before[name])
		}
		if extra.Sign() <= 0 {
			continue
		}
		available, occupied := templateHeadroom(group, name, before[name])
		if name == corev1.ResourceEphemeralStorage && volume != "" && (old.Annotations[rootfsVolumeAnnotation] != volume || occupied.Cmp(before[name]) > 0) {
			reserved, err := reservedDisk(ctx, reader, group, volume, pending)
			if err != nil {
				return err
			}
			if reserved.Cmp(occupied) > 0 {
				reserved = occupied
			}
			delta := after[name].DeepCopy()
			delta.Sub(reserved)
			if delta.Sign() <= 0 {
				continue
			}
			if delta.Cmp(extra) < 0 {
				extra = delta
			}
		}
		if held {
			return fmt.Errorf("该工作负载上一次规格变更尚未结算，请稍后重试")
		}
		reservation.Delta[name] = extra
		if name == corev1.ResourceEphemeralStorage && volume != "" {
			// 相同共享卷的在途增量只取最大值。
			var largest resource.Quantity
			for _, other := range pending {
				if q := other.Delta[name]; other.Volume == volume && q.Cmp(largest) > 0 {
					largest = q
				}
			}
			extra = extra.DeepCopy()
			extra.Sub(largest)
			if extra.Sign() <= 0 {
				continue
			}
		}
		available.Sub(used[name])
		if extra.Cmp(available) > 0 {
			return fmt.Errorf("应用组 %s 的 %s 配额不足，当前副本需新增 %s，剩余 %s", group.Name, name, extra.String(), available.String())
		}
	}
	if len(reservation.Delta) == 0 {
		return nil
	}
	if status := group.Status.Scheduling; !repairing && status != nil && status.Phase == "InvalidResources" {
		return fmt.Errorf("应用组 %s 存在无效的资源声明，请先修正后再提高规格", group.Name)
	}
	if err := checkResizeMetrics(ctx, reader, group, reservation.Delta); err != nil {
		return err
	}
	if dryRun || uid == "" {
		return nil
	}
	stored := group.ClusterCopy()
	base := stored.DeepCopy()
	pending[uid] = reservation
	if err := pending.write(stored); err != nil {
		return err
	}
	return writer.Patch(ctx, stored, client.MergeFromWithOptions(base, client.MergeFromWithOptimisticLock{}))
}

func templateHeadroom(group *api.AppGroup, name corev1.ResourceName, prior resource.Quantity) (resource.Quantity, resource.Quantity) {
	limits := group.Spec.Scheduling.ResourceLimits
	// 同时检查当前上限和上次调度的剩余量，避免策略刚收紧时复用旧额度。
	available := limits.Resources[name].DeepCopy()
	occupied := prior
	var remaining corev1.ResourceList
	if status := group.Status.Scheduling; status != nil && status.Resources != nil {
		remaining = status.Resources.Remaining
		for _, value := range []resource.Quantity{status.Resources.Allocated[name], status.Resources.Used[name]} {
			if value.Cmp(occupied) > 0 {
				occupied = value
			}
		}
	}
	available.Sub(occupied)
	if left, ok := remaining[name]; ok && left.Cmp(available) < 0 {
		available = left
	}

	return available.DeepCopy(), occupied
}
