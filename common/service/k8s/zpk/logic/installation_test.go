package logic

import (
	"context"
	"encoding/json"
	"testing"

	logictypes "github.com/w7panel/w7panel/common/service/k8s/zpk/logic/types"
	addon "github.com/w7panel/w7panel/k8s/pkg/apis/addon/v1alpha1"
	appgroup "github.com/w7panel/w7panel/k8s/pkg/apis/appgroup/v1alpha1"
	bootstrap "github.com/w7panel/w7panel/k8s/pkg/apis/bootstrapinstallation/v1alpha1"
	installapi "github.com/w7panel/w7panel/k8s/pkg/apis/zpkinstall/v1alpha1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

type submissionClient struct{ client.Client }

func (c submissionClient) Create(ctx context.Context, object client.Object, opts ...client.CreateOption) error {
	if object.GetUID() == "" {
		object.SetUID(types.UID(object.GetName() + "-uid"))
	}
	return c.Client.Create(ctx, object, opts...)
}
func newSubmissionClient(t *testing.T, objects ...client.Object) client.Client {
	t.Helper()
	scheme := runtime.NewScheme()
	for _, add := range []func(*runtime.Scheme) error{corev1.AddToScheme, installapi.AddToScheme, appgroup.AddToScheme, bootstrap.AddToScheme} {
		if err := add(scheme); err != nil {
			t.Fatal(err)
		}
	}
	return submissionClient{fake.NewClientBuilder().WithScheme(scheme).WithObjects(objects...).Build()}
}
func TestSaveInstallPersistsDeclarationAndOwnedCredentials(t *testing.T) {
	ctx := context.Background()
	c := newSubmissionClient(t)
	request := InstallRequest{Namespace: "tenant", ReleaseName: "site_one", RepoUrl: "https://example.test/site", RegistryAuth: "Basic private", ThirdpartyCDToken: "private-cd", DNSProfileID: "dns-one", AutoResolve: true, Reinstall: true, InstallOptions: []logictypes.InstallOption{{Identifie: "site", Replicas: 1}}}
	user := addon.UserReference{Name: "founder", UID: "user-uid"}
	record, err := SaveInstall(ctx, c, request, user)
	if err != nil {
		t.Fatal(err)
	}
	if record.Name != "site-one" || record.Spec.UpdatePolicy != "Manual" || record.Spec.Enabled == nil || !*record.Spec.Enabled || !record.Spec.AutoResolve || !record.Spec.Reinstall || record.Spec.DNSProfileID != "dns-one" {
		t.Fatalf("declaration: %+v", record.Spec)
	}
	groups := &appgroup.AppGroupList{}
	if err := c.List(ctx, groups); err != nil {
		t.Fatal(err)
	}
	if len(groups.Items) != 0 {
		t.Fatal("submission must not install an AppGroup")
	}
	secret := &corev1.Secret{}
	if err := c.Get(ctx, client.ObjectKey{Namespace: record.Namespace, Name: record.Spec.RegistryAuthRef.Name}, secret); err != nil {
		t.Fatal(err)
	}
	if string(secret.Data["registryAuth"]) != request.RegistryAuth || string(secret.Data["thirdpartyCDToken"]) != request.ThirdpartyCDToken || secret.OwnerReferences[0].UID != record.UID {
		t.Fatalf("credential reference: %+v", secret.ObjectMeta)
	}
	data, _ := json.Marshal(record.Spec)
	var fields map[string]any
	_ = json.Unmarshal(data, &fields)
	if fields["registryAuth"] != nil || fields["thirdpartyCDToken"] != nil {
		t.Fatal("credentials stored inline")
	}
	oldNonce := record.Spec.RetryNonce
	request.RegistryAuth, request.ThirdpartyCDToken = "", ""
	again, err := SaveInstall(ctx, c, request, user)
	if err != nil {
		t.Fatal(err)
	}
	if again.UID != record.UID || again.Spec.RetryNonce == oldNonce || again.Spec.RegistryAuthRef.Name != secret.Name {
		t.Fatal("resubmission did not reuse declaration/credentials and request a retry")
	}
	if _, err = SaveInstall(ctx, c, request, addon.UserReference{Name: "other", UID: "other-uid"}); err == nil {
		t.Fatal("overwrote another user's declaration")
	}
}
func TestSaveInstallUsesActualGroupSource(t *testing.T) {
	ref := addon.RecordReference{Resource: "installs", Namespace: "tenant", Name: "requested-name", UID: "install-uid"}
	raw, _ := json.Marshal(ref)
	user := addon.UserReference{Name: "founder", UID: "user-uid"}
	record := &installapi.Install{ObjectMeta: metav1.ObjectMeta{Name: ref.Name, Namespace: ref.Namespace, UID: ref.UID}, Spec: installapi.ZpkInstallSpec{UserRef: &user, RepoURL: "https://example.test/site", ReleaseName: "requested-name"}}
	record.Status.AppGroup = addon.AppGroupReference{Namespace: "tenant", Name: "tenant.singleton", ReleaseName: "singleton"}
	group := &appgroup.AppGroup{ObjectMeta: metav1.ObjectMeta{Name: "singleton", Namespace: "tenant", Annotations: map[string]string{addon.RecordAnnotation: string(raw)}}}
	c := newSubmissionClient(t, record, group.ClusterCopy())
	saved, err := SaveInstall(context.Background(), c, InstallRequest{Namespace: "tenant", ReleaseName: "singleton", RepoUrl: "https://example.test/site"}, user)
	if err != nil {
		t.Fatal(err)
	}
	if saved.Name != ref.Name || saved.Spec.ReleaseName != "requested-name" {
		t.Fatal("created a second declaration for resolved application")
	}
}
func TestDeleteApplicationUsesDeclarationAndChecksUID(t *testing.T) {
	for _, resource := range []string{"installs", "bootstrapinstalls", "local", "stale"} {
		t.Run(resource, func(t *testing.T) {
			ref := addon.RecordReference{Resource: resource, Name: "source", UID: "install-uid"}
			receipt := addon.LifecycleStatus{AppGroup: addon.AppGroupReference{Namespace: "tenant", Name: "tenant.site"}}
			var record client.Object = &installapi.Install{ObjectMeta: metav1.ObjectMeta{Name: ref.Name, Namespace: "tenant", UID: ref.UID}, Status: receipt}
			if resource == "bootstrapinstalls" {
				record = &bootstrap.BootstrapInstallation{ObjectMeta: metav1.ObjectMeta{Name: ref.Name, UID: ref.UID}, Spec: bootstrap.BootstrapInstallationSpec{Target: bootstrap.ArtifactTarget{Namespace: "tenant"}}, Status: receipt}
			} else {
				ref.Namespace = "tenant"
			}
			if resource == "stale" {
				ref.Resource = "installs"
				ref.UID = "old-uid"
			}
			raw, _ := json.Marshal(ref)
			group := &appgroup.AppGroup{ObjectMeta: metav1.ObjectMeta{Name: "site", Namespace: "tenant", UID: "group-uid", Annotations: map[string]string{addon.RecordAnnotation: string(raw)}}}
			if resource == "local" {
				group.Annotations = nil
			}
			c := newSubmissionClient(t, record, group.ClusterCopy())
			err := DeleteApplication(context.Background(), c, group)
			if resource == "stale" {
				if err == nil {
					t.Fatal("deleted different source UID")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			groupErr := c.Get(context.Background(), client.ObjectKeyFromObject(group.ClusterCopy()), &appgroup.AppGroup{})
			if resource == "local" {
				if groupErr == nil {
					t.Fatal("local application not deleted")
				}
			} else {
				if groupErr != nil {
					t.Fatal("AppGroup must be removed by Addon finalization")
				}
				if err := c.Get(context.Background(), client.ObjectKeyFromObject(record), record); err == nil {
					t.Fatal("source declaration not deleted")
				}
			}
		})
	}
}

func TestApplicationRejectsConflictingReceipt(t *testing.T) {
	user := addon.UserReference{Name: "founder", UID: "user"}
	request := InstallRequest{Namespace: "team", ReleaseName: "site", RepoUrl: "https://example.test/site"}
	for _, ref := range []addon.AppGroupReference{
		{Name: "team.other", Namespace: "team"},
		{Name: "team.site", Namespace: "default"},
	} {
		for _, resource := range []string{"installs", "bootstrapinstalls"} {
			source := addon.RecordReference{Resource: resource, Name: "site", UID: "declaration"}
			receipt := addon.LifecycleStatus{AppGroup: ref}
			var record client.Object
			if resource == "installs" {
				source.Namespace = "team"
				record = &installapi.Install{ObjectMeta: metav1.ObjectMeta{Name: source.Name, Namespace: source.Namespace, UID: source.UID}, Spec: installapi.ZpkInstallSpec{UserRef: &user, RepoURL: request.RepoUrl, ReleaseName: "site"}, Status: receipt}
			} else {
				record = &bootstrap.BootstrapInstallation{ObjectMeta: metav1.ObjectMeta{Name: source.Name, UID: source.UID}, Spec: bootstrap.BootstrapInstallationSpec{Target: bootstrap.ArtifactTarget{Namespace: "team", ReleaseName: "site"}}, Status: receipt}
			}
			raw, _ := json.Marshal(source)
			group := &appgroup.AppGroup{ObjectMeta: metav1.ObjectMeta{Name: "site", Namespace: "team", Annotations: map[string]string{addon.RecordAnnotation: string(raw)}}}
			c := newSubmissionClient(t, group.ClusterCopy(), record)
			if resource == "installs" {
				if _, err := SaveInstall(t.Context(), c, request, user); err == nil {
					t.Errorf("updated Install for %+v", ref)
				}
			}
			if err := DeleteApplication(t.Context(), c, group); err == nil {
				t.Errorf("deleted %s for %+v", resource, ref)
			}
			if err := c.Get(t.Context(), client.ObjectKeyFromObject(record), record); err != nil {
				t.Error(err)
			}
		}
	}
}

func TestSaveInstallWithoutReceiptNeedsExplicitSourceForExistingGroup(t *testing.T) {
	user := addon.UserReference{Name: "founder", UID: "user"}
	request := InstallRequest{Namespace: "default", ReleaseName: "site", RepoUrl: "https://example.test/site"}
	group := &appgroup.AppGroup{ObjectMeta: metav1.ObjectMeta{Name: "site", Namespace: "default"}}
	record := &installapi.Install{ObjectMeta: metav1.ObjectMeta{Name: "site", Namespace: "default", UID: "source"}, Spec: installapi.ZpkInstallSpec{UserRef: &user, ReleaseName: "site", RepoURL: request.RepoUrl}}
	c := newSubmissionClient(t, group.ClusterCopy(), record)
	if _, err := SaveInstall(t.Context(), c, request, user); err == nil {
		t.Fatal("adopted a same-named Install without a receipt or source UID")
	}
	ref, _ := json.Marshal(addon.RecordReference{Resource: "installs", Namespace: "default", Name: record.Name, UID: record.UID})
	group.Annotations = map[string]string{addon.RecordAnnotation: string(ref)}
	c = newSubmissionClient(t, group.ClusterCopy(), record)
	if _, err := SaveInstall(t.Context(), c, request, user); err != nil {
		t.Fatal(err)
	}
}
