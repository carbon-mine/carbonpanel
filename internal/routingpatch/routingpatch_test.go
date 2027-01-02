// SPDX-License-Identifier: MPL-2.0
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.

package routingpatch

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"carbonmine.dev/panel/internal/db"
	"carbonmine.dev/panel/internal/rbac"
)

func strPtr(value string) *string { return &value }

func TestPatchValidateAndNormalize(t *testing.T) {
	tests := []struct {
		name    string
		patch   Patch
		wantErr string
	}{
		{name: "hostname", patch: Patch{Hostname: strPtr(" Play.Example.COM ")}},
		{name: "hostname and listener", patch: Patch{Hostname: strPtr("play.example.com"), ListenerID: strPtr(" primary ")}},
		{name: "explicit clear", patch: Patch{Hostname: strPtr("")}},
		{name: "listener only", patch: Patch{ListenerID: strPtr("secondary")}},
		{name: "empty", patch: Patch{}, wantErr: "no routing changes supplied"},
		{name: "scheme", patch: Patch{Hostname: strPtr("https://play.example.com")}, wantErr: "invalid hostname format"},
		{name: "space", patch: Patch{Hostname: strPtr("play example.com")}, wantErr: "invalid hostname format"},
		{name: "empty label", patch: Patch{Hostname: strPtr("play..example.com")}, wantErr: "invalid hostname format"},
		{name: "leading hyphen", patch: Patch{Hostname: strPtr("-play.example.com")}, wantErr: "invalid hostname format"},
		{name: "trailing hyphen", patch: Patch{Hostname: strPtr("play-.example.com")}, wantErr: "invalid hostname format"},
		{name: "underscore", patch: Patch{Hostname: strPtr("play_example.com")}, wantErr: "invalid hostname format"},
		{name: "empty listener with hostname", patch: Patch{Hostname: strPtr("play.example.com"), ListenerID: strPtr(" ")}, wantErr: "requires a proxy listener"},
		{name: "empty listener alone", patch: Patch{ListenerID: strPtr(" ")}, wantErr: "cannot be cleared"},
		{name: "clear with listener", patch: Patch{Hostname: strPtr(""), ListenerID: strPtr("primary")}, wantErr: "also clears its listener"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.patch.Validate()
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("Validate() error = %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("Validate() error = %v, want %q", err, tt.wantErr)
			}
		})
	}

	normalized := (Patch{Hostname: strPtr(" Play.Example.COM "), ListenerID: strPtr(" primary ")}).Normalize()
	if got := *normalized.Hostname; got != "play.example.com" {
		t.Fatalf("normalized hostname = %q", got)
	}
	if got := *normalized.ListenerID; got != "primary" {
		t.Fatalf("normalized listener = %q", got)
	}
}

func TestPatchValidateForContext(t *testing.T) {
	server := &db.Server{ProxyHostname: "old.example.com", ProxyListenerID: "primary"}
	if err := (Patch{ListenerID: strPtr("secondary")}).ValidateFor(server); err != nil {
		t.Fatalf("listener-only change on routed server: %v", err)
	}
	if err := (Patch{ListenerID: strPtr("secondary")}).ValidateFor(&db.Server{}); err == nil {
		t.Fatal("listener-only change without a hostname should be refused")
	}
	if err := (Patch{Hostname: strPtr("new.example.com"), ListenerID: strPtr("")}).ValidateFor(server); err == nil {
		t.Fatal("enabled routing without a listener should be refused")
	}
}

