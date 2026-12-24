package install

import (
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/w7panel/w7panel/common/service/k8s/appgroup"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
)

func TestDaemonPauseRestoresOnlyBusinessAffinity(t *testing.T) {
	for name, nodes := range map[string][]string{"waiting": nil, "partial": {"a"}} {
		t.Run(name, func(t *testing.T) {
			ds := &appsv1.DaemonSet{}
			ds.Kind, ds.APIVersion = "DaemonSet", "apps/v1"
			ds.Spec.Template.Spec.Affinity = &corev1.Affinity{
				PodAntiAffinity: &corev1.PodAntiAffinity{},
				NodeAffinity: &corev1.NodeAffinity{
					RequiredDuringSchedulingIgnoredDuringExecution: &corev1.NodeSelector{
						NodeSelectorTerms: []corev1.NodeSelectorTerm{{MatchExpressions: []corev1.NodeSelectorRequirement{
							{Key: "pool", Operator: corev1.NodeSelectorOpIn, Values: []string{"worker"}},
						}}},
					},
				},
			}
			before := ds.Spec.Template.Spec.Affinity.DeepCopy()
			require.NoError(t, appgroup.SetDaemonAdmission(ds, nodes))
			raw, err := runtime.DefaultUnstructuredConverter.ToUnstructured(ds)
			require.NoError(t, err)
			obj := &unstructured.Unstructured{Object: raw}
			require.NoError(t, setWorkloadEnabled(obj, false))
			require.NotContains(t, obj.GetAnnotations(), appgroup.DaemonAdmissionKey)
			require.NoError(t, setWorkloadEnabled(obj, false))
			require.NoError(t, setWorkloadEnabled(obj, true))
			restored := &appsv1.DaemonSet{}
			require.NoError(t, runtime.DefaultUnstructuredConverter.FromUnstructured(obj.Object, restored))
			require.Equal(t, before, restored.Spec.Template.Spec.Affinity)
			require.NotContains(t, restored.Annotations, appgroup.DaemonAdmissionKey)
		})
	}
}
