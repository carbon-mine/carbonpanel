// SPDX-License-Identifier: MPL-2.0
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.

package operation

import (
	"context"
	"errors"
	"testing"

	"carbonmine.dev/panel/internal/db"
	"carbonmine.dev/panel/internal/platform/logger"
	"github.com/stretchr/testify/require"
)

func TestRunShutdownStopRefusesUnrecordedAttempt(t *testing.T) {
	store := openJournalStore(t)
	// Reject only a write that enters executing with the marker. Two separate
	// writes would bypass this refusal and dispatch the mutation.
	require.NoError(t, store.DB().Exec(`CREATE TRIGGER reject_shutdown_attempt BEFORE UPDATE ON server_operations
		WHEN NEW.phase = 'executing' AND OLD.phase = 'prepared' AND NEW.last_error <> ''
		BEGIN SELECT RAISE(ABORT, 'shutdown attempt rejected'); END`).Error)
	ctx := t.Context()
	server := &db.Server{ID: "world", ContainerID: "recorded"}
	outcome, err := RunShutdownStop(ctx, store, logger.New(), server, func(context.Context) (bool, error) {
		t.Fatal("stop ran without a durable shutdown marker")
		return false, nil
	})
	require.ErrorContains(t, err, "shutdown attempt rejected")
	op, err := store.GetServerOperation(ctx, outcome.OperationID)
	require.NoError(t, err)
	require.Equal(t, db.ServerOperationFailed, op.Phase)
	require.Nil(t, op.ActiveServer)
}

type lostShutdownNote struct {
	Journal
	attempted string
}

func (s *lostShutdownNote) NoteActiveServerOperation(_ context.Context, id, _ string) error {
	s.attempted = id
	return errors.New("note write failed")
}

func TestRunShutdownStopRetainsLockUntilRecordedExit(t *testing.T) {
	for _, interruption := range []string{"crash during stop", "lost uncertainty note"} {
		t.Run(interruption, func(t *testing.T) {
			ctx, log := t.Context(), logger.New()
			f := newShutdownStop(t, `{"Id":"recorded","State":{"Status":"running","Running":true}}`, recordedExit)
			// Settle the fixture's previous stop so this attempt owns a fresh row.
			require.NoError(t, f.store.ResolveServerOperation(ctx, f.id, "previous attempt resolved"))
			server, err := f.store.GetServer(ctx, "world")
			require.NoError(t, err)
			if interruption == "crash during stop" {
				require.PanicsWithValue(t, interruption, func() {
					_, _ = RunShutdownStop(ctx, f.store, log, server, func(context.Context) (bool, error) {
						panic(interruption)
					})
				})
			} else {
				store := &lostShutdownNote{Journal: f.store}
				lost := errors.New("stop reply lost")
				outcome, err := RunShutdownStop(ctx, store, log, server, func(context.Context) (bool, error) {
					return true, lost
				})
				require.ErrorIs(t, err, lost)
				require.Equal(t, string(OutcomeUnknown), outcome.Outcome)
				require.Equal(t, outcome.OperationID, store.attempted)
			}

			active, err := f.store.ListActiveServerOperations(ctx)
			require.NoError(t, err)
			require.Len(t, active, 1)
			f.id = active[0].ID
			require.Contains(t, active[0].LastError, UncertainOutcomeMarker)
			summary, err := RecoverInterrupted(ctx, f.store, f.observer, log)
			require.NoError(t, err)
			require.Equal(t, []string{f.id}, summary.ReviewIDs)
			f.held(t)
			summary, err = RecoverInterrupted(ctx, f.store, f.observer, log)
			require.NoError(t, err)
			require.Equal(t, 1, summary.Recovered)
			require.Equal(t, int32(2), f.inspects.Load())
			require.Zero(t, f.lists.Load())
			op, err := f.store.GetServerOperation(ctx, f.id)
			require.NoError(t, err)
			require.Nil(t, op.ActiveServer)
		})
	}
}

func TestRunJournaledOutcomeDoesNotPremarkOrdinaryStop(t *testing.T) {
	ctx, store := t.Context(), openJournalStore(t)
	server := &db.Server{ID: "world", ContainerID: "recorded"}
	_, err := RunJournaledOutcome(ctx, store, logger.New(), server, "stop", "", "", func(ctx context.Context) (bool, error) {
		active, err := store.ListActiveServerOperations(ctx)
		require.NoError(t, err)
		require.Len(t, active, 1)
		require.Equal(t, db.ServerOperationExecuting, active[0].Phase)
		require.Empty(t, active[0].LastError)
		return false, nil
	})
	require.NoError(t, err)
}
