// SPDX-License-Identifier: MPL-2.0
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.

package docker

import (
	"context"
	"testing"

	"carbonmine.dev/panel/internal/config"
	"carbonmine.dev/panel/internal/db"
	"github.com/stretchr/testify/require"
)

// TestDeepSleepWakePreservesRoutingClaim proves a deep-sleep wake persists only
// the state it established (running plus the start time). A routing claim made
// while Docker was starting the container must survive the wake save.
func TestDeepSleepWakePreservesRoutingClaim(t *testing.T) {
	ctx := context.Background()
	store, err := db.NewSQLiteStore(&config.Config{Database: config.DatabaseConfig{
		Path: ":memory:", AutoMigrate: true, MaxConnections: 1,
	}})
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })
	require.NoError(t, store.Migrate())

	server := &db.Server{
		ID: "wake-claim", Name: "Wake Claim", ContainerID: "cnt-wake",
		Status: db.StatusDeepSleep, ProxyHostname: "old.example.com", ProxyListenerID: "primary",
	}
	require.NoError(t, store.CreateServer(ctx, server))

	controller := newMockSleepController()
	controller.status["cnt-wake"] = db.StatusStopped

	var claimed *db.Server
	var claimErr error
	controller.startHook = func(containerID string) {
		claimed, claimErr = store.ClaimServerRouting(ctx, server.ID, "later.example.com", "secondary", "old.example.com", "primary")
		controller.status[containerID] = db.StatusRunning
	}

	mgr := newTestDeepSleepManager(controller, store, nil, nil, nil)
	require.NoError(t, mgr.WakeServer(ctx, server.ID))
	require.NoError(t, claimErr)
	require.NotNil(t, claimed)

	got, err := store.GetServer(ctx, server.ID)
	require.NoError(t, err)
	require.Equal(t, claimed.ProxyHostname, got.ProxyHostname, "deep-sleep wake clobbered the routing hostname")
	require.Equal(t, claimed.ProxyListenerID, got.ProxyListenerID, "deep-sleep wake clobbered the routing listener")
	require.Equal(t, db.StatusRunning, got.Status)
	require.NotNil(t, got.LastStarted)
}
