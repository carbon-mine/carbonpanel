// SPDX-License-Identifier: MPL-2.0
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.

package auth

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/athNdev/carbon-panel/internal/config"
	"github.com/athNdev/carbon-panel/pkg/logger"
)

func testOIDCHandler(roleClaim string, mapping map[string]string, rejectUnmapped bool) *OIDCHandler {
	return &OIDCHandler{
		config: &config.OIDCConfig{
			RoleClaim:          roleClaim,
			RoleMapping:        mapping,
			RejectUnmapped:     rejectUnmapped,
			AllowRawClaimRoles: true, // legacy passthrough semantics for these tests
		},
		log: logger.New(),
	}
}

func TestOIDCFrontendRedirects(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/api/v1/auth/oidc/callback", nil)

	h := &OIDCHandler{config: &config.OIDCConfig{FrontendURL: "http://localhost:5174/"}}
	rec := httptest.NewRecorder()
	h.writeCanonicalError(rec, req, "invalid_state")
	if got, want := rec.Header().Get("Location"), "http://localhost:5174/login?error=invalid_state"; got != want {
		t.Fatalf("error redirect = %q, want %q", got, want)
	}

	rec = httptest.NewRecorder()
	h.writeLinkResult(rec, req, "success")
	if got, want := rec.Header().Get("Location"), "http://localhost:5174/settings?tab=auth&oidc_link=success"; got != want {
		t.Fatalf("link redirect = %q, want %q", got, want)
	}

	sameOrigin := &OIDCHandler{config: &config.OIDCConfig{}}
	if got := sameOrigin.frontendRedirect("/login?code=abc"); got != "/login?code=abc" {
		t.Fatalf("same-origin redirect = %q, want relative path", got)
	}
}

func TestOIDCProviderDisplayName(t *testing.T) {
	cases := []struct {
		issuer string
		want   string
	}{
		{"https://discord.com", "Discord"},
		{"https://discord.com/", "Discord"},
		{"https://discordapp.com", "Discord"},
		{"https://accounts.google.com", ""},
		{"", ""},
		{"://not-a-url", ""},
	}
	for _, tc := range cases {
		if got := OIDCProviderDisplayName(tc.issuer); got != tc.want {
			t.Errorf("OIDCProviderDisplayName(%q) = %q, want %q", tc.issuer, got, tc.want)
		}
	}

	if got := (&OIDCHandler{config: &config.OIDCConfig{IssuerURI: "https://discord.com"}}).ProviderName(); got != "Discord" {
		t.Errorf("ProviderName() = %q, want Discord", got)
	}
	if got := (*OIDCHandler)(nil).ProviderName(); got != "" {
		t.Errorf("nil ProviderName() = %q, want empty", got)
	}
}

func TestFetchExtraClaims(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok123" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/claims":
			_, _ = w.Write([]byte(`{"groups":["a"],"nested":{"x":1}}`))
		case "/invalid":
			_, _ = w.Write([]byte(`not json`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	newHandler := func(path, key, name string) *OIDCHandler {
		h := testOIDCHandler("", nil, false)
		h.config.ExtraClaimsURL = srv.URL + path
		h.config.ExtraClaimsKey = key
		h.config.ExtraClaimsName = name
		h.httpClient = srv.Client()
		return h
	}

	got, err := newHandler("/claims", "groups", "teams").fetchExtraClaims(context.Background(), "tok123")
	if err != nil {
		t.Fatalf("fetch failed: %v", err)
	}
	teams, ok := got["teams"].([]any)
	if !ok || len(teams) != 1 || teams[0] != "a" {
		t.Errorf("teams = %#v", got)
	}

	got, err = newHandler("/claims", "", "").fetchExtraClaims(context.Background(), "tok123")
	if err != nil {
		t.Fatalf("whole-body fetch failed: %v", err)
	}
	if _, ok := got["extra"]; !ok {
		t.Errorf("whole-body = %#v", got)
	}

	if _, err := newHandler("/claims", "missing.deep", "").fetchExtraClaims(context.Background(), "tok123"); err == nil {
		t.Error("missing key accepted")
	}
	if _, err := newHandler("/invalid", "", "").fetchExtraClaims(context.Background(), "tok123"); err == nil {
		t.Error("invalid JSON accepted")
	}
	if _, err := newHandler("/nope", "", "").fetchExtraClaims(context.Background(), "tok123"); err == nil {
		t.Error("404 accepted")
	}
	if _, err := newHandler("/claims", "", "").fetchExtraClaims(context.Background(), "wrong"); err == nil {
		t.Error("bad token accepted")
	}
}
