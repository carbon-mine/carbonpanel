// SPDX-License-Identifier: MPL-2.0
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.

package services

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"connectrpc.com/connect"

	v1 "carbonmine.dev/panel/gen/go/carbonpanel/v1"
	"carbonmine.dev/panel/internal/auth"
	"carbonmine.dev/panel/internal/config"
	storage "carbonmine.dev/panel/internal/db"
	"carbonmine.dev/panel/internal/playeradapters"
)

func TestConfiguredPlayerServiceLifecycle(t *testing.T) {
	fixture := newMgmtServiceFixture(t)
	t.Setenv("CARBON_TEST_MGMT_SECRET", mgmtServiceSecret)
	server := &storage.Server{ID: "srv-1", NodeID: "default", MCVersion: "1.21.9"}
	cfg := &config.Config{Minecraft: config.MinecraftConfig{
		PlayerEndpoints: map[string]config.PlayerEndpoint{
			server.ID: {NodeID: server.NodeID, ManagementURL: fixture.url, ManagementSecretEnv: "CARBON_TEST_MGMT_SECRET"},
		},
	}}
	dir := filepath.Join(t.TempDir(), "skins")
	svc := NewUnstartedConfiguredPlayerService(nil, cfg, nil, nil, nil, nil, dir)
	t.Cleanup(svc.Stop)
	ctx := t.Context()
	const offlineUUID = "00000000-0000-0000-0000-000000000000"
	checkInactive := func() {
		t.Helper()
		if _, _, err := svc.negotiator.Negotiate(ctx, server, nil); !errors.Is(err, errPlayerServiceInactive) {
			t.Errorf("inactive negotiation: %v", err)
		}
		if _, err := svc.skins.Get(ctx, offlineUUID, "face"); !errors.Is(err, errPlayerServiceInactive) {
			t.Errorf("inactive skin fetch: %v", err)
		}
		if _, err := svc.skins.Refresh(ctx, offlineUUID, "face"); !errors.Is(err, errPlayerServiceInactive) {
			t.Errorf("inactive skin refresh: %v", err)
		}
		if _, err := svc.skins.Lookup(ctx, ""); !errors.Is(err, errPlayerServiceInactive) {
			t.Errorf("inactive identity lookup: %v", err)
		}
	}
	checkInactive()
	if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unstarted cache directory: %v", err)
	}
	svc.Start()
	cache := svc.skins.(*skinShim).cache.Load()
	if asset, err := svc.skins.Get(ctx, offlineUUID, "face"); err != nil || len(asset.Data) == 0 {
		t.Fatalf("started offline skin: %v", err)
	}
	svc.Start()
	if svc.skins.(*skinShim).cache.Load() != cache {
		t.Fatal("repeat Start replaced the cache and its janitor")
	}
	source, _, err := svc.negotiator.Negotiate(ctx, server, nil)
	if err != nil {
		t.Fatal(err)
	}
	if players, err := source.List(ctx); err != nil || len(players) != 1 {
		t.Fatalf("management roster: %v", err)
	}
	lease := source.(*refCountedSource)
	err = lease.with(func(adapter playeradapters.Adapter) error {
		svc.Stop()
		svc.Start()
		checkInactive()
		if _, err := source.List(ctx); err == nil {
			t.Error("stopped service admitted a lease on a retired adapter")
		}
		if players, err := adapter.List(ctx); err != nil || len(players) != 1 || players[0].Name != "qualplayer1" {
			t.Errorf("already leased roster after Stop: players=%v, err=%v", players, err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := lease.entry.adapter.List(ctx); err == nil {
		t.Fatal("last lease did not close the adapter")
	}
	checkInactive()
	fixture.check(t)
}

type stopOnKickAdapter struct {
	playeradapters.Adapter
	stop func()
}

func (a stopOnKickAdapter) Kick(ctx context.Context, name, reason string) error {
	// The source has acquired its lease but has not sent the mutation yet.
	a.stop()
	return a.Adapter.Kick(ctx, name, reason)
}

func TestPlayerServiceLeasedKickCompletesAcrossStop(t *testing.T) {
	fixture := newMgmtServiceFixture(t)
	svc, store, shim := newMgmtServiceFixtureService(t, fixture, "1.21.9")
	ctx := auth.WithUser(t.Context(), &auth.AuthenticatedUser{ID: "actor-1", Username: "mod"})
	server, err := store.GetServer(ctx, "srv-1")
	if err != nil {
		t.Fatal(err)
	}
	source, _, err := shim.Negotiate(ctx, server, nil)
	if err != nil {
		t.Fatal(err)
	}
	entry := source.(*refCountedSource).entry
	entry.adapter = stopOnKickAdapter{Adapter: entry.adapter, stop: svc.Stop}

	identity := seedIdentity(t, store, "qualplayer1", "f865b2ce-4755-3723-bea5-c87ecc602a4d", server.ID, time.Now())
	req := connect.NewRequest(&v1.KickPlayerRequest{
		ServerId: server.ID, IdentityKey: identity.ID, Reason: "qual kick", RequestId: "leased-kick-1",
	})
	if _, err := svc.KickPlayer(ctx, req); err != nil {
		t.Fatalf("leased kick: %v", err)
	}
	if _, _, err := shim.Negotiate(ctx, server, nil); !errors.Is(err, errPlayerServiceInactive) {
		t.Fatalf("expected service to stop during kick, got %v", err)
	}
	var row storage.PlayerModerationAction
	if err := store.DB().Where("request_id = ?", req.Msg.RequestId).First(&row).Error; err != nil {
		t.Fatal(err)
	}
	if row.Phase != storage.PlayerActionComplete {
		t.Fatalf("kick journal phase after Stop: %s", row.Phase)
	}
	if frames := fixture.recorded(); len(frames) != 1 || !strings.Contains(frames[0], `"method":"minecraft:players/kick"`) {
		t.Fatalf("expected one kick frame, got %v", frames)
	}
	fixture.check(t)
}

func TestConfiguredPlayerServiceStopBeforeStart(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "skins")
	svc := NewUnstartedConfiguredPlayerService(nil, nil, nil, nil, nil, nil, dir)
	svc.Stop()
	svc.Start()
	svc.Stop()
	if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("late Start created a cache after Stop: %v", err)
	}
}

func TestConfiguredPlayerServiceEagerConstructor(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "skins")
	svc := NewConfiguredPlayerService(nil, nil, nil, nil, nil, nil, dir)
	t.Cleanup(svc.Stop)
	if info, err := os.Stat(dir); err != nil || !info.IsDir() {
		t.Fatalf("compatibility constructor did not start the cache: %v", err)
	}
}

func TestConfiguredPlayerServiceConcurrentStartStop(t *testing.T) {
	for _, started := range []bool{false, true} {
		svc := NewUnstartedConfiguredPlayerService(nil, nil, nil, nil, nil, nil, t.TempDir())
		if started {
			svc.Start()
		}
		var calls sync.WaitGroup
		for range 8 {
			calls.Go(svc.Start)
			calls.Go(svc.Stop)
		}
		calls.Wait()
		svc.Start()
		if svc.skins.(*skinShim).cache.Load() != nil {
			t.Fatalf("a cache survived concurrent Start/Stop (started=%t)", started)
		}
	}
}
