package gpu

import (
	"testing"

	"github.com/w7panel/w7panel/common/service/k8s"
	api "github.com/w7panel/w7panel/k8s/pkg/apis/appgroup/v1alpha1"
	fake "github.com/w7panel/w7panel/k8s/pkg/client/appgroup/clientset/versioned/fake"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestInstallGpuOperator(t *testing.T) {
	sdk := k8s.NewK8sClient().Sdk

	_, err := NewGpuManager(sdk, "", "")
	if err != nil {
		t.Errorf("NewGpuManager failed: %v", err)
	}
	// res := g.InstallGpuOperator()
}

func TestGpuResponse(t *testing.T) {
	sdk := k8s.NewK8sClient().Sdk

	g, err := NewGpuManager(sdk, "", "")
	if err != nil {
		t.Errorf("NewGpuManager failed: %v", err)
	}
	res := g.ToJsonStruct()
	t.Log(res)
}

func TestGpuEnabled(t *testing.T) {
	sdk := k8s.NewK8sClient().Sdk

	g, err := NewGpuManager(sdk, "", "")
	if err != nil {
		t.Errorf("NewGpuManager failed: %v", err)
	}
	res := g.GpuEnabled(true)
	t.Log(res)
}

func TestGpuOpInstall(t *testing.T) {
	sdk := k8s.NewK8sClient().Sdk

	g, err := NewGpuManager(sdk, "", "")
	if err != nil {
		t.Errorf("NewGpuManager failed: %v", err)
	}
	res := g.InstallGpuOperator(true, "")
	t.Log(res)
}

func TestHamiInstall(t *testing.T) {
	sdk := k8s.NewK8sClient().Sdk

	g, err := NewGpuManager(sdk, "", "")
	if err != nil {
		t.Errorf("NewGpuManager failed: %v", err)
	}
	res := g.InstallHami("")
	t.Log(res)
}

func TestGPUApplicationLookupUsesGroupKey(t *testing.T) {
	group := &api.AppGroup{ObjectMeta: metav1.ObjectMeta{Name: "queue", Labels: map[string]string{
		api.NamespaceLabel: "default", api.ResourceTypeLabel: "batch", api.IdentifieLabel: HAMI_IDENTIFIE,
	}}}
	g := &GpuManager{sdk: &k8s.Sdk{Ctx: t.Context()}, namespace: "default", appgroupClient: fake.NewSimpleClientset(group)}
	if found, err := g.GetAppGroup(group.Name); err != nil || found.Name != group.Name {
		t.Fatalf("batch lookup: %v", err)
	}
	if found, err := g.GetAppGroupByIndentifie(HAMI_IDENTIFIE); err != nil || found.Name != group.Name {
		t.Fatalf("GPU app lookup: %+v, %v", found, err)
	}
}
