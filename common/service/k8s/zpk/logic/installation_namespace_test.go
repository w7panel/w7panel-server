package logic

import (
	"strings"
	"testing"

	"github.com/w7panel/w7panel/common/service/k8s"
	"github.com/w7panel/w7panel/common/service/k8s/appgroup"
	"github.com/w7panel/w7panel/common/service/k8s/zpk/logic/types"
	"k8s.io/client-go/rest"
)

func TestInstallationJobUsesDefaultNamespace(t *testing.T) {
	t.Setenv("SERVICE_ACCOUNT_NAME", "panel-installer")
	sdk, err := k8s.NewForRestConfig(&rest.Config{Host: "http://127.0.0.1:1"}, "user-space")
	if err != nil {
		t.Fatal(err)
	}
	app := types.NewPackageApp(&types.ManifestPackage{Manifest: types.Manifest{Application: types.Application{Identifie: "site", Name: "site", Type: "helm"}}}, &types.InstallOption{Namespace: "user-space", ReleaseName: "site-one", InstallId: "attempt", Replicas: 1})
	installer := &Install{sdk: sdk, pk: types.Package{Root: app}}
	for _, kind := range []types.ShellType{types.ShellInstall, types.ShellUpgrade} {
		item, jobs, err := installer.createHelmPackageJob(kind)
		if err != nil {
			t.Fatal(err)
		}
		if jobs[0].Namespace != "default" || jobs[0].Spec.Template.Spec.ServiceAccountName != "panel-installer" || item.Namespace != "default" {
			t.Fatal("installer did not use default and panel service account")
		}
		if jobs[0].Labels[appgroup.InstallJobAppGroupNamespaceLabel] != "user-space" {
			t.Fatal("AppGroup target namespace label lost")
		}
		if jobs[0].Annotations["w7panel.com/group-name"] != "" || jobs[0].Spec.Template.Annotations["w7panel.com/group-name"] != "" {
			t.Fatal("install and upgrade Jobs must not enter the application queue")
		}
		if jobs[0].Annotations["w7panel.com/skip-appgroup-scheduling"] != "true" || jobs[0].Spec.Template.Annotations["w7panel.com/skip-appgroup-scheduling"] != "true" {
			t.Fatal("install and upgrade Jobs and Pods must opt out of Helm scheduling")
		}
		command := strings.Join(jobs[0].Spec.Template.Spec.Containers[0].Command, " ")
		if !strings.Contains(command, "--namespace='user-space'") {
			t.Fatalf("application target namespace lost: %s", command)
		}
	}
}
