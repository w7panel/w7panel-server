package controller

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/w7panel/w7panel/common/helper"
)

func TestFrontendProxyBuildsParentArtifactRequestForImportedChild(t *testing.T) {
	remotePath, remoteURL, remoteQuery := buildFrontendRemoteRequest(
		"https://zpk.example/",
		"imported-child",
		"1.2.3",
		"/assets/app.js",
		frontendSource{
			ParentIdentifie: "parent-app",
			ParentVersion:   "2.0.0",
			Ticket:          "parent-ticket",
		},
	)

	wantPath := "/zpk/respo/attach/frontend/imported-child/1.2.3/assets/app.js"
	if remotePath != wantPath {
		t.Fatalf("remote path = %q, want %q", remotePath, wantPath)
	}
	wantURL := "https://zpk.example" + wantPath + "?parent_identifie=parent-app&parent_version=2.0.0&ticket=parent-ticket"
	if remoteURL != wantURL {
		t.Fatalf("remote URL = %q, want %q", remoteURL, wantURL)
	}
	wantQuery := map[string]string{
		"parent_identifie": "parent-app",
		"parent_version":   "2.0.0",
		"ticket":           "parent-ticket",
	}
	for key, want := range wantQuery {
		if got := remoteQuery.Get(key); got != want {
			t.Fatalf("query %s = %q, want %q", key, got, want)
		}
	}
}

func TestResolveMicroappLocalFileReturnsExistingFile(t *testing.T) {
	root := t.TempDir()
	htmlFile := filepath.Join(root, "w7panel-ckm", "1.1.28", "123.html")
	if err := os.MkdirAll(filepath.Dir(htmlFile), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(htmlFile, []byte("<html></html>"), 0644); err != nil {
		t.Fatal(err)
	}

	got, found, err := resolveMicroappLocalFile(filepath.Join(root, "w7panel-ckm", "1.1.28"), "/123.html")
	if err != nil {
		t.Fatal(err)
	}
	if !found {
		t.Fatal("expected existing file to be found")
	}
	if got != htmlFile {
		t.Fatalf("expected %q, got %q", htmlFile, got)
	}
}

func TestResolveMicroappLocalFileReturnsMissingHTMLPage(t *testing.T) {
	root := t.TempDir()
	indexFile := filepath.Join(root, "w7panel-ckm", "1.1.28", "index.html")
	if err := os.MkdirAll(filepath.Dir(indexFile), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(indexFile, []byte("<html></html>"), 0644); err != nil {
		t.Fatal(err)
	}

	_, found, err := resolveMicroappLocalFile(filepath.Join(root, "w7panel-ckm", "1.1.28"), "/123.html")
	if err != nil {
		t.Fatal(err)
	}
	if found {
		t.Fatal("expected missing html page to return not found")
	}
}

func TestResolveMicroappLocalFileReturnsMissingStaticAsset(t *testing.T) {
	root := t.TempDir()
	indexFile := filepath.Join(root, "w7panel-ckm", "1.1.28", "index.html")
	if err := os.MkdirAll(filepath.Dir(indexFile), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(indexFile, []byte("<html></html>"), 0644); err != nil {
		t.Fatal(err)
	}

	_, found, err := resolveMicroappLocalFile(filepath.Join(root, "w7panel-ckm", "1.1.28"), "/assets/missing.js")
	if err != nil {
		t.Fatal(err)
	}
	if found {
		t.Fatal("expected missing static asset to return not found")
	}
}

func TestResolveMicroappLocalFileRejectsParentDirectory(t *testing.T) {
	_, _, err := resolveMicroappLocalFile(t.TempDir(), "/../secret.html")
	if err == nil {
		t.Fatal("expected parent directory path to be rejected")
	}
}

func TestFrontendProxyPrefersLocalAssetAndFallsBackForMissingFile(t *testing.T) {
	root := t.TempDir()
	t.Setenv("MICROAPP_PATH", root)
	t.Setenv("STATIC_IGNORE_LOCAL", "")

	const identifie, version = "test_cache_app", "1.2.3"
	dir := filepath.Join(root, "test-cache-app", version)
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string]string{
		".w7panel-cache-complete": "ok",
		"index.html":              "<html>local</html>",
		"app.js":                  "local",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0644); err != nil {
			t.Fatal(err)
		}
	}
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Test-Remote-Path", r.URL.Path)
		_, _ = w.Write([]byte("remote"))
	}))
	defer remote.Close()
	helper.Set(frontendSourceCacheKey(identifie, version), frontendSource{ZpkURL: remote.URL}, time.Minute)

	router := gin.New()
	router.GET("/ui/microapp/:identifie/:version/*path", Static{}.FrontendProxy)
	panel := httptest.NewServer(router)
	defer panel.Close()
	for _, tc := range []struct {
		file, source, body, remotePath string
	}{
		{"app.js", "local", "local", ""},
		{"app.js", "local", "local", ""},
		{"missing.js", "proxy", "remote", "/zpk/respo/attach/frontend/test_cache_app/1.2.3/missing.js"},
	} {
		resp, err := panel.Client().Get(panel.URL + "/ui/microapp/" + identifie + "/" + version + "/" + tc.file)
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode != http.StatusOK || resp.Header.Get(frontendSourceHeader) != tc.source ||
			string(body) != tc.body || resp.Header.Get("X-Test-Remote-Path") != tc.remotePath {
			t.Errorf("%s: status=%d source=%q body=%q remote path=%q", tc.file,
				resp.StatusCode, resp.Header.Get(frontendSourceHeader), body, resp.Header.Get("X-Test-Remote-Path"))
		}
	}
}
