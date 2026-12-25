package types

import (
	"encoding/json"
	"testing"

	corev1 "k8s.io/api/core/v1"
)

func TestManifestGetFirstPort(t *testing.T) {
	tests := []struct {
		name     string
		platform Platform
		want     int32
	}{
		{
			name: "current container takes precedence",
			platform: Platform{
				Containers: []ManifestContainer{{Container: corev1.Container{Ports: []corev1.ContainerPort{{ContainerPort: 8080}}}}},
				Container:  Container{ContainerPort: 80},
			},
			want: 8080,
		},
		{
			name:     "legacy ports",
			platform: Platform{Container: Container{Ports: []Ports{{Port: 8081}}, ContainerPort: 80}},
			want:     8081,
		},
		{
			name:     "legacy container port",
			platform: Platform{Container: Container{ContainerPort: 80}},
			want:     80,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			manifest := Manifest{Platform: tt.platform}
			if got := manifest.GetFirstPort(); got != tt.want {
				t.Fatalf("GetFirstPort() = %d, want %d", got, tt.want)
			}
		})
	}
}

func TestManifestVersionUnmarshalJSON(t *testing.T) {
	tests := []struct {
		name string
		data string
		want string
	}{
		{
			name: "string",
			data: `{"version":"1.0.0"}`,
			want: "1.0.0",
		},
		{
			name: "number",
			data: `{"version":1}`,
			want: "1",
		},
		{
			name: "object name",
			data: `{"version":{"id":10,"name":"2.0.0"}}`,
			want: "2.0.0",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var manifest Manifest
			if err := json.Unmarshal([]byte(tt.data), &manifest); err != nil {
				t.Fatal(err)
			}
			if got := manifest.Version.String(); got != tt.want {
				t.Fatalf("version = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestManifestDomainRequirementsIgnoreModuleStartParams(t *testing.T) {
	tests := []struct {
		name        string
		application Application
		startParams []StartParams
		wantDomain  bool
		wantForce   bool
		wantHTTPS   bool
	}{
		{
			name: "unbound domain remains configurable",
			startParams: []StartParams{
				{ValuesText: "%DOMAIN_SSL_URL%", Required: true},
			},
			wantDomain: true,
			wantForce:  true,
			wantHTTPS:  true,
		},
		{
			name: "module domain is resolved from dependency",
			startParams: []StartParams{
				{ValuesText: "%DOMAIN_SSL_URL%", ModuleName: "test-environment", Required: true, Hidden: true},
			},
		},
		{
			name:        "console still requires domain",
			application: Application{FrontType: []string{"console"}},
			startParams: []StartParams{
				{ValuesText: "%DOMAIN_SSL_URL%", ModuleName: "test-environment", Required: true, Hidden: true},
			},
			wantDomain: true,
			wantForce:  true,
			wantHTTPS:  true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			manifest := Manifest{
				Application: tt.application,
				Platform:    Platform{StartParams: tt.startParams},
			}
			if got := manifest.RequireDomain(); got != tt.wantDomain {
				t.Fatalf("RequireDomain() = %v, want %v", got, tt.wantDomain)
			}
			if got := manifest.RequireDomainForce(); got != tt.wantForce {
				t.Fatalf("RequireDomainForce() = %v, want %v", got, tt.wantForce)
			}
			if got := manifest.RequireDomainHttps(); got != tt.wantHTTPS {
				t.Fatalf("RequireDomainHttps() = %v, want %v", got, tt.wantHTTPS)
			}
		})
	}
}

func TestInstallSSLChoice(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		app := NewPackageApp(&ManifestPackage{Manifest: Manifest{Application: Application{Identifie: "demo"}}}, &InstallOption{
			Replicas: 1, IngressSeletorName: "web",
			DomainGroups: []DomainBinding{{Param: DefaultDomainGroup, Host: "web.example.com", AutoSSL: enabled}},
		})
		var domains []struct {
			AutoSSL *bool `json:"auto_ssl"`
		}
		raw := app.GetAnnotations()["w7panel.com/ingress-domains"]
		if err := json.Unmarshal([]byte(raw), &domains); err != nil || len(domains) != 1 || domains[0].AutoSSL == nil || *domains[0].AutoSSL != enabled {
			t.Fatalf("autoSSL=%v, ingress-domains=%s, err=%v", enabled, raw, err)
		}
	}
}

func TestIngressRouteMatching(t *testing.T) {
	for _, tt := range []struct {
		match, pathType, regex string
	}{
		{"Prefix", "Prefix", ""},
		{"Exact", "Exact", ""},
		{"ImplementationSpecific", "Prefix", "true"},
		{"regex", "Prefix", "true"},
	} {
		route := Routes{Backend: Backend{
			Match: tt.match,
			MoreMatch: MoreMatch{
				Header: []Header{{Type: "exact", Key: "X-Client", Value: "mobile"}},
				Query:  []Query{{Type: "prefix", Key: "api-version", Value: "v"}, {Type: "unknown", Key: "skip"}},
			},
			Rewrite: Rewrite{Host: "upstream.example.com", Path: "/api"},
		}}
		ann := route.GetAnnatations()
		if route.GetPathType() != tt.pathType || ann["higress.io/use-regex"] != tt.regex {
			t.Errorf("%s: got pathType %s and annotations %v", tt.match, route.GetPathType(), ann)
		}
		if _, ok := ann["higress.io/match-method"]; !ok || ann["higress.io/exact-match-header-X-Client"] != "mobile" ||
			ann["higress.io/prefix-match-query-api-version"] != "v" || ann["higress.io/upstream-vhost"] != "upstream.example.com" {
			t.Errorf("incorrect match or rewrite annotations: %v", ann)
		}
		if _, ok := ann[""]; ok {
			t.Fatal("unsupported conditions must not produce an empty annotation key")
		}
	}
}
