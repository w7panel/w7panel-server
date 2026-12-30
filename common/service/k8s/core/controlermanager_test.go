package core

import (
	"context"
	"errors"
	"strings"
	"testing"

	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
)

func TestChildControllerCRDsReady(t *testing.T) {
	ready := func(name string) *apiextensionsv1.CustomResourceDefinition {
		crd := &apiextensionsv1.CustomResourceDefinition{
			Status: apiextensionsv1.CustomResourceDefinitionStatus{Conditions: []apiextensionsv1.CustomResourceDefinitionCondition{{Type: apiextensionsv1.Established, Status: apiextensionsv1.ConditionTrue}}},
		}
		if name == "appgroups.w7panel.com" {
			crd.Annotations = map[string]string{"w7panel.com/legacy-crd-migration-complete": "true"}
		}
		return crd
	}
	tests := []struct {
		name, incomplete, want string
		missing                bool
	}{
		{name: "ready"},
		{name: "migration pending", incomplete: "appgroups.w7panel.com", want: "迁移完成"},
		{name: "permission not established", incomplete: "permissions.w7panel.com", want: "Established"},
		{name: "missing user CRD", incomplete: "users.w7panel.com", missing: true, want: "users.w7panel.com"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := childControllerCRDsReady(context.Background(), func(_ context.Context, name string) (*apiextensionsv1.CustomResourceDefinition, error) {
				if name == tt.incomplete && tt.missing {
					return nil, errors.New("not found")
				}
				crd := ready(name)
				if name == tt.incomplete {
					if name == "appgroups.w7panel.com" {
						delete(crd.Annotations, "w7panel.com/legacy-crd-migration-complete")
					} else {
						crd.Status.Conditions = nil
					}
				}
				return crd, nil
			})
			if tt.want == "" && err != nil || tt.want != "" && (err == nil || !strings.Contains(err.Error(), tt.want)) {
				t.Fatalf("childControllerCRDsReady() error = %v, want substring %q", err, tt.want)
			}
		})
	}
}
