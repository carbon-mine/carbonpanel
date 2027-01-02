// SPDX-License-Identifier: MPL-2.0
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.

package scheduler

import (
	"context"
	"sync"
	"testing"
	"time"

	"carbonmine.dev/panel/internal/db"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

// TestBootStartPausedContainerPreservesRoutingClaim covers the paused branch of
// StartServerForBoot: an unpause must not save the pre-boot snapshot (including
// the stale last_started and routing identity) over a claim made meanwhile.
func TestBootStartPausedContainerPreservesRoutingClaim(t *testing.T) {
	ctx := context.Background()
	api := &lifecycleClaimAPI{inspectPaused: true}
	s, store := newLifecycleClaimScheduler(t, api)
	server := newLifecycleClaimServer(t, store, "boot-start-paused")
	oldStart := time.Now().Add(-2 * time.Hour).Truncate(time.Second)
	require.NoError(t, store.UpdateServerFields(ctx, server.ID, map[string]interface{}{
		"status":       db.StatusPaused,
		"last_started": oldStart,
	}))

	var claimed *db.Server
	var claimErr error
	api.onUnpause = func() {
		claimed, claimErr = store.ClaimServerRouting(ctx, server.ID, "later.example.com", "secondary", "old.example.com", "primary")
	}

	require.NoError(t, s.StartServerForBoot(ctx, server))
	require.NoError(t, claimErr)

	got := requireRoutingPreserved(t, store, server.ID, claimed, "paused boot start clobbered the routing claim")
	require.Equal(t, db.StatusStarting, got.Status)
	require.Equal(t, "original", got.ContainerID)
	require.NotNil(t, got.LastStarted)
	require.True(t, got.LastStarted.Equal(oldStart),
		"paused boot start rewrote last_started from the pre-boot snapshot")
}

// TestBootStartSkipBranchDoesNotWrite covers the running/unhealthy branch of
// StartServerForBoot: when the live container already matches the caller
// snapshot the path must issue no server update at all. The comparison trusts
// the caller's snapshot by design; a status changed in the DB after load is
// left for the reconciler rather than guessed from the container state.
func TestBootStartSkipBranchDoesNotWrite(t *testing.T) {
	ctx := context.Background()
	api := &lifecycleClaimAPI{inspectRunning: true}
	s, store := newLifecycleClaimScheduler(t, api)
	server := newLifecycleClaimServer(t, store, "boot-start-skip")
	require.NoError(t, store.UpdateServerFields(ctx, server.ID, map[string]interface{}{
		"status": db.StatusRunning,
	}))
	server.Status = db.StatusRunning

	var mu sync.Mutex
	writes := 0
	require.NoError(t, store.DB().Callback().Update().Before("gorm:update").Register(
		"fixture:count-boot-skip-writes",
		func(tx *gorm.DB) {
			if tx.Statement.Schema == nil || tx.Statement.Schema.Table != "servers" {
				return
			}
			mu.Lock()
			writes++
			mu.Unlock()
		},
	))

	require.NoError(t, s.StartServerForBoot(ctx, server))
	mu.Lock()
	defer mu.Unlock()
	require.Zero(t, writes, "boot skip wrote an unchanged server row")
}

// TestScheduledStopPreservesRoutingClaim covers both executeStopTask writes: a
// routing claim that lands after the task loaded its snapshot must survive the
// stopping status save and the container-missing completion.
func TestScheduledStopPreservesRoutingClaim(t *testing.T) {
	ctx := context.Background()
	api := &lifecycleClaimAPI{stopNotFound: true}
	s, store := newLifecycleClaimScheduler(t, api)
	server := newLifecycleClaimServer(t, store, "scheduled-stop")
	require.NoError(t, store.UpdateServerFields(ctx, server.ID, map[string]interface{}{
		"status": db.StatusRunning,
	}))
	server.Status = db.StatusRunning

	claimed, err := store.ClaimServerRouting(ctx, server.ID, "later.example.com", "secondary", "old.example.com", "primary")
	require.NoError(t, err)

	msg, err := s.executeStopTask(ctx, server, nil)
	require.NoError(t, err)
	require.Equal(t, "container not found, marked as stopped", msg)

	got := requireRoutingPreserved(t, store, server.ID, claimed, "scheduled stop clobbered the routing claim")
	require.Equal(t, db.StatusStopped, got.Status)
	require.Equal(t, "", got.ContainerID)
}

// TestScheduledBackupRestartPreservesRoutingClaim covers startServerAfterBackup:
// the restart after archiving owns only status and last_started, so a claim made
// while Docker starts the container survives.
func TestScheduledBackupRestartPreservesRoutingClaim(t *testing.T) {
	ctx := context.Background()
	api := &lifecycleClaimAPI{}
	s, store := newLifecycleClaimScheduler(t, api)
	server := newLifecycleClaimServer(t, store, "backup-restart")
	require.NoError(t, store.UpdateServerFields(ctx, server.ID, map[string]interface{}{
		"status": db.StatusStopped,
	}))
	server.Status = db.StatusStopped
	oldStart := time.Now().Add(-3 * time.Hour).Truncate(time.Second)
	require.NoError(t, store.UpdateServerFields(ctx, server.ID, map[string]interface{}{
		"last_started": oldStart,
	}))

	var claimed *db.Server
	var claimErr error
	api.onStart = func() {
		claimed, claimErr = store.ClaimServerRouting(ctx, server.ID, "later.example.com", "secondary", "old.example.com", "primary")
	}

	require.NoError(t, s.startServerAfterBackup(ctx, server))
	require.NoError(t, claimErr)

	got := requireRoutingPreserved(t, store, server.ID, claimed, "backup restart clobbered the routing claim")
	require.Equal(t, db.StatusStarting, got.Status)
	require.NotNil(t, got.LastStarted)
	require.True(t, got.LastStarted.After(oldStart), "backup restart must record the start time it established")
	require.Equal(t, "original", got.ContainerID)
}
