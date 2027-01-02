// SPDX-License-Identifier: MPL-2.0
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.

package services

import (
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"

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
	err = lease.with(func(playeradapters.Adapter) error {
		svc.Stop()
		svc.Start()
		checkInactive()
		if _, err := source.List(ctx); err == nil {
			t.Error("stopped service admitted a lease on a retired adapter")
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
