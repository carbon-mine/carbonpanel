// SPDX-License-Identifier: MPL-2.0
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.

package services

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	v1 "carbonmine.dev/panel/gen/go/carbonpanel/v1"
	"carbonmine.dev/panel/internal/config"
	storage "carbonmine.dev/panel/internal/db"
	"carbonmine.dev/panel/internal/docker"
	"carbonmine.dev/panel/internal/platform/logger"
	"carbonmine.dev/panel/internal/serverruntime"
	"connectrpc.com/connect"
)

// TestUpdateServerRoutingClaimsHostnameGlobally covers the direct path's
// reviewed-routing pre-check: a second server cannot take an exact hostname
// another server already owns, even on another listener, and a refusal leaves
// the refused row untouched. The pre-check catches this fixture before the
// claim; TestUpdateServerRoutingClaimConflictAfterPreCheck exercises the claim
// conflict itself.
func TestUpdateServerRoutingClaimsHostnameGlobally(t *testing.T) {
	store := setupTestStore(t)
	defer func() { _ = store.Close() }()
	ctx := context.Background()

	create := func(id, hostname, listenerID string) {
		t.Helper()
		server := &storage.Server{
			ID: id, Name: id, NodeID: "node", ModLoader: storage.ModLoaderVanilla,
			MCVersion: "1.21.1", Status: storage.StatusStopped,
			Port: 25565, Memory: 1024, DataPath: t.TempDir(),
			ProxyHostname: hostname, ProxyListenerID: listenerID,
		}
		if err := store.CreateServer(ctx, server); err != nil {
			t.Fatalf("create %s: %v", id, err)
		}
	}
	create("alpha", "play.example.com", "primary")
	create("beta", "beta.example.com", "secondary")

	svc := NewProxyService(store, nil, nil, nil, nil, nil, logger.New(), serverruntime.NewAdmissionCoordinator())
	_, err := svc.UpdateServerRouting(ctx, connect.NewRequest(&v1.UpdateServerRoutingRequest{
		ServerId:        "beta",
		ProxyHostname:   "play.example.com",
		ProxyListenerId: "secondary",
	}))
	if err == nil || connect.CodeOf(err) != connect.CodeAlreadyExists {
		t.Fatalf("cross-listener routing error = %v, want already-exists", err)
	}
	got, getErr := store.GetServer(ctx, "beta")
	if getErr != nil {
		t.Fatal(getErr)
	}
	if got.ProxyHostname != "beta.example.com" || got.ProxyListenerID != "secondary" {
		t.Fatalf("refused routing changed beta = %q/%q", got.ProxyHostname, got.ProxyListenerID)
	}
}

// TestUpdateServerRoutingHostnameOnlyStillClaims proves a hostname-only move
// (no container recreation) still writes through the claim seam and keeps the
// listener it did not change.
func TestUpdateServerRoutingHostnameOnlyStillClaims(t *testing.T) {
	store := setupTestStore(t)
	defer func() { _ = store.Close() }()
	ctx := context.Background()

	server := &storage.Server{
		ID: "alpha", Name: "alpha", NodeID: "node", ModLoader: storage.ModLoaderVanilla,
		MCVersion: "1.21.1", Status: storage.StatusStopped,
		Port: 25565, Memory: 1024, DataPath: t.TempDir(),
		ProxyHostname: "old.example.com", ProxyListenerID: "primary",
	}
	if err := store.CreateServer(ctx, server); err != nil {
		t.Fatal(err)
	}

	svc := NewProxyService(store, nil, nil, nil, nil, nil, logger.New(), serverruntime.NewAdmissionCoordinator())
	resp, err := svc.UpdateServerRouting(ctx, connect.NewRequest(&v1.UpdateServerRoutingRequest{
		ServerId:      "alpha",
		ProxyHostname: "NEW.Example.com",
	}))
	if err != nil {
		t.Fatal(err)
	}
	if resp.Msg.GetHostname() != "new.example.com" || resp.Msg.GetProxyListenerId() != "primary" {
		t.Fatalf("response = %q/%q", resp.Msg.GetHostname(), resp.Msg.GetProxyListenerId())
	}
	got, getErr := store.GetServer(ctx, "alpha")
	if getErr != nil {
		t.Fatal(getErr)
	}
	if got.ProxyHostname != "new.example.com" || got.ProxyListenerID != "primary" {
		t.Fatalf("stored routing = %q/%q", got.ProxyHostname, got.ProxyListenerID)
	}
}

