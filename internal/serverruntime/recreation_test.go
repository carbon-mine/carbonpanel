// SPDX-License-Identifier: MPL-2.0
package serverruntime

import (
	"context"
	"errors"
	"testing"
	"time"

	"carbonmine.dev/panel/internal/config"
	"carbonmine.dev/panel/internal/db"
	"carbonmine.dev/panel/internal/docker"
)

type recreateFunc func(context.Context, string, *db.Server, *db.ServerConfig) (*docker.RecreateContainerResult, error)

func (f recreateFunc) RecreateContainer(ctx context.Context, id string, server *db.Server, cfg *db.ServerConfig) (*docker.RecreateContainerResult, error) {
	return f(ctx, id, server, cfg)
}

func TestRecreationPersistsObservedIdentityAfterCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	store, err := db.NewSQLiteStore(&config.Config{Database: config.DatabaseConfig{Path: ":memory:", MaxConnections: 1}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := store.Migrate(); err != nil {
		t.Fatal(err)
	}
	started := time.Now().Add(-time.Hour).Truncate(time.Second)
	server := &db.Server{ID: "server", Name: "Server", NodeID: "node", ContainerID: "old", Status: db.StatusRunning, LastStarted: &started}
	if err := store.CreateServer(ctx, server); err != nil {
		t.Fatal(err)
	}
	client := recreateFunc(func(context.Context, string, *db.Server, *db.ServerConfig) (*docker.RecreateContainerResult, error) {
		cancel()
		return &docker.RecreateContainerResult{NewContainerID: "partial"}, context.Canceled
	})
	_, err = Recreate(ctx, store, client, server, &db.ServerConfig{})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("lost cancellation: %v", err)
	}
	got, err := store.GetServer(context.Background(), server.ID)
	if err != nil || got.ContainerID != "partial" || got.Status != db.StatusError || got.LastStarted == nil || !got.LastStarted.Equal(started) {
		t.Fatalf("recovery state = %+v, error %v", got, err)
	}
}

type startFunc func(context.Context, string) error

func (f startFunc) StartContainer(ctx context.Context, id string) error {
	return f(ctx, id)
}

