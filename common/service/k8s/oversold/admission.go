package oversold

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"math"
	"net/http"
	"slices"

	admission "k8s.io/api/admission/v1"
	core "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/webhook"
)

const (
	ratioKey  = "oversold.w7panel.w7.com/ratio"
	stateKey  = "oversold.w7panel.w7.com/applied"
	statePath = "/metadata/annotations/oversold.w7panel.w7.com~1applied"
)

type ratio struct {
	CPU    int `json:"cpu"`
	Memory int `json:"memory"`
}

type resources struct {
	Allocatable core.ResourceList `json:"allocatable"`
}

type applied struct {
	Ratio ratio     `json:"ratio"`
	Raw   resources `json:"raw"`
	Value resources `json:"value"`
}

type operation struct {
	Op    string `json:"op"`
	Path  string `json:"path"`
	Value any    `json:"value,omitempty"`
}

func Start(ctx context.Context) error {
	server := webhook.NewServer(webhook.Options{Port: 9443, CertDir: "/etc/w7panel/oversold/tls"})
	server.Register("/mutate-oversold", http.HandlerFunc(admit))
	server.Register("/readyz", http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		writer.WriteHeader(http.StatusOK)
	}))
	return server.Start(ctx)
}

func admit(writer http.ResponseWriter, request *http.Request) {
	var review admission.AdmissionReview
	if err := json.NewDecoder(http.MaxBytesReader(writer, request.Body, 4<<20)).Decode(&review); err != nil || review.Request == nil {
		http.Error(writer, "invalid AdmissionReview", http.StatusBadRequest)
		return
	}
	response := &admission.AdmissionResponse{UID: review.Request.UID, Allowed: true}
	patch, err := nodePatch(review.Request)
	if err != nil {
		log.Printf("node %q oversold skipped: %v", review.Request.Name, err)
	} else if len(patch) != 0 {
		patchType := admission.PatchTypeJSONPatch
		response.PatchType = &patchType
		response.Patch, err = json.Marshal(patch)
		if err != nil {
			http.Error(writer, "cannot encode patch", http.StatusInternalServerError)
			return
		}
	}
	writer.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(writer).Encode(admission.AdmissionReview{
		TypeMeta: metav1.TypeMeta{APIVersion: "admission.k8s.io/v1", Kind: "AdmissionReview"}, Response: response,
	})
}

func nodePatch(request *admission.AdmissionRequest) ([]operation, error) {
	if request.Operation != admission.Update || request.Resource != (metav1.GroupVersionResource{Version: "v1", Resource: "nodes"}) ||
		request.SubResource != "status" || request.Name == "" || request.UserInfo.Username != "system:node:"+request.Name ||
		!slices.Contains(request.UserInfo.Groups, "system:nodes") {
		return nil, nil
	}
	var old, next core.Node
	if err := json.Unmarshal(request.OldObject.Raw, &old); err != nil {
		return nil, err
	}
	if err := json.Unmarshal(request.Object.Raw, &next); err != nil {
		return nil, err
	}
	if old.Name != request.Name || next.Name != request.Name || old.UID != next.UID {
		return nil, fmt.Errorf("node identity mismatch")
	}
	wanted := ratio{CPU: 100, Memory: 100}
	var previous applied
	if encoded := old.Annotations[stateKey]; encoded != "" {
		if err := json.Unmarshal([]byte(encoded), &previous); err != nil {
			return nil, fmt.Errorf("invalid applied state: %w", err)
		}
	}
	if encoded := old.Annotations[ratioKey]; encoded != "" {
		if err := json.Unmarshal([]byte(encoded), &wanted); err != nil {
			return nil, fmt.Errorf("invalid ratio: %w", err)
		}
	}
	if wanted.CPU < 100 || wanted.CPU > 200 || wanted.Memory < 100 || wanted.Memory > 200 {
		return nil, fmt.Errorf("CPU and memory ratios must be within 100–200")
	}
	restore := wanted == (ratio{CPU: 100, Memory: 100})
	if restore && old.Annotations[stateKey] == "" {
		return nil, nil
	}

	current := applied{
		Ratio: wanted,
		Raw:   resources{Allocatable: core.ResourceList{}},
		Value: resources{Allocatable: core.ResourceList{}},
	}
	var patch []operation
	for index, name := range []core.ResourceName{core.ResourceCPU, core.ResourceMemory} {
		percent := [2]int{wanted.CPU, wanted.Memory}[index]
		incoming, exists := next.Status.Allocatable[name]
		if !exists {
			return nil, fmt.Errorf("node status missing allocatable.%s", name)
		}
		raw := incoming
		if last, exists := previous.Value.Allocatable[name]; exists && last.Equal(incoming) && last.Equal(old.Status.Allocatable[name]) {
			raw, exists = previous.Raw.Allocatable[name]
			if !exists {
				return nil, fmt.Errorf("invalid applied baseline for allocatable.%s", name)
			}
		}
		scaled, err := scale(raw, percent, name)
		if err != nil {
			return nil, err
		}
		current.Raw.Allocatable[name], current.Value.Allocatable[name] = raw, scaled
		if !incoming.Equal(scaled) {
			patch = append(patch, operation{"replace", "/status/allocatable/" + string(name), scaled.String()})
		}
	}
	if restore {
		if _, exists := next.Annotations[stateKey]; exists {
			patch = append(patch, operation{Op: "remove", Path: statePath})
		}
		return patch, nil
	}
	encoded, err := json.Marshal(current)
	if err != nil {
		return nil, err
	}
	if next.Annotations[stateKey] != string(encoded) {
		if next.Annotations == nil {
			patch = append(patch, operation{"add", "/metadata/annotations", map[string]string{stateKey: string(encoded)}})
		} else {
			patch = append(patch, operation{"add", statePath, string(encoded)})
		}
	}
	return patch, nil
}

func scale(raw resource.Quantity, percent int, name core.ResourceName) (resource.Quantity, error) {
	if percent == 100 && raw.Sign() >= 0 {
		return raw, nil
	}
	limit := resource.NewQuantity(math.MaxInt64/200, resource.DecimalSI)
	if name == core.ResourceCPU {
		limit = resource.NewMilliQuantity(math.MaxInt64/200, resource.DecimalSI)
	}
	if raw.Sign() < 0 || raw.Cmp(*limit) > 0 {
		return resource.Quantity{}, fmt.Errorf("node %s quantity outside scaling range", name)
	}
	if name == core.ResourceCPU {
		return *resource.NewMilliQuantity(raw.MilliValue()*int64(percent)/100, resource.DecimalSI), nil
	}
	return *resource.NewQuantity(raw.Value()*int64(percent)/100, raw.Format), nil
}
