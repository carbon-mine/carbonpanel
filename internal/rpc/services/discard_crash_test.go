// SPDX-License-Identifier: MPL-2.0
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.

package services

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	v1 "carbonmine.dev/panel/gen/go/carbonpanel/v1"
	storage "carbonmine.dev/panel/internal/db"
	"carbonmine.dev/panel/internal/nodestorage"
	"carbonmine.dev/panel/internal/operation"
	"carbonmine.dev/panel/internal/platform/logger"
	"carbonmine.dev/panel/internal/staging"
	"connectrpc.com/connect"
	"github.com/stretchr/testify/require"
)

// simulatedCrash is the panic value the accessor injects at a crash boundary.
// The discard journal row is left active because RunJournaledOutcome never
// records an outcome for a panic.
type simulatedCrash struct{ where string }

// discardCrashTransport opens the fixture's real data directory through a
// transport-only node view and stops the process at a chosen storage step.
type discardCrashTransport struct {
	root            string
	onOpen          func()
	beforeRemoveAll func(nodestorage.Accessor, string)
}

func (t *discardCrashTransport) Open(context.Context, nodestorage.NodeInfo, string) (nodestorage.Accessor, error) {
	if t.onOpen != nil {
		t.onOpen()
	}
	acc, err := nodestorage.NewLocal(t.root)
	if err != nil {
		return nil, err
	}
	return &discardCrashAccessor{Accessor: acc, beforeRemoveAll: t.beforeRemoveAll}, nil
}

type discardCrashAccessor struct {
	nodestorage.Accessor
	beforeRemoveAll func(nodestorage.Accessor, string)
}

func (a *discardCrashAccessor) RemoveAll(rel string) error {
	if a.beforeRemoveAll != nil {
		a.beforeRemoveAll(a.Accessor, rel)
	}
	return a.Accessor.RemoveAll(rel)
}

// strictDiscardObserver fails the test if generic startup recovery observes the
// container for a staged discard instead of leaving the lock for batch
// reconciliation.
type strictDiscardObserver struct{}

func (strictDiscardObserver) Observe(context.Context, string, string) (operation.Observed, error) {
	panic("operation recovery must not observe a staged discard")
}

func newDiscardCrashFixture(t *testing.T) (*ConfigService, *storage.Store, *storage.Server, string, *discardCrashTransport) {
	t.Helper()
	ctx := context.Background()
	svc, store := setupConfigTestService(t)
	data := t.TempDir()
	server := &storage.Server{
		ID:       "discard-crash",
		Name:     "discard-crash",
		DataPath: data,
		Status:   storage.StatusStopped,
		NodeID:   "discard-crash-node",
	}
	require.NoError(t, store.CreateNode(ctx, &storage.Node{
		ID:          "discard-crash-node",
		Name:        "discard-crash-node",
		Host:        "tcp://127.0.0.1:2375",
		Enabled:     true,
		StorageRoot: filepath.Join(t.TempDir(), "node-only-root"),
	}))
	require.NoError(t, store.CreateServer(ctx, server))
	transport := &discardCrashTransport{root: data}
	svc.SetStorageResolver(nodestorage.NewResolver(transport))
	return svc, store, server, data, transport
}

