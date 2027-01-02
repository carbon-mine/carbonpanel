// SPDX-License-Identifier: MPL-2.0
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.

package staging

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	storage "carbonmine.dev/panel/internal/db"
	"carbonmine.dev/panel/internal/module"
	"carbonmine.dev/panel/internal/operation"
	"github.com/stretchr/testify/require"
)

// Every sentinel a lifecycle or data-path holder returns must stay classified
// as an intentional hold. The active-operation sentinel is the one a retained
// batch sees on the next due tick: BeginServerOperation refuses the new journal
// row while the earlier uncertain publication still owns the server lock.
func TestLockHeldRecognisesHeldSentinels(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		held bool
	}{
		{name: "nil", err: nil, held: false},
		{name: "lifecycle in progress", err: operation.ErrInProgress, held: true},
		{name: "module archive export", err: module.ErrModuleArchiveExport, held: true},
		{name: "staged publication", err: module.ErrStagedPublication, held: true},
		{name: "server data write", err: module.ErrServerDataWrite, held: true},
		{
			name: "active server operation wrapped by the journal",
			err:  fmt.Errorf("record %s intent: %w", "apply-batch", storage.ErrActiveOperation),
			held: true,
		},
		{name: "unique constraint fallback", err: errors.New("UNIQUE constraint failed: server_operations.active_server"), held: true},
		{name: "unrelated failure", err: errors.New("container runtime unavailable"), held: false},
		{name: "unrelated failure mentioning active operation", err: errors.New("active operation note could not be written"), held: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.held, lockHeld(tc.err))
		})
	}
}

// A batch retained by its own active journal lock is already handled: the next
// due tick must leave it alone without reporting an apply error, and must not
// republish. Before the owner of the lock is resolved this tick failed.
func TestSweepTreatsRetainedActiveOperationAsIntentionalHold(t *testing.T) {
	ctx := context.Background()
	store, data := newStageStore(t)
	server, batch, _ := seededPublicBatch(t, ctx, store, data, "retained-lock", "old")

	// The publisher may have been accepted: the batch, snapshot and journal
	// lock are retained for identity reconciliation.
	err := ApplyBatch(ctx, store, nil, server, *batch, func(context.Context, *storage.Server, Plan) error {
		return UncertainPublishError(errors.New("docker request timed out after the replacement may have been accepted"))
	})
	require.Error(t, err)
	require.True(t, IsUncertainPublish(err))
	active, err := store.ListActiveServerOperations(ctx)
	require.NoError(t, err)
	require.Len(t, active, 1)
	require.Equal(t, storage.ServerOperationExecuting, active[0].Phase)

	publishes := 0
	sweepErr := Sweep(ctx, store, nil, time.Now(), nil, func(context.Context, *storage.Server, Plan) error {
		publishes++
		return nil
	})
	require.NoError(t, sweepErr, "a retained batch lock is an intentional hold, not an apply failure")
	require.Zero(t, publishes, "the retained journal lock prevents a blind retry")

	active, err = store.ListActiveServerOperations(ctx)
	require.NoError(t, err)
	require.Len(t, active, 1, "the sweep leaves the lifecycle lock for recovery")
	require.Equal(t, storage.ServerOperationExecuting, active[0].Phase)
}
