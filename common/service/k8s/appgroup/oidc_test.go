package appgroup

import (
	"testing"

	appv1 "github.com/w7panel/w7panel/k8s/pkg/apis/appgroup/v1alpha1"
)

func TestAppGroupOIDCRedirectURIs(t *testing.T) {
	const defaultDomain = "https://shop.example.com"
	for _, tc := range []struct {
		name    string
		domains []string
		want    string
	}{
		{"unbound default", []string{"https://admin.example.com/login", "https://api.example.com"}, "https://admin.example.com/login\nhttps://api.example.com"},
		{"bound default", []string{defaultDomain}, defaultDomain},
		{"missing network status", nil, ""},
		{"empty domains", []string{}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			group := CreateAppGroup("shop", "default")
			group.Annotations = map[string]string{"w7panel.com/domains": `["https://stale.example.com"]`}
			if tc.domains != nil {
				group.Status.Network = &appv1.NetworkStatus{DefaultDomain: defaultDomain, Domains: tc.domains}
			}

			secret, err := oidcSecretForAppGroup(group)
			if tc.want == "" {
				if err == nil || secret != nil {
					t.Fatal("expected no OIDC client without bound domains")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got := string(secret.Data["redirect_uris"]); got != tc.want {
				t.Fatalf("redirect_uris = %q, want %q", got, tc.want)
			}
		})
	}
}
