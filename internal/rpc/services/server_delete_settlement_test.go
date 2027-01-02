// SPDX-License-Identifier: MPL-2.0
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.

package services

import (
	"context"
	"flag"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	v1 "carbonmine.dev/panel/gen/go/carbonpanel/v1"
	"carbonmine.dev/panel/internal/activity"
	"carbonmine.dev/panel/internal/config"
	"carbonmine.dev/panel/internal/db"
	"carbonmine.dev/panel/internal/operation"
	"carbonmine.dev/panel/internal/platform/logger"
	"connectrpc.com/connect"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func refuseDispositionOutcome(t *testing.T, svc *ServerService) {
	t.Helper()
	require.NoError(t, svc.store.DB().Exec(`CREATE TRIGGER refuse_outcome BEFORE UPDATE ON server_dispositions
		WHEN NEW.phase = 'data_settled' BEGIN SELECT RAISE(ABORT, 'outcome refused'); END`).Error)
}

func TestDeleteServerOutcomeWriteFailureWithoutRemovalStaysRetryable(t *testing.T) {
	for _, mode := range []string{db.DispositionKeepData, db.DispositionDetach} {
		t.Run(mode, func(t *testing.T) {
			f := newDeletionFixture(t, "kept", db.DispositionPending, true)
			marker := writeServerMarker(t, f.dataPath)
			refuseDispositionOutcome(t, f.svc)
			_, err := f.svc.DeleteServer(t.Context(), connect.NewRequest(&v1.DeleteServerRequest{
				Id: f.serverID, KeepData: mode == db.DispositionKeepData, Detach: mode == db.DispositionDetach,
			}))
			require.ErrorContains(t, err, "outcome refused")
			requireDisposition(t, f.svc, f.serverID, mode, db.DispositionPending, f.dataPath)
			require.NoError(t, f.svc.store.DB().Exec("DROP TRIGGER refuse_outcome").Error)
			finished, err := f.svc.ResumeUnsettledDispositions(t.Context())
			require.NoError(t, err)
			require.Equal(t, 1, finished)
			require.FileExists(t, marker)
			requireDisposition(t, f.svc, f.serverID, mode, db.DispositionSettled, f.dataPath)
		})
	}
}

func TestResumeUnsettledDispositionsCancelsNodeLookup(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	store, err := db.NewSQLiteStore(&config.Config{Database: config.DatabaseConfig{Path: filepath.Join(t.TempDir(), "panel.db"), AutoMigrate: true}})
	require.NoError(t, err)
	defer func() { require.NoError(t, store.Close()) }()
	svc := &ServerService{store: store, log: logger.New()}
	server := &db.Server{ID: "remote-delete", Name: "Remote", NodeID: "remote", ContainerID: "managed", DataPath: t.TempDir()}
	require.NoError(t, store.CreateNode(ctx, &db.Node{ID: "remote", Name: "Remote", Enabled: true, Host: "tcp://127.0.0.1:1"}))
	require.NoError(t, store.CreateServer(ctx, server))
	_, err = store.BeginServerDisposition(ctx, &db.ServerDisposition{ServerID: server.ID, NodeID: server.NodeID, ContainerID: server.ContainerID, DataPath: server.DataPath, Mode: db.DispositionKeepData})
	require.NoError(t, err)
	var claimed, lookup bool
	require.NoError(t, store.DB().Callback().Update().After("gorm:update").Register("test:claimed", func(tx *gorm.DB) {
		if tx.Statement.Table == "server_dispositions" {
			claimed = true
		}
	}))
	require.NoError(t, store.DB().Callback().Query().Before("gorm:query").Register("test:cancel-node", func(tx *gorm.DB) {
		if claimed && tx.Statement.Table == "nodes" && !lookup {
			lookup = true
			cancel()
			if tx.Statement.Context.Err() == nil {
				t.Error("node lookup ignored interrupted recovery")
			}
		}
	}))
	finished, err := svc.ResumeUnsettledDispositions(ctx)
	require.True(t, lookup)
	require.ErrorIs(t, err, context.Canceled)
	require.Zero(t, finished)
	requireDisposition(t, svc, server.ID, db.DispositionKeepData, db.DispositionPending, server.DataPath)
}

func TestResumeUnsettledDispositionsAfterWorldRemoval(t *testing.T) {
	const serverID = "settle-removal"
	open := func(t *testing.T, root string, migrate bool) *ServerService {
		t.Helper()
		store, err := db.NewSQLiteStore(&config.Config{Database: config.DatabaseConfig{
			Path: filepath.Join(root, "panel.db"), AutoMigrate: migrate,
		}})
		require.NoError(t, err)
		t.Cleanup(func() { require.NoError(t, store.Close()) })
		return &ServerService{store: store, log: logger.New()}
	}

	// The child runs the interrupted startup. Neither the service nor its
	// in-memory lifecycle lock survives into the second recovery pass.
	if args := flag.Args(); len(args) == 3 && args[0] == "interrupt-delete" {
		root, fault := args[1], args[2]
		require.NoError(t, os.Mkdir(root, 0o700))
		svc := open(t, root, true)
		world := filepath.Join(root, "world")
		writeServerMarker(t, world)
		server := &db.Server{ID: serverID, Name: serverID, NodeID: "local", DataPath: world}
		require.NoError(t, svc.store.CreateServer(t.Context(), server))
		_, err := svc.store.BeginServerDisposition(t.Context(), &db.ServerDisposition{
			ServerID: serverID, NodeID: server.NodeID, DataPath: world, Mode: db.DispositionDelete,
		})
		require.NoError(t, err)
		if fault != "cancel" {
			refuseDispositionOutcome(t, svc)
		}
		if fault == "outcome-and-note" {
			require.NoError(t, svc.store.DB().Exec(`CREATE TRIGGER refuse_note BEFORE UPDATE ON server_operations
				WHEN OLD.phase = 'executing' AND NEW.phase = 'executing' BEGIN SELECT RAISE(ABORT, 'note refused'); END`).Error)
		}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		svc.removeData = func(path string) error {
			require.Equal(t, world, path)
			require.NoError(t, os.RemoveAll(path))
			cancel()
			return nil
		}
		finished, err := svc.ResumeUnsettledDispositions(ctx)
		require.ErrorIs(t, err, context.Canceled)
		if fault != "cancel" {
			require.ErrorContains(t, err, "outcome refused")
			require.ErrorContains(t, err, serverID)
		}
		require.Zero(t, finished)
		require.NoDirExists(t, world)
		return
	}

	executable, err := os.Executable()
	require.NoError(t, err)
	for _, fault := range []string{"cancel", "outcome", "outcome-and-note"} {
		t.Run(fault, func(t *testing.T) {
			ctx := t.Context()
			root := filepath.Join(t.TempDir(), "fixture")
			cmd := exec.CommandContext(ctx, executable, "-test.run=^TestResumeUnsettledDispositionsAfterWorldRemoval$", "--", "interrupt-delete", root, fault)
			output, err := cmd.CombinedOutput()
			require.NoError(t, err, "%s", output)

			svc := open(t, root, false)
			require.NoError(t, svc.store.DB().Exec("DROP TRIGGER IF EXISTS refuse_outcome").Error)
			require.NoError(t, svc.store.DB().Exec("DROP TRIGGER IF EXISTS refuse_note").Error)
			world := filepath.Join(root, "world")
			marker := writeServerMarker(t, world)
			archive := addSnapshotRecord(t, svc, root, serverID, "retained", time.Hour)
			active, err := svc.store.ListActiveServerOperations(ctx)
			require.NoError(t, err)
			summary, err := operation.RecoverInterrupted(ctx, svc.store, stoppedRestoreObserver{}, svc.log)
			require.NoError(t, err)
			finished, err := svc.ResumeUnsettledDispositions(ctx)
			require.NoError(t, err)
			require.FileExists(t, marker, "recovery repeated the destructive removal")
			requireSnapshotsKept(t, svc, serverID, archive)
			if fault == "cancel" {
				require.Empty(t, active)
				require.Equal(t, 1, finished)
				_, err = svc.store.GetServer(ctx, serverID)
				require.ErrorIs(t, err, db.ErrServerNotFound)
				disp, err := svc.store.LatestServerDisposition(ctx, serverID)
				require.NoError(t, err)
				require.NotNil(t, disp)
				require.True(t, disp.WorldRemoved)
				require.Equal(t, db.DispositionSettled, disp.Phase)
				return
			}
			require.Len(t, active, 1)
			require.Equal(t, db.ServerOperationExecuting, active[0].Phase)
			if fault == "outcome" {
				require.Contains(t, active[0].LastError, operation.UncertainOutcomeMarker)
				require.Contains(t, active[0].LastError, "outcome refused")
			} else {
				require.Empty(t, active[0].LastError)
			}
			require.Equal(t, 1, summary.NeedsReview)
			require.Zero(t, finished)
			operator := NewOperationService(svc.store, svc.log)
			t.Run("diagnostics", func(t *testing.T) {
				held, err := svc.store.GetServerOperation(ctx, active[0].ID)
				require.NoError(t, err)
				require.Equal(t, db.ServerOperationExecuting, held.Phase)
				require.NotNil(t, held.ActiveServer)
				require.Equal(t, serverID, *held.ActiveServer)
				if fault == "outcome" {
					require.Equal(t, active[0].LastError, held.LastError)
					require.Equal(t, active[0].UpdatedAt, held.UpdatedAt)
				}
				got, err := operator.GetOperation(ctx, connect.NewRequest(&v1.GetOperationRequest{
					ServerId: serverID, OperationId: held.ID,
				}))
				require.NoError(t, err)
				view := got.Msg.Operation
				require.True(t, view.HoldsLock)
				require.Equal(t, string(operation.OutcomeUnknown), view.Outcome)
				require.Equal(t, string(operation.ActionResolve), view.NextAction)
				require.Equal(t, string(operation.ReasonUncertainEffect), view.ReasonCode)
				require.Contains(t, view.Reason, operation.UncertainOutcomeMarker)
				if fault == "outcome" {
					require.Contains(t, view.Reason, "outcome refused")
				}
			})
			_, err = svc.DeleteServer(ctx, connect.NewRequest(&v1.DeleteServerRequest{Id: serverID}))
			require.Equal(t, connect.CodeAborted, connect.CodeOf(err))
			requireDisposition(t, svc, serverID, db.DispositionDelete, db.DispositionPending, world)
			require.FileExists(t, marker)

			resolved, err := operator.ResolveOperation(ctx, connect.NewRequest(&v1.ResolveOperationRequest{
				ServerId: serverID, OperationId: active[0].ID, Note: "checked the replacement world",
			}))
			require.NoError(t, err)
			require.False(t, resolved.Msg.Operation.HoldsLock)
			require.Equal(t, string(operation.OutcomeUnknown), resolved.Msg.Operation.Outcome)
			finished, err = svc.ResumeUnsettledDispositions(ctx)
			require.NoError(t, err)
			require.FileExists(t, marker, "resolving the lock authorized another world removal")
			requireSnapshotsKept(t, svc, serverID, archive)
			require.Zero(t, finished)
			requireDisposition(t, svc, serverID, db.DispositionOperatorReleased, db.DispositionSettled, world)
			legacyRows, err := svc.store.ListUnsettledDispositions(ctx)
			require.NoError(t, err)
			require.Empty(t, legacyRows, "a predecessor scan must ignore the operator release fence")
			var deleteAudits int64
			require.NoError(t, svc.store.DB().Model(&db.ActivityLog{}).
				Where("subject_id = ? AND event = ?", serverID, activity.EventServerDelete).
				Count(&deleteAudits).Error)
			require.Zero(t, deleteAudits, "operator release is not a completed delete audit")

			// Only a new, explicit choice may resume deletion.
			keep := fault == "outcome-and-note"
			_, err = svc.DeleteServer(ctx, connect.NewRequest(&v1.DeleteServerRequest{Id: serverID, KeepData: keep}))
			require.NoError(t, err)
			if keep {
				require.FileExists(t, marker)
				requireDisposition(t, svc, serverID, db.DispositionKeepData, db.DispositionSettled, world)
			} else {
				require.NoFileExists(t, marker)
				requireDisposition(t, svc, serverID, db.DispositionDelete, db.DispositionSettled, world)
			}
			requireDeleteAudit(t, svc, serverID, keep, false)
			var history []db.ServerDisposition
			require.NoError(t, svc.store.DB().Where("server_id = ?", serverID).Order("created_at asc").Find(&history).Error)
			require.Len(t, history, 2)
			require.Equal(t, db.DispositionOperatorReleased, history[0].Mode)
			require.Equal(t, db.DispositionSettled, history[0].Phase)
		})
	}
}

func TestResolveOperationFencesPendingDeleteAtomically(t *testing.T) {
	ctx := t.Context()
	f := newDeletionFixture(t, "resolve-failure", db.DispositionPending, true)
	store := f.svc.store
	op := beginInterrupted(t, store, f.serverID, "delete")
	operator := NewOperationService(store, f.svc.log)
	req := connect.NewRequest(&v1.ResolveOperationRequest{ServerId: f.serverID, OperationId: op.ID})
	require.NoError(t, store.DB().Exec(`CREATE TRIGGER refuse_fence BEFORE UPDATE ON server_dispositions
		BEGIN SELECT RAISE(ABORT, 'fence refused'); END`).Error)
	_, err := operator.ResolveOperation(ctx, req)
	require.Equal(t, connect.CodeInternal, connect.CodeOf(err))
	require.ErrorIs(t, store.AssertNoServerOperation(ctx, f.serverID), db.ErrServerOperationActive)
	f.requirePhase(t, db.DispositionPending)
	require.NoError(t, store.DB().Exec("DROP TRIGGER refuse_fence").Error)
	_, err = operator.ResolveOperation(ctx, req)
	require.NoError(t, err)
	require.NoError(t, store.AssertNoServerOperation(ctx, f.serverID))
	requireDisposition(t, f.svc, f.serverID, db.DispositionOperatorReleased, db.DispositionSettled, f.dataPath)

	// A failed, explicit keep-data attempt leaves the new choice retryable.
	refuseDispositionOutcome(t, f.svc)
	_, err = f.svc.DeleteServer(ctx, connect.NewRequest(&v1.DeleteServerRequest{Id: f.serverID, KeepData: true}))
	require.ErrorContains(t, err, "outcome refused")
	requireDisposition(t, f.svc, f.serverID, db.DispositionKeepData, db.DispositionPending, f.dataPath)
}

func TestResumeUnsettledDispositionsRejectsScanBeforeResolution(t *testing.T) {
	ctx := t.Context()
	f := newDeletionFixture(t, "stale", db.DispositionPending, true)
	marker := writeServerMarker(t, f.dataPath)
	store := f.svc.store
	op := beginInterrupted(t, store, f.serverID, "delete")
	operator := NewOperationService(store, f.svc.log)
	resolved := false
	require.NoError(t, store.DB().Callback().Query().After("gorm:query").Register("test:resolve-after-scan", func(tx *gorm.DB) {
		if tx.Statement.Table == "server_dispositions" && !resolved {
			resolved = true
			_, err := operator.ResolveOperation(ctx, connect.NewRequest(&v1.ResolveOperationRequest{
				ServerId: f.serverID, OperationId: op.ID,
			}))
			require.NoError(t, err)
		}
	}))
	finished, err := f.svc.ResumeUnsettledDispositions(ctx)
	require.NoError(t, err)
	require.True(t, resolved)
	require.Zero(t, finished)
	require.FileExists(t, marker)
	require.True(t, f.serverStored(t))
	requireDisposition(t, f.svc, f.serverID, db.DispositionOperatorReleased, db.DispositionSettled, f.dataPath)
	require.NoError(t, store.AssertNoServerOperation(ctx, f.serverID))
}

func TestResolveOperationPreservesSafeDeletionRetries(t *testing.T) {
	for _, tc := range []struct{ mode, phase string }{
		{db.DispositionKeepData, db.DispositionPending},
		{db.DispositionDetach, db.DispositionPending},
		{db.DispositionDelete, db.DispositionDataSettled},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			ctx := t.Context()
			f := newDeletionFixture(t, "safe", tc.phase, true)
			marker := writeServerMarker(t, f.dataPath)
			store := f.svc.store
			require.NoError(t, store.DB().Model(&db.ServerDisposition{}).Where("server_id = ?", f.serverID).Update("mode", tc.mode).Error)
			op := beginInterrupted(t, store, f.serverID, "delete")
			operator := NewOperationService(store, f.svc.log)
			_, err := operator.ResolveOperation(ctx, connect.NewRequest(&v1.ResolveOperationRequest{
				ServerId: f.serverID, OperationId: op.ID,
			}))
			require.NoError(t, err)
			finished, err := f.svc.ResumeUnsettledDispositions(ctx)
			require.NoError(t, err)
			require.Equal(t, 1, finished)
			require.FileExists(t, marker)
			requireDisposition(t, f.svc, f.serverID, tc.mode, db.DispositionSettled, f.dataPath)
		})
	}
}