func newRecoveryTestStore(t *testing.T) *db.Store {
	t.Helper()
	store, err := db.NewSQLiteStore(&config.Config{Database: config.DatabaseConfig{Path: ":memory:", MaxConnections: 1}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := store.Migrate(); err != nil {
		t.Fatal(err)
	}
	return store
}

// TestFailedStartRecoveryPreservesRoutingClaim proves a failed start persists
// only its recovery status. The server snapshot was read before a routing claim
// made through the other path, so a whole-row save would restore the stale
// hostname and listener.
func TestFailedStartRecoveryPreservesRoutingClaim(t *testing.T) {
	ctx := context.Background()
	store := newRecoveryTestStore(t)
	server := &db.Server{
		ID: "server", Name: "Server", NodeID: "node", ModLoader: db.ModLoaderVanilla,
		MCVersion: "1.21.1", Status: db.StatusStopped, ContainerID: "old",
		DataPath: t.TempDir(), ProxyHostname: "old.example.com", ProxyListenerID: "primary",
	}
	if err := store.CreateServer(ctx, server); err != nil {
		t.Fatal(err)
	}
	claimed, err := store.ClaimServerRouting(ctx, server.ID, "later.example.com", "secondary", "old.example.com", "primary")
	if err != nil {
		t.Fatal(err)
	}

	startErr := errors.New("start failed")
	err = Start(ctx, store, startFunc(func(context.Context, string) error { return startErr }), server)
	if !errors.Is(err, startErr) {
		t.Fatalf("lost start failure: %v", err)
	}

	got, err := store.GetServer(ctx, server.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.ProxyHostname != claimed.ProxyHostname || got.ProxyListenerID != claimed.ProxyListenerID {
		t.Fatalf("failed start recovery clobbered routing claim: got %q/%q, want %q/%q",
			got.ProxyHostname, got.ProxyListenerID, claimed.ProxyHostname, claimed.ProxyListenerID)
	}
	if got.Status != db.StatusError {
		t.Fatalf("failed start recovery status = %q, want %q", got.Status, db.StatusError)
	}
}

// TestFailedRecreateRecoveryPreservesRoutingClaim covers the recreate path:
// the observed replacement identity and error status must be persisted, but not
// the stale routing values held by the pre-claim snapshot.
func TestFailedRecreateRecoveryPreservesRoutingClaim(t *testing.T) {
	ctx := context.Background()
	store := newRecoveryTestStore(t)
	server := &db.Server{
		ID: "server", Name: "Server", NodeID: "node", ModLoader: db.ModLoaderVanilla,
		MCVersion: "1.21.1", Status: db.StatusStopped, ContainerID: "old",
		DataPath: t.TempDir(), ProxyHostname: "old.example.com", ProxyListenerID: "primary",
	}
	if err := store.CreateServer(ctx, server); err != nil {
		t.Fatal(err)
	}
	claimed, err := store.ClaimServerRouting(ctx, server.ID, "later.example.com", "secondary", "old.example.com", "primary")
	if err != nil {
		t.Fatal(err)
	}

	recreateErr := errors.New("replacement failed")
	client := recreateFunc(func(context.Context, string, *db.Server, *db.ServerConfig) (*docker.RecreateContainerResult, error) {
		return &docker.RecreateContainerResult{NewContainerID: "replacement"}, recreateErr
	})
	if _, err := Recreate(ctx, store, client, server, &db.ServerConfig{}); !errors.Is(err, recreateErr) {
		t.Fatalf("lost recreation failure: %v", err)
	}

	got, err := store.GetServer(ctx, server.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.ProxyHostname != claimed.ProxyHostname || got.ProxyListenerID != claimed.ProxyListenerID {
		t.Fatalf("failed recreate recovery clobbered routing claim: got %q/%q, want %q/%q",
			got.ProxyHostname, got.ProxyListenerID, claimed.ProxyHostname, claimed.ProxyListenerID)
	}
	if got.ContainerID != "replacement" || got.Status != db.StatusError {
		t.Fatalf("recreation recovery state = %+v, want replacement/error", got)
	}
}

// TestSuccessfulRecreatePreservesStatusAndRoutingClaim covers the success path:
// a replacement owns only the container identity, so it must not persist the
// stale pre-replace status held by the caller's snapshot. Otherwise a status or
// routing claim written while Docker was replacing the container is rolled back.
func TestSuccessfulRecreatePreservesStatusAndRoutingClaim(t *testing.T) {
	ctx := context.Background()
	store := newRecoveryTestStore(t)
	server := &db.Server{
		ID: "server", Name: "Server", NodeID: "node", ModLoader: db.ModLoaderVanilla,
		MCVersion: "1.21.1", Status: db.StatusStopped, ContainerID: "old",
		DataPath: t.TempDir(), ProxyHostname: "old.example.com", ProxyListenerID: "primary",
	}
	if err := store.CreateServer(ctx, server); err != nil {
		t.Fatal(err)
	}
	var claimed *db.Server
	client := recreateFunc(func(ctx context.Context, _ string, _ *db.Server, _ *db.ServerConfig) (*docker.RecreateContainerResult, error) {
		var err error
		claimed, err = store.ClaimServerRouting(ctx, server.ID, "later.example.com", "secondary", "old.example.com", "primary")
		if err != nil {
			return nil, err
		}
		if err := store.UpdateServerStatus(ctx, server.ID, db.StatusRunning); err != nil {
			return nil, err
		}
		return &docker.RecreateContainerResult{NewContainerID: "replacement", WasRunning: true}, nil
	})
	if _, err := Recreate(ctx, store, client, server, &db.ServerConfig{}); err != nil {
		t.Fatalf("successful recreate failed: %v", err)
	}

	got, err := store.GetServer(ctx, server.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.ProxyHostname != claimed.ProxyHostname || got.ProxyListenerID != claimed.ProxyListenerID {
		t.Fatalf("successful recreate clobbered routing claim: got %q/%q, want %q/%q",
			got.ProxyHostname, got.ProxyListenerID, claimed.ProxyHostname, claimed.ProxyListenerID)
	}
	if got.Status != db.StatusRunning {
		t.Fatalf("successful recreate wrote stale status %q, want %q", got.Status, db.StatusRunning)
	}
	if got.ContainerID != "replacement" {
		t.Fatalf("successful recreate container ID = %q, want replacement", got.ContainerID)
	}
}

func TestRecreationReturnsBothDockerAndPersistenceFailures(t *testing.T) {
	store, err := db.NewSQLiteStore(&config.Config{Database: config.DatabaseConfig{Path: ":memory:", MaxConnections: 1}})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	dockerErr := errors.New("replacement failed")
	client := recreateFunc(func(context.Context, string, *db.Server, *db.ServerConfig) (*docker.RecreateContainerResult, error) {
		return &docker.RecreateContainerResult{NewContainerID: "partial"}, dockerErr
	})
	_, err = Recreate(context.Background(), store, client, &db.Server{ID: "server"}, &db.ServerConfig{})
	if !errors.Is(err, dockerErr) || err == dockerErr {
		t.Fatalf("expected joined Docker and persistence errors, got %v", err)
	}
}