func TestPatchApplyAndBaseCompare(t *testing.T) {
	server := &db.Server{ProxyHostname: "old.example.com", ProxyListenerID: "primary"}
	if err := (Patch{Hostname: strPtr("New.Example.COM"), ListenerID: strPtr("secondary")}).ApplyTo(server); err != nil {
		t.Fatal(err)
	}
	if server.ProxyHostname != "new.example.com" || server.ProxyListenerID != "secondary" {
		t.Fatalf("applied routing = %q/%q", server.ProxyHostname, server.ProxyListenerID)
	}

	baseBytes, err := json.Marshal(FromServer(server))
	if err != nil {
		t.Fatal(err)
	}
	if err := BaseStillMatches(server, string(baseBytes)); err != nil {
		t.Fatalf("unchanged base: %v", err)
	}
	server.ProxyHostname = "moved.example.com"
	if err := BaseStillMatches(server, string(baseBytes)); !errors.Is(err, ErrBaseMoved) {
		t.Fatalf("moved base error = %v, want ErrBaseMoved", err)
	}

	server.ProxyHostname = "new.example.com"
	server.ProxyListenerID = "secondary"
	if err := (Patch{Hostname: strPtr("")}).ApplyTo(server); err != nil {
		t.Fatal(err)
	}
	if server.ProxyHostname != "" || server.ProxyListenerID != "" {
		t.Fatalf("clear routing = %q/%q, want both empty", server.ProxyHostname, server.ProxyListenerID)
	}
}

