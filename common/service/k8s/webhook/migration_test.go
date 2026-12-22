package webhook

import (
	"context"
	"testing"

	authv1 "k8s.io/api/authentication/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"
)

func TestTaskMigrationAdmissionIsLimitedToUpgradePod(t *testing.T) {
	ctx := t.Context()
	state := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: migrationState, Namespace: "kube-system"}, Data: map[string]string{"phase": "tasks", "owner": "upgrade", "user": "panel"}}
	c := fake.NewSimpleClientset(state)
	handler := MigrationAdmission(c, admission.HandlerFunc(func(_ context.Context, req admission.Request) admission.Response {
		if req.Resource.Group == "w7panel.com" && req.Resource.Resource == "appgroups" && req.Operation == "CREATE" {
			return admission.Allowed("normal AppGroup admission")
		}
		return admission.Denied("normal admission")
	}))
	req := admission.Request{}
	req.Resource = metav1.GroupVersionResource{Group: "batch", Resource: "jobs"}
	req.Operation = "UPDATE"
	req.UserInfo = authv1.UserInfo{Username: "panel", Extra: map[string]authv1.ExtraValue{"authentication.kubernetes.io/pod-uid": {"upgrade"}}}
	check := func(r admission.Request, allowed bool) {
		t.Helper()
		if handler.Handle(ctx, r).Allowed != allowed {
			t.Fatalf("unexpected admission for %s %s as %s", r.Operation, r.Resource.Resource, r.UserInfo.Username)
		}
	}
	check(req, true)
	req.Resource.Resource = "cronjobs"
	check(req, true)
	for _, change := range []func(*admission.Request){
		func(r *admission.Request) { r.UserInfo.Username = "other" },
		func(r *admission.Request) { r.UserInfo.Extra = nil },
		func(r *admission.Request) {
			r.UserInfo.Extra = map[string]authv1.ExtraValue{"authentication.kubernetes.io/pod-uid": {"another"}}
		},
		func(r *admission.Request) { r.Operation = "CREATE" },
		func(r *admission.Request) { r.SubResource = "status" },
		func(r *admission.Request) {
			r.Resource = metav1.GroupVersionResource{Group: "w7panel.com", Resource: "appgroups"}
		},
	} {
		other := req
		change(&other)
		check(other, false)
	}
	group := req
	group.Resource = metav1.GroupVersionResource{Group: "w7panel.com", Resource: "appgroups"}
	group.Operation = "CREATE"
	check(group, true)
	state.Data["phase"] = "complete"
	if _, err := c.CoreV1().ConfigMaps("kube-system").Update(ctx, state, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	check(req, false)
}
