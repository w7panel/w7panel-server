package oversold

import (
	"encoding/json"
	"testing"

	admission "k8s.io/api/admission/v1"
	auth "k8s.io/api/authentication/v1"
	core "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
)

func TestNodePatch(t *testing.T) {
	base := &core.Node{
		ObjectMeta: metav1.ObjectMeta{Name: "worker", UID: "1", Annotations: map[string]string{ratioKey: `{"cpu":200,"memory":150}`}},
		Status: core.NodeStatus{
			Capacity:    core.ResourceList{core.ResourceCPU: resource.MustParse("1250m"), core.ResourceMemory: resource.MustParse("2Gi"), core.ResourcePods: resource.MustParse("110")},
			Allocatable: core.ResourceList{core.ResourceCPU: resource.MustParse("1"), core.ResourceMemory: resource.MustParse("1Gi")},
		},
	}
	check := func(old, next *core.Node, username string, want map[string]string, stateOp string) string {
		t.Helper()
		oldJSON, err := json.Marshal(old)
		if err != nil {
			t.Fatal(err)
		}
		newJSON, err := json.Marshal(next)
		if err != nil {
			t.Fatal(err)
		}
		patch, err := nodePatch(&admission.AdmissionRequest{
			Operation: admission.Update, SubResource: "status", Name: "worker",
			Resource:  metav1.GroupVersionResource{Version: "v1", Resource: "nodes"},
			UserInfo:  auth.UserInfo{Username: username, Groups: []string{"system:nodes"}},
			OldObject: runtime.RawExtension{Raw: oldJSON}, Object: runtime.RawExtension{Raw: newJSON},
		})
		if err != nil {
			t.Fatal(err)
		}
		var state string
		for _, op := range patch {
			if op.Path == statePath && stateOp != "" && op.Op == stateOp {
				state, _ = op.Value.(string)
				stateOp = ""
				continue
			}
			if value, ok := want[op.Path]; !ok || op.Op != "replace" || op.Value != value {
				t.Fatalf("unexpected patch: %+v", op)
			}
			delete(want, op.Path)
		}
		if len(want) > 0 || stateOp != "" {
			t.Fatalf("missing patches %v %q", want, stateOp)
		}
		return state
	}
	const node = "system:node:worker"
	wants := func() map[string]string {
		return map[string]string{"/status/allocatable/cpu": "2", "/status/allocatable/memory": "1536Mi"}
	}
	state := check(base, base, node, wants(), "add")
	installed := base.DeepCopy()
	installed.Annotations[stateKey] = state
	installed.Status.Allocatable[core.ResourceCPU] = resource.MustParse("2")
	installed.Status.Allocatable[core.ResourceMemory] = resource.MustParse("1536Mi")
	check(installed, installed, node, nil, "")
	check(installed, installed, "system:node:other", nil, "")
	legacy := installed.DeepCopy()
	legacy.Status.Capacity[core.ResourceCPU] = resource.MustParse("2500m")
	legacy.Status.Capacity[core.ResourceMemory] = resource.MustParse("3Gi")
	legacy.Annotations[stateKey] = `{"ratio":{"cpu":200,"memory":150},"raw":{"capacity":{"cpu":"1250m","memory":"2Gi"},"allocatable":{"cpu":"1","memory":"1Gi"}},"value":{"capacity":{"cpu":"2500m","memory":"3Gi"},"allocatable":{"cpu":"2","memory":"1536Mi"}}}`
	next := base.DeepCopy()
	next.Annotations[stateKey] = legacy.Annotations[stateKey]
	if migrated := check(legacy, next, node, wants(), "add"); migrated != state {
		t.Fatalf("unexpected migrated applied state: %s", migrated)
	}
	kubelet := base.DeepCopy()
	kubelet.Annotations[stateKey] = state
	check(installed, kubelet, node, wants(), "")
	check(kubelet, kubelet, node, wants(), "")
	unmanaged := base.DeepCopy()
	delete(unmanaged.Annotations, ratioKey)
	check(unmanaged, unmanaged, node, nil, "")
	installed.Annotations[ratioKey] = `{"cpu":100,"memory":100}`
	check(installed, installed, node, map[string]string{
		"/status/allocatable/cpu": "1", "/status/allocatable/memory": "1Gi",
	}, "remove")
}
