package appgroup

import (
	"reflect"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/w7panel/w7panel/common/service/k8s"
	appv1 "github.com/w7panel/w7panel/k8s/pkg/apis/appgroup/v1alpha1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestSyncAppGroupLabels(t *testing.T) {
	tests := []struct {
		name       string
		group      *appv1.AppGroup
		wantChange bool
		wantLabel  string
	}{
		{
			name:      "leaves spec-only type to migration",
			group:     &appv1.AppGroup{Spec: appv1.AppGroupSpec{Addon: &appv1.AddonInfo{Type: "docker"}}},
			wantLabel: "",
		},
		{
			name: "uses addon type label before older metadata",
			group: &appv1.AppGroup{
				ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{appv1.AddonTypeLabel: "helm", "w7panel.com/manifest-type": "tradition"}},
				Spec:       appv1.AppGroupSpec{Addon: &appv1.AddonInfo{Type: "docker"}},
			},
			wantLabel: "helm",
		},
		{
			name:      "leaves historical annotation to migration",
			group:     &appv1.AppGroup{ObjectMeta: metav1.ObjectMeta{Annotations: map[string]string{"w7.cc/manifest-type": "tradition"}}},
			wantLabel: "",
		},
		{
			name: "does not resolve conflicting legacy keys during reconciliation",
			group: &appv1.AppGroup{ObjectMeta: metav1.ObjectMeta{
				Annotations: map[string]string{"w7.cc/manifest-type": "system-image"},
				Labels:      map[string]string{"w7.cc/manifest-type": "tradition"},
			}},
			wantLabel: "",
		},
		{
			name: "keeps manifest initialized label without annotation",
			group: &appv1.AppGroup{ObjectMeta: metav1.ObjectMeta{
				Labels: map[string]string{appv1.AddonTypeLabel: "system-image"},
			}},
			wantLabel: "system-image",
		},
		{
			name: "does nothing when synchronized",
			group: &appv1.AppGroup{ObjectMeta: metav1.ObjectMeta{
				Annotations: map[string]string{"w7.cc/manifest-type": "tradition"},
				Labels:      map[string]string{appv1.AddonTypeLabel: "tradition"},
			}},
			wantLabel: "tradition",
		},
		{
			name: "ignores empty annotation",
			group: &appv1.AppGroup{ObjectMeta: metav1.ObjectMeta{
				Annotations: map[string]string{"w7.cc/manifest-type": " "},
			}},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.group.Labels == nil {
				tt.group.Labels = map[string]string{}
			}
			tt.group.Labels[appv1.ResourceTypeLabel] = "apps"
			needed, err := NeedsSyncAppGroupLabels(tt.group)
			require.NoError(t, err)
			assert.Equal(t, tt.wantChange, needed)
			changed, err := SyncAppGroupLabels(tt.group)
			require.NoError(t, err)
			assert.Equal(t, tt.wantChange, changed)
			assert.Equal(t, tt.wantLabel, tt.group.Labels[appv1.AddonTypeLabel])
			assert.Equal(t, tt.wantLabel, ApplicationType(tt.group))
		})
	}
}

func TestNeedsSyncAppGroupLabelsDoesNotMutate(t *testing.T) {
	group := &appv1.AppGroup{ObjectMeta: metav1.ObjectMeta{
		Annotations: map[string]string{"w7.cc/manifest-type": "tradition"},
	}}

	changed, err := NeedsSyncAppGroupLabels(group)
	require.NoError(t, err)
	require.True(t, changed)
	assert.Nil(t, group.Labels)
}

func TestAppGroupResourceLabels(t *testing.T) {
	group := &appv1.AppGroup{}
	group.Spec.Manager = &appv1.ApplicationManager{AppGroup: "market", AddonURL: "https://example.test/market"}
	if changed, err := SyncAppGroupLabels(group); err != nil || !changed {
		t.Fatalf("initial labels: changed=%v err=%v", changed, err)
	}
	if group.Labels[appv1.ResourceTypeLabel] != "apps" || group.Labels[appv1.ManagerLabel] != "market" {
		t.Fatalf("labels = %v", group.Labels)
	}
	group.Labels[appv1.ResourceTypeLabel] = "batch"
	group.Spec.Manager = nil
	if _, err := SyncAppGroupLabels(group); err != nil || group.Labels[appv1.ResourceTypeLabel] != "batch" || group.Labels[appv1.ManagerLabel] != "" {
		t.Fatalf("batch labels = %v, err = %v", group.Labels, err)
	}
}

func TestNamesakeStatusItemOrder(t *testing.T) {
	group := NewAppGroupWrapper(&appv1.AppGroup{ObjectMeta: metav1.ObjectMeta{Name: "main"}}, true)
	item := func(name, title string) appv1.AppGroupItemStatus {
		return appv1.AppGroupItemStatus{Kind: "Deployment", ApiVersion: "apps/v1", Name: name, Title: title}
	}
	check := func(want []string) {
		t.Helper()
		var got []string
		for _, entry := range group.Status.Runtime.Items {
			got = append(got, entry.Name)
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("order = %v, want %v", got, want)
		}
	}
	group.SyncStatusItem(item("child-b", "b"))
	group.SyncStatusItem(item("child-a", "a"))
	group.SyncStatusItem(item("main", "main"))
	if group.Spec.Info.Title != "" {
		t.Fatal("workload status must not replace a cleared application title")
	}
	check([]string{"main", "child-b", "child-a"})
	group.SyncStatusItem(item("child-b", "updated"))
	check([]string{"main", "child-b", "child-a"})
	if group.Status.Runtime.Items[1].Title != "updated" {
		t.Fatal("status update lost")
	}
	// Updating a previously unsorted AppGroup must backfill the order.
	group.Status.Runtime.Items = []appv1.AppGroupItemStatus{item("child-b", "b"), item("main", "main"), item("child-a", "a")}
	group.changed = false
	group.SyncStatusItem(item("child-a", "a"))
	check([]string{"main", "child-b", "child-a"})
	if !group.IsChange() {
		t.Fatal("order repair must be persisted")
	}
	group.changed = false
	group.SyncStatusItem(item("child-a", "a"))
	if group.IsChange() {
		t.Fatal("stable order should not trigger another write")
	}
	group.RemoveSyncedStatusItem(item("main", "main"))
	check([]string{"child-b", "child-a"})
	group.SyncStatusItem(item("main", "main"))
	check([]string{"main", "child-b", "child-a"})
	parent := NewAppGroupWrapper(&appv1.AppGroup{ObjectMeta: metav1.ObjectMeta{Name: "parent"}}, true)
	parent.SyncStatusItem(item("other", "other"))
	group.SetParent(parent)
	group.SyncStatusItem(item("parent", "parent"))
	if parent.Status.Runtime.Items[0].Name != "parent" || group.Status.Runtime.Items[0].Name != "main" {
		t.Fatal("parent and child must use their own group names")
	}
}

func disabledFixDeployItem(t *testing.T) {

	sdk := k8s.NewK8sClient().Sdk
	groupApi, err := NewAppGroupApi(sdk)
	if err != nil {
		t.Error(err)
	}
	group, err := groupApi.GetAppGroup("default", "noco-base-dksyfldn")
	if err != nil {
		t.Error(err)
	}
	group.ComputeStatus()
	// job, err := sdk.ClientSet.BatchV1().Jobs("default").Get(sdk.Ctx, "noco-base-sfpcwsli-build-install-xspca", metav1.GetOptions{})
	// if err != nil {
	// 	t.Error(err)
	// }

}
