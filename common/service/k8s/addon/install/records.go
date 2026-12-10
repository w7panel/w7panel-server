package install

import (
	"context"
	"fmt"

	bootstrap "github.com/w7panel/w7panel/k8s/pkg/apis/bootstrapinstallation/v1alpha1"
	install "github.com/w7panel/w7panel/k8s/pkg/apis/zpkinstall/v1alpha1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

type recordKind int

const (
	bootstrapRecord recordKind = iota
	installRecord
)

func bootstrapFor(task *install.Install) *bootstrap.BootstrapInstallation {
	spec := task.Spec.DeepCopy()
	retries := spec.MaxRetries
	return &bootstrap.BootstrapInstallation{
		TypeMeta: task.TypeMeta, ObjectMeta: *task.ObjectMeta.DeepCopy(), Status: *task.Status.DeepCopy(),
		Spec: bootstrap.BootstrapInstallationSpec{
			Manager: spec.Manager, Enabled: spec.Enabled, UserRef: spec.UserRef, BuyerConsoleUID: spec.BuyerConsoleUID,
			UpdatePolicy: spec.UpdatePolicy, CRDApprovalDigest: spec.CRDApprovalDigest, ThirdpartyCDTokenRef: spec.ThirdpartyCDTokenRef,
			RegistryAuthRef: spec.RegistryAuthRef, Request: spec,
			Strategy:       bootstrap.BootstrapStrategy{MaxRetries: &retries},
			Artifact:       bootstrap.ArtifactReference{Name: task.Name, Identifie: "", Source: spec.RepoURL, Version: spec.Version},
			Target:         bootstrap.ArtifactTarget{Namespace: task.Namespace, ReleaseName: spec.ReleaseName},
			InstallOptions: bootstrap.BootstrapInstallOptions{Items: spec.InstallOptions},
		},
	}
}

// loadRecord adapts only installation records; the Kubernetes client stays unchanged.
func (r *InstallationReconciler) loadRecord(ctx context.Context, key client.ObjectKey) (*bootstrap.BootstrapInstallation, error) {
	if r.kind == bootstrapRecord {
		item := &bootstrap.BootstrapInstallation{}
		if err := r.Client.Get(ctx, key, item); err != nil {
			return nil, err
		}
		return item, nil
	}
	task := &install.Install{}
	if err := r.Client.Get(ctx, key, task); err != nil {
		return nil, err
	}
	if task.Spec.Namespace != "" && task.Spec.Namespace != task.Namespace {
		return nil, fmt.Errorf("Install spec.namespace must match metadata.namespace")
	}
	return bootstrapFor(task), nil
}

func (r *InstallationReconciler) patchRecord(ctx context.Context, item, base *bootstrap.BootstrapInstallation) error {
	if r.kind == bootstrapRecord {
		return r.Client.Patch(ctx, item, client.MergeFrom(base))
	}
	task := &install.Install{}
	if err := r.Client.Get(ctx, client.ObjectKeyFromObject(item), task); err != nil {
		return err
	}
	task.ResourceVersion = item.ResourceVersion
	task.Finalizers = append([]string(nil), item.Finalizers...)
	task.Annotations = item.Annotations
	if err := r.Client.Update(ctx, task); err != nil {
		return err
	}
	item.ResourceVersion = task.ResourceVersion
	return nil
}

func (r *InstallationReconciler) writeRecordStatus(ctx context.Context, item, base *bootstrap.BootstrapInstallation) error {
	if r.kind == bootstrapRecord {
		if base == nil {
			return r.Client.Status().Update(ctx, item)
		}
		return r.Client.Status().Patch(ctx, item, client.MergeFrom(base))
	}
	task := &install.Install{}
	if err := r.Client.Get(ctx, client.ObjectKeyFromObject(item), task); err != nil {
		return err
	}
	task.ResourceVersion = item.ResourceVersion
	task.Status = *item.Status.DeepCopy()
	if err := r.Client.Status().Update(ctx, task); err != nil {
		return err
	}
	item.ResourceVersion = task.ResourceVersion
	return nil
}
