package jobgroup

import (
	"testing"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestJobPodSetsAfterCRDPrunesTemplateMetadata(t *testing.T) {
	job := &batchv1.Job{Spec: batchv1.JobSpec{Template: corev1.PodTemplateSpec{
		ObjectMeta: metav1.ObjectMeta{Annotations: map[string]string{"kubernetes.io/ingress-bandwidth": "1M"}},
		Spec: corev1.PodSpec{Containers: []corev1.Container{{Resources: corev1.ResourceRequirements{
			Limits: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("60m")},
		}}}},
	}}}
	expected := jobPodSets(job)
	persisted := jobPodSets(job)
	persisted[0].Template.ObjectMeta = metav1.ObjectMeta{}
	if !samePodSets(persisted, expected) {
		t.Fatal("CRD-pruned template metadata caused repeated Workload updates")
	}
	amount, err := demand(expected)
	if err != nil {
		t.Fatal(err)
	}
	bandwidth := amount["ingress-bandwidth"]
	if bandwidth.Cmp(resource.MustParse("1M")) != 0 {
		t.Fatal("Job annotation must still contribute to resource demand")
	}
	persisted[0].Replicas = 2
	if samePodSets(persisted, expected) {
		t.Fatal("replica changes must update the Workload")
	}
}