// TestUpdateServerRoutingClaimConflictAfterPreCheck builds a fixture the
// read-then-write pre-check passes but the atomic claim still refuses: the
// owner's legacy row is mixed-case, the pre-check compares exact strings, and
// the claim compares hostnames case-insensitively.
func TestUpdateServerRoutingClaimConflictAfterPreCheck(t *testing.T) {
	store := setupTestStore(t)
	defer func() { _ = store.Close() }()
	ctx := context.Background()

	create := func(id, hostname, listenerID string) {
		t.Helper()
		server := &storage.Server{
			ID: id, Name: id, NodeID: "node", ModLoader: storage.ModLoaderVanilla,
			MCVersion: "1.21.1", Status: storage.StatusStopped,
			Port: 25565, Memory: 1024, DataPath: t.TempDir(),
			ProxyHostname: hostname, ProxyListenerID: listenerID,
		}
		if err := store.CreateServer(ctx, server); err != nil {
			t.Fatalf("create %s: %v", id, err)
		}
	}
	create("alpha", "Play.Example.COM", "primary")
	create("beta", "beta.example.com", "secondary")

	svc := NewProxyService(store, nil, nil, nil, nil, nil, logger.New(), serverruntime.NewAdmissionCoordinator())
	_, err := svc.UpdateServerRouting(ctx, connect.NewRequest(&v1.UpdateServerRoutingRequest{
		ServerId:        "beta",
		ProxyHostname:   "play.example.com",
		ProxyListenerId: "secondary",
	}))
	if err == nil || connect.CodeOf(err) != connect.CodeAlreadyExists {
		t.Fatalf("claim conflict error = %v, want already-exists", err)
	}
	got, getErr := store.GetServer(ctx, "beta")
	if getErr != nil {
		t.Fatal(getErr)
	}
	if got.ProxyHostname != "beta.example.com" || got.ProxyListenerID != "secondary" {
		t.Fatalf("refused claim changed beta = %q/%q", got.ProxyHostname, got.ProxyListenerID)
	}
}

func TestRoutingClaimErrorMapping(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want connect.Code
	}{
		{name: "hostname conflict", err: fmt.Errorf("%w: play.example.com", storage.ErrRoutingHostnameConflict), want: connect.CodeAlreadyExists},
		{name: "missing server", err: storage.ErrServerNotFound, want: connect.CodeNotFound},
		{name: "moved baseline", err: fmt.Errorf("%w: expected", storage.ErrRoutingClaimMoved), want: connect.CodeFailedPrecondition},
		{name: "other", err: errors.New("database unavailable"), want: connect.CodeInternal},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := routingClaimError(tt.err)
			if connect.CodeOf(got) != tt.want {
				t.Fatalf("routingClaimError() code = %s, want %s", connect.CodeOf(got), tt.want)
			}
		})
	}
}

