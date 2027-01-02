// SPDX-License-Identifier: MPL-2.0
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.

package frontend

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSetFrontendCacheHeaders(t *testing.T) {
	immutable := httptest.NewRecorder()
	setFrontendCacheHeaders(immutable, "/_app/immutable/chunk.abc.js")
	if got := immutable.Header().Get("Cache-Control"); got != "public, max-age=31536000, immutable" {
		t.Errorf("immutable = %q", got)
	}

	html := httptest.NewRecorder()
	setFrontendCacheHeaders(html, "/index.html")
	if got := html.Header().Get("Cache-Control"); got != "no-cache" {
		t.Errorf("html = %q", got)
	}

	plain := httptest.NewRecorder()
	setFrontendCacheHeaders(plain, "/favicon.png")
	if got := plain.Header().Get("Cache-Control"); got != "" {
		t.Errorf("plain asset = %q, want unset", got)
	}
}

func TestIsConnectPath(t *testing.T) {
	cases := []struct {
		path string
		want bool
	}{
		{"/carbonpanel.v1.ServerService/ListServers", true},
		{"/grpc.reflection.v1.ServerReflection/ServerReflectionInfo", true},
		{"/connect.protocol", true},
		{"/", false},
		{"/servers", false},
		{"/api/v1/openapi.yaml", false},
		{"", false},
		{"/carbonpanel.v1.", false},
	}
	for _, tc := range cases {
		if got := isConnectPath(tc.path); got != tc.want {
			t.Errorf("isConnectPath(%q) = %v, want %v", tc.path, got, tc.want)
		}
	}
}

func TestSafeFrontendAssetPath(t *testing.T) {
	cases := []struct {
		raw  string
		want string
		ok   bool
	}{
		{raw: "", want: "/index.html", ok: true},
		{raw: "/", want: "/index.html", ok: true},
		{raw: "/_app/immutable/app.js", want: "/_app/immutable/app.js", ok: true},
		{raw: "/assets/foo..bar.js", want: "/assets/foo..bar.js", ok: true},
		{raw: "/../secret.txt", want: "", ok: false},
		{raw: "/_app/../../secret.txt", want: "", ok: false},
		{raw: "/..", want: "", ok: false},
		{raw: "/..\\secret.txt", want: "", ok: false},
		{raw: "/index.html\x00.txt", want: "", ok: false},
	}

	for _, tc := range cases {
		got, ok := safeFrontendAssetPath(tc.raw)
		if ok != tc.ok || got != tc.want {
			t.Errorf("safeFrontendAssetPath(%q) = (%q, %v), want (%q, %v)", tc.raw, got, ok, tc.want, tc.ok)
		}
	}
}

