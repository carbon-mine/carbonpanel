// SPDX-License-Identifier: MPL-2.0
// OIDC frontend_url is optional and only accepts an absolute http(s) base URL
// so callback redirects cannot become an open redirect vector.

package config

import "testing"

func TestNormalizeOIDCFrontendURL(t *testing.T) {
	tests := []struct {
		raw     string
		want    string
		wantErr bool
	}{
		{"", "", false},
		{"   ", "", false},
		{"http://localhost:5174", "http://localhost:5174", false},
		{"http://localhost:5174/", "http://localhost:5174", false},
		{"https://panel.example.test/ui/", "https://panel.example.test/ui", false},
		{"localhost:5174", "", true},
		{"/login", "", true},
		{"ftp://localhost:5174", "", true},
		{"http://user:pass@localhost:5174", "", true},
		{"http://localhost:5174?x=1", "", true},
		{"https://panel.example.test/ui?", "", true},
		{"https://:443", "", true},
		{"http://localhost:5174/#frag", "", true},
	}
	for _, tc := range tests {
		got, err := NormalizeOIDCFrontendURL(tc.raw)
		if tc.wantErr {
			if err == nil {
				t.Errorf("NormalizeOIDCFrontendURL(%q) = %q, want error", tc.raw, got)
			}
			continue
		}
		if err != nil || got != tc.want {
			t.Errorf("NormalizeOIDCFrontendURL(%q) = %q, %v; want %q", tc.raw, got, err, tc.want)
		}
	}
}

func TestLoadRejectsInvalidOIDCFrontendURL(t *testing.T) {
	dir := writeConfigYAML(t, `auth:
  oidc:
    enabled: true
    issuer_uri: https://discord.com
    client_id: test-client
    client_secret: test-secret
    redirect_url: http://localhost:8080/api/v1/auth/oidc/callback
    frontend_url: http://localhost:5174?redirect=evil
`)
	if _, err := Load(dir); err == nil {
		t.Fatal("Load accepted an OIDC frontend_url with a query")
	}
}