func stageDiscardCrashBatch(t *testing.T, ctx context.Context, svc *ConfigService, store *storage.Store, server *storage.Server) (replaceID, deleteID string) {
	t.Helper()
	require.NoError(t, os.WriteFile(filepath.Join(server.DataPath, "keep.txt"), []byte("keep"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(server.DataPath, "live.txt"), []byte("live"), 0o644))
	replace, err := stageContentBytes(ctx, store, server, svc.storageResolver, storage.StagedKindFile, storage.StagedActionReplace, "keep.txt", "keep.txt", []byte("staged"))
	require.NoError(t, err)
	deleted, err := stageContentBytes(ctx, store, server, svc.storageResolver, storage.StagedKindFile, storage.StagedActionDelete, "live.txt", "live.txt", nil)
	require.NoError(t, err)
	return replace.ID, deleted.ID
}

func crashDiscardWholeBatch(t *testing.T, svc *ConfigService, serverID string) {
	t.Helper()
	defer func() {
		if recover() == nil {
			t.Fatal("discard completed without reaching the injected crash")
		}
	}()
	ctx := context.Background()
	batch, err := svc.store.OpenUpdateBatch(ctx, serverID)
	if err != nil || batch == nil {
		t.Fatalf("read open batch: %v", err)
	}
	_, _ = svc.DiscardUpdateBatch(ctx, connect.NewRequest(&v1.DiscardUpdateBatchRequest{
		ServerId:              serverID,
		ExpectedBatchId:       batch.ID,
		ExpectedBatchRevision: batch.Revision,
	}))
}

func requireDiscardRowsDiscarded(t *testing.T, ctx context.Context, store *storage.Store, ids ...string) {
	t.Helper()
	for _, id := range ids {
		row, err := store.GetStagedContent(ctx, id)
		require.NoError(t, err)
		require.Equal(t, storage.StagedStatusDiscarded, row.Status, "row %s must be replaced before staged bytes are removed", id)
	}
}

// recoverStagedDiscard runs the normal startup sequence: generic operation
// recovery must leave the discard lock alone, then batch reconciliation
// finishes the discard and releases it.
func recoverStagedDiscard(t *testing.T, ctx context.Context, svc *ConfigService, store *storage.Store) *storage.ServerOperation {
	t.Helper()
	summary, err := operation.RecoverInterrupted(ctx, store, strictDiscardObserver{}, logger.New())
	require.NoError(t, err)
	require.Equal(t, 1, summary.NeedsReview, "generic recovery must keep the discard lock")

	active, err := store.ListActiveServerOperations(ctx)
	require.NoError(t, err)
	require.Len(t, active, 1, "the discard lease must survive container observation")
	op := active[0]

	discards, err := staging.RecoverInterruptedDiscards(ctx, store, logger.New(), svc.storageResolver)
	require.NoError(t, err)
	require.Equal(t, 1, discards.Scanned)
	require.Equal(t, 1, discards.Reconciled)
	require.Zero(t, discards.NeedsReview)

	stored, err := store.GetServerOperation(ctx, op.ID)
	require.NoError(t, err)
	require.Equal(t, storage.ServerOperationComplete, stored.Phase)
	require.Nil(t, stored.ActiveServer, "the lease is released only after the batch is discarded")

	// A second startup pass has nothing left to reconcile.
	again, err := staging.RecoverInterruptedDiscards(ctx, store, logger.New(), svc.storageResolver)
	require.NoError(t, err)
	require.Zero(t, again.Scanned)
	return &op
}

func requireLiveFilesIntact(t *testing.T, data string) {
	t.Helper()
	live, err := os.ReadFile(filepath.Join(data, "live.txt"))
	require.NoError(t, err, "a discarded DELETE row must never remove live data")
	require.Equal(t, "live", string(live))
	keep, err := os.ReadFile(filepath.Join(data, "keep.txt"))
	require.NoError(t, err)
	require.Equal(t, "keep", string(keep))
}

// TestDiscardCrashAfterRowReplaceLeavesOrphanBytesOnly interrupts the whole
// batch discard after its rows are replaced but before any staged bytes are
// removed. Recovery must finish the byte cleanup and only then release the
// lease.
func TestDiscardCrashAfterRowReplaceLeavesOrphanBytesOnly(t *testing.T) {
	ctx := context.Background()
	svc, store, server, data, transport := newDiscardCrashFixture(t)
	replaceID, deleteID := stageDiscardCrashBatch(t, ctx, svc, store, server)
	batch, err := store.OpenUpdateBatch(ctx, server.ID)
	require.NoError(t, err)
	require.NotNil(t, batch)

	transport.onOpen = func() { panic(simulatedCrash{where: "after row replace"}) }
	crashDiscardWholeBatch(t, svc, server.ID)

	requireDiscardRowsDiscarded(t, ctx, store, replaceID, deleteID)
	closed, err := store.OpenUpdateBatch(ctx, server.ID)
	require.NoError(t, err)
	require.Nil(t, closed, "the discarded batch must be closed before bytes are removed")
	require.NotEmpty(t, stagedFiles(t, data), "the crash must leave the staged bytes for startup recovery")

	active, err := store.ListActiveServerOperations(ctx)
	require.NoError(t, err)
	require.Len(t, active, 1)
	require.Equal(t, operation.KindDiscardBatch, active[0].Kind)

	transport.onOpen = nil
	recoverStagedDiscard(t, ctx, svc, store)
	require.Empty(t, stagedFiles(t, data), "startup reconciliation removes the orphan bytes")
	require.NoError(t, staging.ApplyBatch(ctx, store, logger.New(), server, *batch, nil, svc.storageResolver))
	requireLiveFilesIntact(t, data)
}

// TestDiscardCrashAfterByteDeleteLeavesDiscardedRows interrupts the whole
// batch discard after the first staged directory is gone. The row replacement
// is already durable, so recovery is idempotent and no live file is removed.
func TestDiscardCrashAfterByteDeleteLeavesDiscardedRows(t *testing.T) {
	ctx := context.Background()
	svc, store, server, data, transport := newDiscardCrashFixture(t)
	replaceID, deleteID := stageDiscardCrashBatch(t, ctx, svc, store, server)
	batch, err := store.OpenUpdateBatch(ctx, server.ID)
	require.NoError(t, err)
	require.NotNil(t, batch)

	transport.beforeRemoveAll = func(acc nodestorage.Accessor, rel string) {
		require.NoError(t, acc.RemoveAll(rel))
		panic(simulatedCrash{where: "after byte delete"})
	}
	crashDiscardWholeBatch(t, svc, server.ID)

	requireDiscardRowsDiscarded(t, ctx, store, replaceID, deleteID)
	closed, err := store.OpenUpdateBatch(ctx, server.ID)
	require.NoError(t, err)
	require.Nil(t, closed)
	require.Empty(t, stagedFiles(t, data), "the injected crash happens after the bytes are gone")

	active, err := store.ListActiveServerOperations(ctx)
	require.NoError(t, err)
	require.Len(t, active, 1)
	require.Equal(t, operation.KindDiscardBatch, active[0].Kind)

	transport.beforeRemoveAll = nil
	recoverStagedDiscard(t, ctx, svc, store)
	require.Empty(t, stagedFiles(t, data))
	require.NoError(t, staging.ApplyBatch(ctx, store, logger.New(), server, *batch, nil, svc.storageResolver))
	requireLiveFilesIntact(t, data)
}

// TestDiscardCrashOnStagedConfigItemRecovers covers the item kind that has no
// staged bytes: a config row is discarded in place and the empty batch closes.
func TestDiscardCrashOnStagedConfigItemRecovers(t *testing.T) {
	ctx := context.Background()
	svc, store, server, _, transport := newDiscardCrashFixture(t)
	transport.onOpen = nil
	transport.beforeRemoveAll = nil
	require.NoError(t, store.DB().Create(&storage.ServerConfig{ID: server.ID, ServerID: server.ID}).Error)
	staged, err := store.StageServerConfigUpdate(ctx, server.ID, map[string]any{"motd": "later"}, storage.UpdateWindowNextRestart, nil, 0)
	require.NoError(t, err)
	_, _, err = store.BeginServerOperation(ctx, server.ID, server.NodeID, server.ContainerID, "discard-config-window", operation.KindDiscardBatch, operation.DiscardItemPayload(staged.ID))
	require.NoError(t, err)

	recoverStagedDiscard(t, ctx, svc, store)
	discarded, err := store.GetStagedConfigChange(ctx, staged.ID)
	require.NoError(t, err)
	require.Equal(t, storage.StagedStatusDiscarded, discarded.Status)
	open, err := store.OpenUpdateBatch(ctx, server.ID)
	require.NoError(t, err)
	require.Nil(t, open)
}

// TestDiscardedDeleteRowNeverRemovesLiveFile reproduces the discard crash
// window from the issue: the DELETE row is still staged when the process dies.
// Startup recovery must replace that row before the batch can be applied, and
// a discarded DELETE row must never execute a live removal.
func TestDiscardedDeleteRowNeverRemovesLiveFile(t *testing.T) {
	ctx := context.Background()
	svc, store, server, data, transport := newDiscardCrashFixture(t)
	transport.onOpen = nil
	transport.beforeRemoveAll = nil
	require.NoError(t, os.WriteFile(filepath.Join(server.DataPath, "live.txt"), []byte("live"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(server.DataPath, "keep.txt"), []byte("keep"), 0o644))
	deleted, err := stageContentBytes(ctx, store, server, svc.storageResolver, storage.StagedKindFile, storage.StagedActionDelete, "live.txt", "live.txt", nil)
	require.NoError(t, err)

	// The journal intent and the still-staged row are exactly the durable state
	// after a crash between the discard's byte step and its row replacement.
	_, _, err = store.BeginServerOperation(ctx, server.ID, server.NodeID, server.ContainerID, "discard-crash-window", operation.KindDiscardBatch, operation.DiscardItemPayload(deleted.ID))
	require.NoError(t, err)
	staged, err := store.GetStagedContent(ctx, deleted.ID)
	require.NoError(t, err)
	require.Equal(t, storage.StagedStatusStaged, staged.Status)

	recoverStagedDiscard(t, ctx, svc, store)
	discarded, err := store.GetStagedContent(ctx, deleted.ID)
	require.NoError(t, err)
	require.Equal(t, storage.StagedStatusDiscarded, discarded.Status)
	open, err := store.OpenUpdateBatch(ctx, server.ID)
	require.NoError(t, err)
	require.Nil(t, open, "the empty batch is closed after its last row is discarded")

	// A later apply must see no staged rows and leave the live file alone.
	require.NoError(t, staging.ApplyBatch(ctx, store, logger.New(), server, storage.ServerUpdateBatch{
		ID:       discarded.BatchID,
		ServerID: server.ID,
		Window:   string(storage.UpdateWindowNextRestart),
	}, nil, svc.storageResolver))
	requireLiveFilesIntact(t, data)
}
