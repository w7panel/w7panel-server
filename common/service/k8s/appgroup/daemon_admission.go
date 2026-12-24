package appgroup

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"

	addon "github.com/w7panel/w7panel/k8s/pkg/apis/addon/v1alpha1"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apiequality "k8s.io/apimachinery/pkg/api/equality"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const (
	DaemonAdmissionKey = "w7panel.com/daemon-admission"
	daemonRolloutKey   = "w7panel.com/daemon-rolling-update"
)

// 只备份被替换的必需条件。快照保存在 DaemonSet 顶层，不进入 Pod 或聚合 Workload。
type daemonAdmission struct {
	Original *corev1.NodeSelector `json:"original,omitempty"`
	Nodes    []string             `json:"nodes,omitempty"`
}

func daemonRequired(spec *corev1.PodSpec) *corev1.NodeSelector {
	if spec.Affinity == nil || spec.Affinity.NodeAffinity == nil {
		return nil
	}
	return spec.Affinity.NodeAffinity.RequiredDuringSchedulingIgnoredDuringExecution
}

func DaemonWaiting(ds *appsv1.DaemonSet) bool {
	required := daemonRequired(&ds.Spec.Template.Spec)
	if ds.Annotations[DaemonAdmissionKey] == "" || required == nil || len(required.NodeSelectorTerms) != 1 {
		return false
	}
	term := required.NodeSelectorTerms[0]
	return len(term.MatchExpressions) == 0 && len(term.MatchFields) == 0
}

func setDaemonRequired(spec *corev1.PodSpec, required *corev1.NodeSelector) {
	if required == nil {
		if daemonRequired(spec) == nil {
			return
		}
		affinity := spec.Affinity
		affinity.NodeAffinity.RequiredDuringSchedulingIgnoredDuringExecution = nil
		if len(affinity.NodeAffinity.PreferredDuringSchedulingIgnoredDuringExecution) == 0 {
			affinity.NodeAffinity = nil
		}
		if affinity.NodeAffinity == nil && affinity.PodAffinity == nil && affinity.PodAntiAffinity == nil {
			spec.Affinity = nil
		}
		return
	}
	if spec.Affinity == nil {
		spec.Affinity = &corev1.Affinity{}
	}
	if spec.Affinity.NodeAffinity == nil {
		spec.Affinity.NodeAffinity = &corev1.NodeAffinity{}
	}
	spec.Affinity.NodeAffinity.RequiredDuringSchedulingIgnoredDuringExecution = required
}

// 单个空 term 不匹配任何节点。不能追加在原有条件后，因为多个 term 是 OR 关系。
func (a daemonAdmission) terms(yield func(corev1.NodeSelectorTerm) bool) {
	original := []corev1.NodeSelectorTerm{{}}
	if a.Original != nil {
		original = a.Original.NodeSelectorTerms
	}
	emitted := false
	for _, term := range original {
		if a.Original != nil && len(term.MatchFields)+len(term.MatchExpressions) == 0 {
			continue
		}
		for _, node := range a.Nodes {
			// 保留原分支的全部匹配条件，不能将空分支扩展为可调度的分支。
			t := term
			t.MatchFields = append(slices.Clip(term.MatchFields), corev1.NodeSelectorRequirement{
				Key: "metadata.name", Operator: corev1.NodeSelectorOpIn, Values: []string{node},
			})
			emitted = true
			if !yield(t) {
				return
			}
		}
	}
	if !emitted {
		yield(corev1.NodeSelectorTerm{})
	}
}

// 逐项核对实际条件，不按注解中节点数和分支数的乘积预分配内存。
func (a daemonAdmission) matches(required *corev1.NodeSelector) bool {
	if required == nil {
		return false
	}
	terms := required.NodeSelectorTerms
	for expected := range a.terms {
		if len(terms) == 0 || !apiequality.Semantic.DeepEqual(terms[0], expected) {
			return false
		}
		terms = terms[1:]
	}
	return len(terms) == 0
}

// DaemonPlacement 还原业务模板，返回已实际写入的节点名单，供选点、停用和业务编辑使用。
func DaemonPlacement(ds *appsv1.DaemonSet) (corev1.PodTemplateSpec, []string, error) {
	base := ds.Spec.Template.DeepCopy()
	raw := ds.Annotations[DaemonAdmissionKey]
	if raw == "" {
		return *base, nil, nil
	}
	var saved daemonAdmission
	if err := json.Unmarshal([]byte(raw), &saved); err != nil {
		return corev1.PodTemplateSpec{}, nil, fmt.Errorf("DaemonSet %s 的准入快照无效: %w", ds.Name, err)
	}
	// 编辑直接替换了必需条件时，保留新业务条件，避免用旧快照覆盖它。
	if saved.matches(daemonRequired(&base.Spec)) {
		setDaemonRequired(&base.Spec, saved.Original)
	}
	return *base, saved.Nodes, nil
}

