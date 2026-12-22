package oversold

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"maps"
	"math/big"
	"net/http"
	"slices"
	"strings"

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

type ratio map[core.ResourceName]int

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
	Register(server)
	server.Register("/readyz", http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		writer.WriteHeader(http.StatusOK)
	}))
	return server.Start(ctx)
}

func Register(server webhook.Server) {
	server.Register("/mutate-oversold", http.HandlerFunc(admit))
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
	wanted := ratio{}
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
	for name, percent := range wanted {
		if percent < 100 || percent > 200 {
			return nil, fmt.Errorf("ratio for %s must be within 100–200", name)
		}
	}

	current := applied{
		Ratio: ratio{},
		Raw:   resources{Allocatable: core.ResourceList{}},
		Value: resources{Allocatable: core.ResourceList{}},
	}
	var patch []operation
	for _, name := range slices.Sorted(maps.Keys(next.Status.Allocatable)) {
		percent := wanted[name]
		if percent == 0 {
			percent = 100
		}
		last, tracked := previous.Value.Allocatable[name]
		if percent == 100 && !tracked {
			continue
		}
		incoming := next.Status.Allocatable[name]
		raw := incoming
		if tracked && last.Equal(incoming) && last.Equal(old.Status.Allocatable[name]) {
			var exists bool
			raw, exists = previous.Raw.Allocatable[name]
			if !exists {
				return nil, fmt.Errorf("invalid applied baseline for allocatable.%s", name)
			}
		}
		scaled, err := scale(raw, percent, name)
		if err != nil {
			return nil, err
		}
		if percent > 100 {
			current.Ratio[name] = percent
			current.Raw.Allocatable[name], current.Value.Allocatable[name] = raw, scaled
		}
		if !incoming.Equal(scaled) {
			escaped := strings.NewReplacer("~", "~0", "/", "~1").Replace(string(name))
			patch = append(patch, operation{"replace", "/status/allocatable/" + escaped, scaled.String()})
		}
	}
	if len(current.Ratio) == 0 {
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
	if raw.Sign() < 0 {
		return resource.Quantity{}, fmt.Errorf("node %s quantity outside scaling range", name)
	}
	value, ok := new(big.Rat).SetString(raw.AsDec().String())
	if !ok {
		return resource.Quantity{}, fmt.Errorf("invalid %s quantity", name)
	}
	unit := big.NewRat(1, 1)
	if name == core.ResourceCPU {
		unit.SetFrac64(1, 1000)
	} else if strings.HasPrefix(string(name), core.ResourceHugePagesPrefix) {
		page, err := resource.ParseQuantity(strings.TrimPrefix(string(name), core.ResourceHugePagesPrefix))
		if err != nil || page.Sign() <= 0 {
			return resource.Quantity{}, fmt.Errorf("invalid page size for %s", name)
		}
		if _, ok := unit.SetString(page.AsDec().String()); !ok || !unit.IsInt() {
			return resource.Quantity{}, fmt.Errorf("invalid page size for %s", name)
		}
	}
	value.Mul(value, big.NewRat(int64(percent), 100)).Quo(value, unit)
	whole := new(big.Int).Quo(value.Num(), value.Denom())
	if name != core.ResourceCPU {
		whole.Mul(whole, unit.Num())
	}
	if !whole.IsInt64() {
		return resource.Quantity{}, fmt.Errorf("node %s quantity outside scaling range", name)
	}
	if name == core.ResourceCPU {
		return *resource.NewMilliQuantity(whole.Int64(), resource.DecimalSI), nil
	}
	return *resource.NewQuantity(whole.Int64(), raw.Format), nil
}