func frontendFixture(t *testing.T) string {
	t.Helper()
	base := t.TempDir()
	root := filepath.Join(base, "web")
	if err := os.MkdirAll(filepath.Join(root, "_app", "immutable"), 0o755); err != nil {
		t.Fatalf("mkdir root: %v", err)
	}
	if err := os.WriteFile(filepath.Join(base, "secret.txt"), []byte("top-secret"), 0o600); err != nil {
		t.Fatalf("write secret: %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, "index.html"), []byte("<html>spa</html>"), 0o644); err != nil {
		t.Fatalf("write index.html: %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, "_app", "immutable", "app.js"), []byte("console.log('ok')"), 0o644); err != nil {
		t.Fatalf("write app.js: %v", err)
	}
	return root
}

func TestFrontendHandler_ConfinesPathAndFallsBackToIndex(t *testing.T) {
	root := frontendFixture(t)
	handler := NewHandler(http.Dir(root))

	t.Run("serves root index.html", func(t *testing.T) {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "spa") {
			t.Fatalf("GET / = %d %q", rec.Code, rec.Body.String())
		}
		if cc := rec.Header().Get("Cache-Control"); cc != "no-cache" {
			t.Fatalf("Cache-Control = %q, want no-cache", cc)
		}
	})

	t.Run("serves immutable asset with cache headers", func(t *testing.T) {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/_app/immutable/app.js", nil)
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "console.log('ok')") {
			t.Fatalf("GET asset = %d %q", rec.Code, rec.Body.String())
		}
		if cc := rec.Header().Get("Cache-Control"); !strings.Contains(cc, "immutable") {
			t.Fatalf("Cache-Control = %q, want immutable", cc)
		}
	})

	t.Run("rejects traversal paths", func(t *testing.T) {
		for _, target := range []string{
			"/../secret.txt",
			"/_app/../../secret.txt",
			"/..\\secret.txt",
			"/index.html\x00.txt",
		} {
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodGet, "http://example.test/", nil)
			req.URL.Path = target
			handler.ServeHTTP(rec, req)
			if rec.Code != http.StatusNotFound {
				t.Errorf("GET %q = %d %q, want 404", target, rec.Code, rec.Body.String())
			}
			if strings.Contains(rec.Body.String(), "top-secret") {
				t.Fatalf("GET %q leaked secret outside frontend root", target)
			}
		}

		// Percent-encoded traversal decoded by net/http into req.URL.Path.
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "http://example.test/%2e%2e/secret.txt", nil)
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Errorf("GET encoded traversal = %d %q, want 404", rec.Code, rec.Body.String())
		}
		if strings.Contains(rec.Body.String(), "top-secret") {
			t.Fatal("GET encoded traversal leaked secret outside frontend root")
		}
	})

	t.Run("directory path falls back to index.html", func(t *testing.T) {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/_app", nil)
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "spa") {
			t.Fatalf("GET /_app = %d %q, want SPA fallback", rec.Code, rec.Body.String())
		}
	})
}

func TestFrontendHandler_APIPathsNeverServeSPA(t *testing.T) {
	root := frontendFixture(t)
	handler := NewHandler(http.Dir(root))

	paths := []string{
		"/api",
		"/api/v1/unknown",
		"/api/v2/metrics/host",
		"/API/v1/unknown",
		"/%61pi/v1/unknown",
		"/%2561pi/unknown",
		"/%5Capi/v1",
		"//api/health",
		"/connect.protocol",
		"/carbonpanel.v1.ServerService/ListServers",
		"/ws/unknown",
		"/healthz/unknown",
		"/readyz/unknown",
		"/world-view/unknown",
	}
	for _, target := range paths {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "http://example.test/", nil)
		req.URL.Path = target
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Errorf("GET %q = %d %q, want 404", target, rec.Code, rec.Body.String())
		}
		if strings.Contains(rec.Body.String(), "spa") || strings.Contains(rec.Body.String(), "<html") {
			t.Fatalf("GET %q served the SPA shell: %q", target, rec.Body.String())
		}
	}
}

func TestFrontendMountedOnSingleMuxAfterAPIHandlers(t *testing.T) {
	root := frontendFixture(t)
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/protected/", func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "authentication required", http.StatusUnauthorized)
	})
	mux.Handle("/", NewHandler(http.Dir(root)))

	t.Run("unauthorized API path answers 401, not SPA", func(t *testing.T) {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/api/v1/protected/status", nil)
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("GET protected API = %d %q, want 401", rec.Code, rec.Body.String())
		}
		if strings.Contains(rec.Body.String(), "spa") {
			t.Fatalf("unauthorized API request served SPA: %q", rec.Body.String())
		}
	})

	t.Run("unknown API path answers 404, not SPA", func(t *testing.T) {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/api/v1/unknown", nil)
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("GET unknown API = %d %q, want 404", rec.Code, rec.Body.String())
		}
		if strings.Contains(rec.Body.String(), "spa") {
			t.Fatalf("unknown API request served SPA: %q", rec.Body.String())
		}
	})

	t.Run("client-side route still receives the SPA shell", func(t *testing.T) {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/servers/example/settings", nil)
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "spa") {
			t.Fatalf("GET UI route = %d %q, want SPA shell", rec.Code, rec.Body.String())
		}
	})
}