func TestDeleteServerRejectsUnknownDispositionBeforeRemoval(t *testing.T) {
	f := newDeletionFixture(t, "unknown", "malformed", true)
	marker := writeServerMarker(t, f.dataPath)
	attempted := false
	f.svc.removeData = func(string) error { attempted = true; return os.ErrPermission }
	require.Error(t, f.delete(t.Context()))
	require.False(t, attempted, "unknown phase authorized world removal")
	require.FileExists(t, marker)
	require.True(t, f.serverStored(t))
	f.requirePhase(t, "malformed")
}

func TestDeleteServerRefusesResolutionAfterDispositionClaim(t *testing.T) {
	ctx := t.Context()
	f := newDeletionFixture(t, "live-claimed", db.DispositionPending, true)
	marker := writeServerMarker(t, f.dataPath)
	store := f.svc.store
	operator := NewOperationService(store, f.svc.log)
	worlds := newWorldRPCService(t, store, t.TempDir(), &worldTestLifecycle{})
	resolved := false
	var resolveErr, worldErr error
	// The disposition claim has committed, but no world bytes are gone yet.
	f.svc.removeData = func(path string) error {
		active, err := store.ListActiveServerOperations(ctx)
		require.NoError(t, err)
		require.Len(t, active, 1)
		_, resolveErr = operator.ResolveOperation(ctx, connect.NewRequest(&v1.ResolveOperationRequest{
			ServerId: f.serverID, OperationId: active[0].ID,
		}))
		resolved = true
		_, worldErr = worlds.ResolveWorldOperation(ctx, connect.NewRequest(&v1.ResolveWorldOperationRequest{ServerId: f.serverID, OperationId: active[0].ID}))
		return os.RemoveAll(path)
	}
	deleteErr := f.delete(ctx)
	require.True(t, resolved)
	require.Equal(t, connect.CodeAborted, connect.CodeOf(resolveErr))
	require.Equal(t, connect.CodeAborted, connect.CodeOf(worldErr), "world resolution bypassed live delete")
	require.NoError(t, deleteErr)
	requireDisposition(t, f.svc, f.serverID, db.DispositionDelete, db.DispositionSettled, f.dataPath)
	require.NoFileExists(t, marker)
}

