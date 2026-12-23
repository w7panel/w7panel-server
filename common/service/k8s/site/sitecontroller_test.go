package site

import (
	"context"
	"errors"
	"testing"

	"github.com/w7corp/sdk-open-cloud-go/service"
	"github.com/w7panel/w7panel/common/service/config"
	"github.com/w7panel/w7panel/common/service/console"
	appgroupv1alpha1 "github.com/w7panel/w7panel/k8s/pkg/apis/appgroup/v1alpha1"
	sitev1alpha1 "github.com/w7panel/w7panel/k8s/pkg/apis/site/v1alpha1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func TestSiteUserOpenID(t *testing.T) {
	tests := []struct {
		name      string
		w7config  *config.W7Config
		configErr error
		want      string
		wantErr   string
	}{
		{name: "config error", configErr: errors.New("not found"), wantErr: "get user cloud config: not found"},
		{name: "missing config", wantErr: "user cloud config is empty"},
		{name: "missing user info", w7config: &config.W7Config{}, wantErr: "user info is empty"},
		{name: "missing openid", w7config: &config.W7Config{UserInfo: &service.ResultUserinfo{}}, wantErr: "user OpenID is empty"},
		{name: "success", w7config: &config.W7Config{UserInfo: &service.ResultUserinfo{OpenId: "openid"}}, want: "openid"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := siteUserOpenID(tt.w7config, tt.configErr)
			if tt.wantErr != "" {
				if err == nil || err.Error() != tt.wantErr {
					t.Fatalf("error = %v, want %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("siteUserOpenID() error = %v", err)
			}
			if got != tt.want {
				t.Fatalf("OpenID = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestRegisterSitePassesSiteName(t *testing.T) {
	site := &sitev1alpha1.Site{Spec: sitev1alpha1.SiteSpec{
		Host:           "site.example.com",
		SiteIdentifier: "site-id",
		SiteName:       "示例站点",
	}}

	originalFounder := registerSiteZpkWithName
	originalOpenID := registerSiteZpkOpenIdWithName
	t.Cleanup(func() {
		registerSiteZpkWithName = originalFounder
		registerSiteZpkOpenIdWithName = originalOpenID
	})

	registerSiteZpkWithName = func(host, identifier, siteName string) (*console.AppSecret, error) {
		if host != site.Spec.Host || identifier != site.Spec.SiteIdentifier || siteName != site.Spec.SiteName {
			t.Fatalf("founder registration args = %q, %q, %q", host, identifier, siteName)
		}
		return &console.AppSecret{}, nil
	}
	if _, err := registerSite(site, ""); err != nil {
		t.Fatalf("register founder site: %v", err)
	}

	registerSiteZpkOpenIdWithName = func(host, identifier, openID, siteName string) (*console.AppSecret, error) {
		if host != site.Spec.Host || identifier != site.Spec.SiteIdentifier || openID != "openid" || siteName != site.Spec.SiteName {
			t.Fatalf("OpenID registration args = %q, %q, %q, %q", host, identifier, openID, siteName)
		}
		return &console.AppSecret{}, nil
	}
	if _, err := registerSite(site, "openid"); err != nil {
		t.Fatalf("register OpenID site: %v", err)
	}
}

func TestPatchTargetResourceAppGroupStoresAppCredentialsInSpec(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := appgroupv1alpha1.AddToScheme(scheme); err != nil {
		t.Fatalf("add appgroup scheme: %v", err)
	}

	existing := &appgroupv1alpha1.AppGroup{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "demo",
			Namespace: "default",
		},
	}
	client := fake.NewClientBuilder().WithScheme(scheme).WithRuntimeObjects(existing.ClusterCopy()).Build()
	controller := &SiteController{Client: client}

	err := controller.patchTargetResource(&sitev1alpha1.TargetRef{
		Kind:      "AppGroup",
		Name:      "demo",
		Namespace: "default",
	}, &console.AppSecret{
		AppId:     "app-id",
		AppSecret: "app-secret",
	})
	if err != nil {
		t.Fatalf("patchTargetResource() error = %v", err)
	}

	got := &appgroupv1alpha1.AppGroup{}
	err = client.Get(context.Background(), appgroupv1alpha1.ClusterKey("default", "demo"), got)
	if err != nil {
		t.Fatalf("get appgroup: %v", err)
	}
	if got.Spec.AppCredentials == nil {
		t.Fatal("spec.appCredentials is nil")
	}
	if got.Spec.AppCredentials.AppId != "app-id" {
		t.Fatalf("spec.appCredentials.appId = %q, want %q", got.Spec.AppCredentials.AppId, "app-id")
	}
	if got.Spec.AppCredentials.AppSecret != "app-secret" {
		t.Fatalf("spec.appCredentials.appSecret = %q, want %q", got.Spec.AppCredentials.AppSecret, "app-secret")
	}
	existing.Labels = map[string]string{appgroupv1alpha1.ResourceTypeLabel: "batch"}
	controller.Client = fake.NewClientBuilder().WithScheme(scheme).WithObjects(existing.ClusterCopy()).Build()
	target := &sitev1alpha1.TargetRef{Kind: "AppGroup", Namespace: "default", Name: "demo"}
	if err := controller.patchTargetResource(target, &console.AppSecret{}); err != nil {
		t.Fatalf("batch target: %v", err)
	}
}

func TestSiteIdentifierChangeResetsRegistration(t *testing.T) {
	registeredAt := metav1.Now()
	site := &sitev1alpha1.Site{
		Spec: sitev1alpha1.SiteSpec{SiteIdentifier: "new-identifier"},
		Status: sitev1alpha1.SiteStatus{
			Phase:                  "Completed",
			AppId:                  "old-app-id",
			AppSecret:              "old-app-secret",
			ObservedSiteIdentifier: "old-identifier",
			LastRegisteredAt:       &registeredAt,
			RegisterRetryCount:     2,
			PatchRetryCount:        1,
		},
	}

	if !siteIdentifierChanged(site) {
		t.Fatal("siteIdentifierChanged() = false, want true")
	}

	resetRegistrationForSiteIdentifier(site)

	if site.Status.Phase != "Pending" {
		t.Fatalf("phase = %q, want Pending", site.Status.Phase)
	}
	if site.Status.ObservedSiteIdentifier != "new-identifier" {
		t.Fatalf("observedSiteIdentifier = %q, want new-identifier", site.Status.ObservedSiteIdentifier)
	}
	if site.Status.AppId != "" || site.Status.AppSecret != "" {
		t.Fatalf("credentials = (%q, %q), want empty", site.Status.AppId, site.Status.AppSecret)
	}
	if site.Status.LastRegisteredAt != nil {
		t.Fatal("lastRegisteredAt should be cleared")
	}
	if site.Status.RegisterRetryCount != 0 || site.Status.PatchRetryCount != 0 {
		t.Fatalf("retry counts = (%d, %d), want (0, 0)", site.Status.RegisterRetryCount, site.Status.PatchRetryCount)
	}
}

func TestLegacyTerminalSiteWithoutObservedIdentifierReregisters(t *testing.T) {
	site := &sitev1alpha1.Site{
		Spec:   sitev1alpha1.SiteSpec{SiteIdentifier: "identifier"},
		Status: sitev1alpha1.SiteStatus{Phase: "Failed"},
	}

	if !siteIdentifierChanged(site) {
		t.Fatal("legacy terminal Site should be re-registered")
	}
}

func TestUnchangedSiteIdentifierDoesNotReregister(t *testing.T) {
	site := &sitev1alpha1.Site{
		Spec: sitev1alpha1.SiteSpec{
			Host:           "updated.example.com",
			SiteIdentifier: "identifier",
		},
		Status: sitev1alpha1.SiteStatus{
			Phase:                  "Completed",
			ObservedSiteIdentifier: "identifier",
		},
	}

	if siteIdentifierChanged(site) {
		t.Fatal("unchanged SiteIdentifier should not trigger registration")
	}
}

func TestSiteAppGroupTargetUsesExactName(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := appgroupv1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	group := func(name string) *appgroupv1alpha1.AppGroup {
		return &appgroupv1alpha1.AppGroup{ObjectMeta: metav1.ObjectMeta{
			Name: name, Labels: map[string]string{appgroupv1alpha1.NamespaceLabel: "team"},
		}}
	}
	api := fake.NewClientBuilder().WithScheme(scheme).WithObjects(group("team.shop"), group("team.team.shop")).Build()
	controller := &SiteController{Client: api}
	target := &sitev1alpha1.TargetRef{Kind: "AppGroup", Name: "team.shop", Namespace: "team"}
	if err := controller.patchTargetResource(target, &console.AppSecret{AppId: "expected"}); err != nil {
		t.Fatal(err)
	}
	target.Namespace = "default"
	if err := controller.patchTargetResource(target, &console.AppSecret{AppId: "wrong"}); err == nil {
		t.Fatal("accepted a target in another namespace")
	}
	for _, name := range []string{"team.shop", "team.team.shop"} {
		got := &appgroupv1alpha1.AppGroup{}
		if err := api.Get(t.Context(), client.ObjectKey{Name: name}, got); err != nil {
			t.Fatal(err)
		}
		credentials := got.Spec.AppCredentials
		if name == target.Name && (credentials == nil || credentials.AppId != "expected") || name != target.Name && credentials != nil {
			t.Errorf("unexpected credential assignment for %q", name)
		}
	}
}