func TestPatchMapRoundTrip(t *testing.T) {
	tests := []struct {
		name  string
		patch Patch
		want  map[string]string
	}{
		{
			name:  "hostname keeps supplied listener",
			patch: Patch{Hostname: strPtr("Play.Example.com"), ListenerID: strPtr("primary")},
			want:  map[string]string{FieldHostname: "play.example.com", FieldListenerID: "primary"},
		},
		{
			name:  "hostname omits absent listener",
			patch: Patch{Hostname: strPtr("play.example.com")},
			want:  map[string]string{FieldHostname: "play.example.com"},
		},
		{
			name:  "explicit clear records both",
			patch: Patch{Hostname: strPtr("")},
			want:  map[string]string{FieldHostname: "", FieldListenerID: ""},
		},
		{
			name:  "listener only",
			patch: Patch{ListenerID: strPtr("secondary")},
			want:  map[string]string{FieldListenerID: "secondary"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			encoded, err := json.Marshal(tt.patch.Map())
			if err != nil {
				t.Fatal(err)
			}
			var raw map[string]any
			if err := json.Unmarshal(encoded, &raw); err != nil {
				t.Fatal(err)
			}
			if len(raw) != len(tt.want) {
				t.Fatalf("payload = %s, want %v", encoded, tt.want)
			}
			for key, want := range tt.want {
				if got, ok := raw[key]; !ok || got != want {
					t.Fatalf("payload[%q] = %v (present %v), want %q", key, got, ok, want)
				}
			}
			decoded, err := FromMap(string(encoded))
			if err != nil {
				t.Fatalf("FromMap: %v", err)
			}
			if got := decoded.Map(); len(got) != len(tt.want) {
				t.Fatalf("round trip = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestFromMapRefusesUnknownAndNonStringValues(t *testing.T) {
	for _, payload := range []string{
		`{"proxy_hostname": 5}`,
		`{"proxy_port": 25565}`,
		`{"proxy_hostname": null}`,
		`[]`,
		``,
	} {
		if _, err := FromMap(payload); err == nil {
			t.Fatalf("FromMap(%q) accepted an invalid payload", payload)
		}
	}
}

func TestBaseStillMatchesRefusesMissingOrCorruptBase(t *testing.T) {
	server := &db.Server{ProxyHostname: "play.example.com", ProxyListenerID: "primary"}
	for _, base := range []string{
		"",
		"   ",
		"null",
		"{}",
		`{"proxy_hostname":"play.example.com"}`,
		`{"proxy_hostname":5,"proxy_listener_id":"primary"}`,
		`{"proxy_hostname":"play.example.com","proxy_listener_id":"primary","proxy_port":25565}`,
		"not-json",
	} {
		if err := BaseStillMatches(server, base); err == nil {
			t.Fatalf("BaseStillMatches(%q) accepted an unusable base", base)
		}
	}
}

func TestApplyStored(t *testing.T) {
	server := &db.Server{ProxyHostname: "old.example.com", ProxyListenerID: "primary"}
	if err := ApplyStored(server, `{"proxy_hostname":"new.example.com","proxy_listener_id":"secondary"}`); err != nil {
		t.Fatal(err)
	}
	if server.ProxyHostname != "new.example.com" || server.ProxyListenerID != "secondary" {
		t.Fatalf("applied routing = %q/%q", server.ProxyHostname, server.ProxyListenerID)
	}

	// ApplyStored is caller-checked: it applies the stored payload even when a
	// base compare would report movement. A publisher must call
	// BaseStillMatches first.
	moved := &db.Server{ProxyHostname: "moved.example.com", ProxyListenerID: "primary"}
	baseBytes, err := json.Marshal(FromServer(moved))
	if err != nil {
		t.Fatal(err)
	}
	moved.ProxyHostname = "elsewhere.example.com"
	if err := BaseStillMatches(moved, string(baseBytes)); !errors.Is(err, ErrBaseMoved) {
		t.Fatalf("base guard error = %v, want ErrBaseMoved", err)
	}
	if err := ApplyStored(moved, `{"proxy_hostname":"stored.example.com"}`); err != nil {
		t.Fatal(err)
	}
	if moved.ProxyHostname != "stored.example.com" {
		t.Fatalf("caller-checked apply did not apply: %q", moved.ProxyHostname)
	}
}

func TestSummary(t *testing.T) {
	if got := Summary(`{"proxy_hostname":"play.example.com","proxy_listener_id":"primary"}`); got != "routing: proxy_hostname, proxy_listener_id" {
		t.Fatalf("Summary() = %q", got)
	}
	if got := Summary(`not-json`); got != "routing update" {
		t.Fatalf("invalid Summary() = %q", got)
	}
}

func TestPlanForMirrorsDirectRecreationDecision(t *testing.T) {
	tests := []struct {
		name                                       string
		oldHost, oldListener, newHost, newListener string
		want                                       Plan
	}{
		{
			name: "no change", oldHost: "play.example.com", oldListener: "primary",
			newHost: "play.example.com", newListener: "primary",
		},
		{
			name: "hostname only", oldHost: "old.example.com", oldListener: "primary",
			newHost: "new.example.com", newListener: "primary",
			want: Plan{HostnameChanged: true, AddRoute: true, RemoveOldRoute: true},
		},
		{
			name: "listener while routed", oldHost: "play.example.com", oldListener: "primary",
			newHost: "play.example.com", newListener: "secondary",
			want: Plan{ListenerChanged: true, NeedsRecreation: true, AddRoute: true, RemoveOldRoute: true},
		},
		{
			name: "enable routing", oldHost: "", oldListener: "",
			newHost: "play.example.com", newListener: "primary",
			want: Plan{HostnameChanged: true, ListenerChanged: true, ProxyModeChanged: true, NeedsRecreation: true, AddRoute: true},
		},
		{
			name: "disable routing", oldHost: "play.example.com", oldListener: "primary",
			newHost: "", newListener: "",
			want: Plan{HostnameChanged: true, ListenerChanged: true, ProxyModeChanged: true, NeedsRecreation: true, RemoveOldRoute: true},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := PlanFor(tt.oldHost, tt.oldListener, tt.newHost, tt.newListener); got != tt.want {
				t.Fatalf("PlanFor() = %+v, want %+v", got, tt.want)
			}
		})
	}
}

func TestDomainScope(t *testing.T) {
	if DomainResource != rbac.ResourceProxy || DomainReadAction != rbac.ActionRead || DomainWriteAction != rbac.ActionUpdate {
		t.Fatalf("routing domain = %s/%s|%s", DomainResource, DomainReadAction, DomainWriteAction)
	}
	if BatchKind != "routing" {
		t.Fatalf("BatchKind = %q", BatchKind)
	}
}