func SetDaemonAdmission(ds *appsv1.DaemonSet, nodes []string) error {
	base, _, err := DaemonPlacement(ds)
	if err != nil {
		return err
	}
	// 稳定排序避免仅因 Pod 出现顺序不同就更新模板。
	ordered := slices.Clone(nodes)
	slices.Sort(ordered)
	saved := daemonAdmission{Original: daemonRequired(&base.Spec), Nodes: slices.Compact(ordered)}
	raw, err := json.Marshal(saved)
	if err != nil {
		return err
	}
	if ds.Annotations == nil {
		ds.Annotations = map[string]string{}
	}
	ds.Annotations[DaemonAdmissionKey] = string(raw)
	setDaemonRequired(&base.Spec, &corev1.NodeSelector{NodeSelectorTerms: slices.Collect(saved.terms)})
	ds.Spec.Template = base
	return nil
}

// 仅名额变化也会产生新模板版本。已有 Pod 不需要为此滚动重建，业务模板更新时恢复原策略。
func RestoreDaemonRollout(ds *appsv1.DaemonSet) error {
	if raw := ds.Annotations[daemonRolloutKey]; raw != "" {
		if ds.Spec.UpdateStrategy.Type == appsv1.OnDeleteDaemonSetStrategyType {
			if err := json.Unmarshal([]byte(raw), &ds.Spec.UpdateStrategy); err != nil {
				return err
			}
		}
		delete(ds.Annotations, daemonRolloutKey)
	}
	return nil
}

func syncDaemon(ctx context.Context, c client.Client, reader client.Reader, ds *appsv1.DaemonSet, limited bool, nodes []string) error {
	if limited && ds.Annotations[addon.ResumeAnnotation] != "" {
		// 停用时亲和性由安装控制器保存和恢复。
		return nil
	}
	next := ds.DeepCopy()
	if limited {
		if err := SetDaemonAdmission(next, nodes); err != nil {
			return err
		}
		if apiequality.Semantic.DeepEqual(ds.Spec.Template, next.Spec.Template) && ds.Annotations[DaemonAdmissionKey] == next.Annotations[DaemonAdmissionKey] {
			return nil
		}
		// Pod informer 可能晚于 DaemonSet 状态。仅当需要改变节点集合时回源核对，
		// 避免把有存活 Pod 的节点排除在外，触发控制器主动删除。
		if reader != nil && !DaemonWaiting(ds) {
			options := []client.ListOption{client.InNamespace(ds.Namespace)}
			if ds.Spec.Selector != nil {
				selector, err := metav1.LabelSelectorAsSelector(ds.Spec.Selector)
				if err != nil {
					return err
				}
				options = append(options, client.MatchingLabelsSelector{Selector: selector})
			}
			pods := &corev1.PodList{}
			if err := reader.List(ctx, pods, options...); err != nil {
				return err
			}
			for i := range pods.Items {
				pod := &pods.Items[i]
				if metav1.IsControlledBy(pod, ds) && PodOccupiesSlot(pod) && !slices.Contains(nodes, DaemonPodNode(pod)) {
					return nil
				}
			}
		}
		if ds.Status.CurrentNumberScheduled > 0 && ds.Spec.UpdateStrategy.Type == appsv1.RollingUpdateDaemonSetStrategyType &&
			ds.Status.UpdatedNumberScheduled == ds.Status.CurrentNumberScheduled {
			raw, err := json.Marshal(ds.Spec.UpdateStrategy)
			if err != nil {
				return err
			}
			if next.Annotations == nil {
				next.Annotations = map[string]string{}
			}
			next.Annotations[daemonRolloutKey] = string(raw)
			next.Spec.UpdateStrategy = appsv1.DaemonSetUpdateStrategy{Type: appsv1.OnDeleteDaemonSetStrategyType}
		}
	} else {
		base, _, err := DaemonPlacement(ds)
		if err != nil {
			return err
		}
		next.Spec.Template = base
		delete(next.Annotations, DaemonAdmissionKey)
		if err := RestoreDaemonRollout(next); err != nil {
			return err
		}
	}
	if apiequality.Semantic.DeepEqual(ds.Spec, next.Spec) && apiequality.Semantic.DeepEqual(ds.Annotations, next.Annotations) {
		return nil
	}
	return client.IgnoreNotFound(c.Patch(ctx, next, client.MergeFromWithOptions(ds, client.MergeFromWithOptimisticLock{})))
}
