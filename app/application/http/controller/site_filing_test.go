package controller

import (
	"testing"

	microappsettingv1alpha1 "github.com/w7panel/w7panel/k8s/pkg/apis/microappsetting/v1alpha1"
)

func TestMicroAppFilingKeepsNumberAndLocationSeparate(t *testing.T) {
	spec := microappsettingv1alpha1.FilingSettings{
		PublicSecurityNetworkFiling:       "皖公网安备34130202000406号",
		PublicSecurityNetworkFilingNumber: "34130202000406",
	}
	if !hasMicroAppFiling(spec) {
		t.Fatal("filing should be visible")
	}
	got := microAppFilingResponse(spec)
	if got["number"] != spec.PublicSecurityNetworkFilingNumber || got["location"] != spec.PublicSecurityNetworkFiling {
		t.Fatalf("filing response lost distinct values: %#v", got)
	}
}