// TestRoutingRecreationWritesDoNotClobberLaterClaim simulates a routing claim
// made after this request's claim and proves both the recreation recovery write
// and the completion write leave it intact. Both are narrow column updates, not
// whole-row saves.
func TestRoutingRecreationWritesDoNotClobberLaterClaim(t *testing.T) {
	store := setupTestStore(t)
	defer func() { _ = store.Close() }()
	ctx := context.Background()

	server := &storage.Server{
		ID: "alpha", Name: "alpha", NodeID: "node", ModLoader: storage.ModLoaderVanilla,
		MCVersion: "1.21.1", Status: storage.StatusStopped,
		Port: 25565, Memory: 1024, DataPath: t.TempDir(),
		ProxyHostname: "old.example.com", ProxyListenerID: "primary",
	}
	if err := store.CreateServer(ctx, server); err != nil {
		t.Fatal(err)
	}

	claimed, err := store.ClaimServerRouting(ctx, "alpha", "new.example.com", "secondary", "old.example.com", "primary")
	if err != nil {
		t.Fatal(err)
	}
	later, err := store.ClaimServerRouting(ctx, "alpha", "later.example.com", "secondary", claimed.ProxyHostname, claimed.ProxyListenerID)
	if err != nil {
		t.Fatal(err)
	}

	// This request still holds its pre-later snapshot while recreation records
	// its recovery state and then the completion status.
	stale := &storage.Server{
		ID: "alpha", ContainerID: "replacement-container", Status: storage.StatusError,
		ProxyHostname: claimed.ProxyHostname, ProxyListenerID: claimed.ProxyListenerID,
	}
	recreateErr := errors.New("replacement failed")
	if _, err := serverruntime.Recreate(ctx, store, configRecreatorFake{
		result: &docker.RecreateContainerResult{NewContainerID: "replacement-container"},
		err:    recreateErr,
	}, stale, &storage.ServerConfig{}); !errors.Is(err, recreateErr) {
		t.Fatalf("recreate error = %v, want %v", err, recreateErr)
	}
	if err := store.UpdateServerStatus(ctx, "alpha", storage.StatusRunning); err != nil {
		t.Fatal(err)
	}

	got, err := store.GetServer(ctx, "alpha")
	if err != nil {
		t.Fatal(err)
	}
	if got.ProxyHostname != later.ProxyHostname || got.ProxyListenerID != later.ProxyListenerID {
		t.Fatalf("later claim was clobbered: got %q/%q, want %q/%q",
			got.ProxyHostname, got.ProxyListenerID, later.ProxyHostname, later.ProxyListenerID)
	}
	if got.ContainerID != "replacement-container" || got.Status != storage.StatusRunning {
		t.Fatalf("narrow writes did not persist recreation state: %+v", got)
	}
}

// TestUpdateServerRoutingRestoresPriorRoutingWhenRecreationFailsDefinitely
// drives the real RPC through a fake Docker daemon that refuses the preflight
// inspect. The original container identity is retained, so the failure is
// definite and the pre-claim routing must be restored.
func TestUpdateServerRoutingRestoresPriorRoutingWhenRecreationFailsDefinitely(t *testing.T) {
	store := setupTestStore(t)
	defer func() { _ = store.Close() }()
	ctx := context.Background()
	log := logger.New()

	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/_ping":
			w.Header().Set("Api-Version", "1.45")
			w.Header().Set("Ostype", "linux")
		case strings.Contains(r.URL.Path, "/images/") && strings.HasSuffix(r.URL.Path, "/json"):
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"Id":"sha256:fixture"}`))
		case strings.HasSuffix(r.URL.Path, "/containers/original/json"):
			http.Error(w, `{"message":"daemon temporarily unavailable"}`, http.StatusInternalServerError)
		default:
			http.NotFound(w, r)
		}
	}))
	defer api.Close()

	client, err := docker.NewClient(strings.Replace(api.URL, "http://", "tcp://", 1), log)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = client.Close() }()
	pool := docker.NewClientPool(store, client, log)
	pool.RegisterClient("node", client)

	server := &storage.Server{
		ID: "alpha", Name: "alpha", NodeID: "node", ModLoader: storage.ModLoaderVanilla,
		MCVersion: "1.21.1", Status: storage.StatusRunning,
		Port: 25565, Memory: 1024, DataPath: t.TempDir(),
		ContainerID: "original", ProxyHostname: "old.example.com", ProxyListenerID: "primary",
	}
	if err := store.CreateServer(ctx, server); err != nil {
		t.Fatal(err)
	}

	svc := NewProxyService(store, client, pool, nil, &config.Config{}, nil, log, serverruntime.NewAdmissionCoordinator())
	if _, err := svc.UpdateServerRouting(ctx, connect.NewRequest(&v1.UpdateServerRoutingRequest{
		ServerId:        "alpha",
		ProxyHostname:   "new.example.com",
		ProxyListenerId: "secondary",
	})); err == nil {
		t.Fatal("UpdateServerRouting() reported success after a definite recreation failure")
	}

	got, err := store.GetServer(ctx, "alpha")
	if err != nil {
		t.Fatal(err)
	}
	if got.ProxyHostname != "old.example.com" || got.ProxyListenerID != "primary" {
		t.Fatalf("prior routing was not restored: %q/%q", got.ProxyHostname, got.ProxyListenerID)
	}
	if got.ContainerID != "original" || got.Status != storage.StatusError {
		t.Fatalf("definite failure recovery state = container %q status %q", got.ContainerID, got.Status)
	}
}
