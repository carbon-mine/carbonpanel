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
	"carbonmine.dev/panel/internal/config"
	"carbonmine.dev/panel/internal/db"
	"carbonmine.dev/panel/internal/operation"
	"carbonmine.dev/panel/internal/platform/logger"
	"connectrpc.com/connect"
	"github.com/stretchr/testify/require"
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
			_, err = svc.DeleteServer(ctx, connect.NewRequest(&v1.DeleteServerRequest{Id: serverID}))
			require.Equal(t, connect.CodeAborted, connect.CodeOf(err))
			requireDisposition(t, svc, serverID, db.DispositionDelete, db.DispositionPending, world)
			require.FileExists(t, marker)
		})
	}
}
