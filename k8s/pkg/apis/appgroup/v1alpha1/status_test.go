package v1alpha1

import (
	"encoding/json"
	"reflect"
	"testing"
)

func TestComputeStatusDeploymentZeroReplicas(t *testing.T) {
	tests := []struct {
		name        string
		items       []AppGroupItemStatus
		zero, ready bool
	}{
		{"paused deployment with ingress", []AppGroupItemStatus{{Kind: "Deployment", Ready: true, IsZeroReplicas: true}, {Kind: "Ingress", Ready: true}}, true, true},
		{"all deployments paused", []AppGroupItemStatus{{Kind: "Deployment", IsZeroReplicas: true}, {Kind: "Deployment", IsZeroReplicas: true}, {Kind: "Ingress", Ready: true}}, true, true},
		{"one deployment running", []AppGroupItemStatus{{Kind: "Deployment", IsZeroReplicas: true}, {Kind: "Deployment", Ready: true}}, false, true},
		{"deployment not ready", []AppGroupItemStatus{{Kind: "Deployment"}, {Kind: "Ingress", Ready: true}}, false, false},
		{"only ingress", []AppGroupItemStatus{{Kind: "Ingress", Ready: true}}, false, true},
		{"other workloads only", []AppGroupItemStatus{{Kind: "StatefulSet", IsZeroReplicas: true}, {Kind: "DaemonSet", IsZeroReplicas: true}}, false, true},
		{"paused deployment with running statefulset", []AppGroupItemStatus{{Kind: "Deployment", IsZeroReplicas: true}, {Kind: "StatefulSet", Ready: true}}, true, true},
		{"empty clears pause", nil, false, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			g := AppGroup{Status: AppGroupStatus{
				Install: InstallStatus{Phase: StatusDeployed},
				Runtime: RuntimeStatus{Items: tt.items, IsZeroReplicas: true},
			}}
			g.ComputeStatus()
			if g.Status.Runtime.IsZeroReplicas != tt.zero || g.Status.Runtime.Ready != tt.ready {
				t.Fatalf("got zero=%v ready=%v; want zero=%v ready=%v", g.Status.Runtime.IsZeroReplicas, g.Status.Runtime.Ready, tt.zero, tt.ready)
			}
		})
	}
}

func TestDeploymentVersionOnlyAdvancesOnSuccess(t *testing.T) {
	g := AppGroup{Spec: AppGroupSpec{Install: &InstallSpec{Version: "2"}}, Status: AppGroupStatus{Install: InstallStatus{Job: &InstallJobRef{Name: "test", Namespace: "default"}}}}
	for _, state := range []string{StatusDeploying, StatusFailed, StatusUnknown, StatusDeployed} {
		g.SetInstallPhase(state)
		g.ComputeStatus()
		want := ""
		if state == StatusDeployed {
			want = "2"
		}
		if g.Status.Install.Version != want || g.Spec.Install.Version != "2" {
			t.Fatal(state, g.Status)
		}
	}
	g.Spec.Install.Version = "3"
	g.ComputeStatus()
	if g.Status.Install.Version != "2" {
		t.Fatal("editing desired version must not promote the previous deployment")
	}
	g.Status.Install.Phase = StatusDeploying
	g.SetInstallPhase(StatusFailed)
	g.ComputeStatus()
	if g.Status.Install.Version != "2" || g.Spec.Install.Version != "3" {
		t.Fatal(g.Status)
	}
}

func TestAppGroupStatusLayout(t *testing.T) {
	group := AppGroup{
		Spec: AppGroupSpec{Install: &InstallSpec{Version: "2"}},
		Status: AppGroupStatus{
			Install:    InstallStatus{Version: "1", Phase: StatusFailed, Job: &InstallJobRef{Name: "test", Namespace: "default"}},
			Runtime:    RuntimeStatus{Items: []AppGroupItemStatus{{Kind: "Deployment", Namespace: "tenant", Ready: true}}},
			Scheduling: &SchedulingStatus{Phase: "Pending"},
		},
	}
	group.ComputeStatus()
	if group.Status.Install.Phase != StatusFailed || group.Status.Install.Version != "1" ||
		!group.Status.Runtime.Ready || group.Status.Scheduling.Phase != "Pending" || group.Status.Scheduling.Ready {
		t.Fatalf("independent status sections lost: %+v", group.Status)
	}
	data, err := json.Marshal(group.Status)
	if err != nil {
		t.Fatal(err)
	}
	var sections map[string]json.RawMessage
	if err := json.Unmarshal(data, &sections); err != nil || len(sections) != 3 ||
		sections["install"] == nil || sections["runtime"] == nil || sections["scheduling"] == nil {
		t.Fatalf("unexpected status layout: %s (%v)", data, err)
	}
	var restored AppGroupStatus
	if err := json.Unmarshal(data, &restored); err != nil || !reflect.DeepEqual(restored, group.Status) {
		t.Fatalf("status did not round-trip: %s (%v)", data, err)
	}
}