func TestDeleteServerRefusesResolutionBeforeDispositionClaim(t *testing.T) {
	ctx := t.Context()
	f := newDeletionFixture(t, "lost-owner", db.DispositionPending, true)
	marker := writeServerMarker(t, f.dataPath)
	f.svc.removeData = func(path string) error { return os.RemoveAll(path) }
	store := f.svc.store
	operator := NewOperationService(store, f.svc.log)
	resolved := false
	var resolveErr error
	// Resolve the new operation immediately after it enters executing, before
	// its callback can replace the choice that Resolve would fence. The RPC must
	// be refused by the live lifecycle transition instead of releasing the lock.
	require.NoError(t, store.DB().Callback().Update().After("gorm:commit_or_rollback_transaction").Register("test:resolve-before-claim", func(tx *gorm.DB) {
		changes, _ := tx.Statement.Dest.(map[string]any)
		if tx.Statement.Table == "server_operations" && changes["phase"] == db.ServerOperationExecuting {
			active, err := store.ListActiveServerOperations(ctx)
			require.NoError(t, err)
			require.Len(t, active, 1)
			_, resolveErr = operator.ResolveOperation(ctx, connect.NewRequest(&v1.ResolveOperationRequest{
				ServerId: f.serverID, OperationId: active[0].ID,
			}))
			resolved = true
		}
	}))
	require.NoError(t, f.delete(ctx))
	require.True(t, resolved)
	require.Equal(t, connect.CodeAborted, connect.CodeOf(resolveErr))
	requireDisposition(t, f.svc, f.serverID, db.DispositionDelete, db.DispositionSettled, f.dataPath)
	require.NoFileExists(t, marker)
}
