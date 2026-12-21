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

func TestDynamicAllocatable(t *testing.T) {
	node := core.Node{
		ObjectMeta: metav1.ObjectMeta{Name: "worker", UID: "1", Annotations: map[string]string{ratioKey: `{"example.com/gpu":150,"example.com/missing":200}`}},
		Status:     core.NodeStatus{Allocatable: core.ResourceList{"example.com/gpu": resource.MustParse("3")}},
	}
	request := admission.AdmissionRequest{
		Operation: admission.Update, SubResource: "status", Name: "worker",
		Resource: metav1.GroupVersionResource{Version: "v1", Resource: "nodes"},
		UserInfo: auth.UserInfo{Username: "system:node:worker", Groups: []string{"system:nodes"}},
	}
	check := func(old, next *core.Node) []operation {
		t.Helper()
		oldData, err := json.Marshal(old)
		if err != nil {
			t.Fatal(err)
		}
		nextData, err := json.Marshal(next)
		if err != nil {
			t.Fatal(err)
		}
		request.OldObject, request.Object = runtime.RawExtension{Raw: oldData}, runtime.RawExtension{Raw: nextData}
		patch, err := nodePatch(&request)
		if err != nil {
			t.Fatal(err)
		}
		return patch
	}
	patch := check(&node, &node)
	const gpuPath = "/status/allocatable/example.com~1gpu"
	if len(patch) != 2 || patch[0].Path != gpuPath || patch[0].Value != "4" || patch[1].Path != statePath {
		t.Fatalf("unexpected initial patch %+v", patch)
	}
	appliedNode := node.DeepCopy()
	appliedNode.Annotations[stateKey] = patch[1].Value.(string)
	appliedNode.Status.Allocatable["example.com/gpu"] = resource.MustParse("4")
	if patch := check(appliedNode, appliedNode); len(patch) != 0 {
		t.Fatalf("device compounded: %+v", patch)
	}
	absent := appliedNode.DeepCopy()
	delete(absent.Status.Allocatable, "example.com/gpu")
	if patch := check(appliedNode, absent); len(patch) != 1 || patch[0].Op != "remove" || patch[0].Path != statePath {
		t.Fatalf("missing device retained applied state: %+v", patch)
	}
	delete(absent.Annotations, stateKey)
	if patch := check(absent, &node); len(patch) != 2 || patch[0].Path != gpuPath || patch[0].Value != "4" {
		t.Fatalf("returning device lost ratio: %+v", patch)
	}
	delete(appliedNode.Annotations, ratioKey)
	if patch := check(appliedNode, appliedNode); len(patch) != 2 || patch[0].Path != gpuPath || patch[0].Value != "3" || patch[1].Op != "remove" {
		t.Fatalf("device did not restore original: %+v", patch)
	}
}

func TestScaleAllocatable(t *testing.T) {
	for _, testcase := range []struct {
		name        core.ResourceName
		input, want string
	}{
		{core.ResourceCPU, "751m", "1126m"},
		{core.ResourcePods, "111", "166"},
		{core.ResourceEphemeralStorage, "10Gi", "15Gi"},
		{"example.com/gpu", "0", "0"},
		{"hugepages-2Mi", "6Mi", "8Mi"},
		{"hugepages-1Gi", "2Gi", "3Gi"},
	} {
		got, err := scale(resource.MustParse(testcase.input), 150, testcase.name)
		if err != nil || !got.Equal(resource.MustParse(testcase.want)) {
			t.Errorf("%s: scale %s: got %s, %v; want %s", testcase.name, testcase.input, got.String(), err, testcase.want)
		}
	}
	if _, err := scale(resource.MustParse("9223372036854775807"), 200, core.ResourceMemory); err == nil {
		t.Fatal("scaling overflow must not generate a patch")
	}
}
