// SPDX-License-Identifier: MPL-2.0
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.

package staging

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	storage "carbonmine.dev/panel/internal/db"
	"github.com/stretchr/testify/require"
)

func TestSweepDiscardedStageBytesClearsOnlyStagedPaths(t *testing.T) {
	ctx := context.Background()
	store, data := newStageStore(t)
	server := &storage.Server{ID: "sweep-server", Name: "sweep-server", DataPath: data, Status: storage.StatusStopped}
	require.NoError(t, store.CreateServer(ctx, server))

	staged := ".carbon-panel/staged/sweep-row/item.jar"
	require.NoError(t, os.MkdirAll(filepath.Join(data, ".carbon-panel", "staged", "sweep-row"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(data, filepath.FromSlash(staged)), []byte("staged"), 0o644))
	require.NoError(t, os.MkdirAll(filepath.Join(data, "mods"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(data, "mods", "live.jar"), []byte("live"), 0o644))
	require.NoError(t, os.MkdirAll(filepath.Join(data, ".carbon-panel", "undo", "keep"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(data, ".carbon-panel", "undo", "keep", "manifest.json"), []byte("undo"), 0o644))

	row, err := store.AddStagedContent(ctx, &storage.StagedContentChange{
		ID:         "sweep-row",
		ServerID:   server.ID,
		Kind:       storage.StagedKindFile,
		Action:     storage.StagedActionInstall,
		TargetPath: "mods/live.jar",
		StagePath:  staged,
		FileName:   "item.jar",
	})
	require.NoError(t, err)
	gone, err := store.AddStagedContent(ctx, &storage.StagedContentChange{
		ID:         "gone-row",
		ServerID:   server.ID,
		Kind:       storage.StagedKindFile,
		Action:     storage.StagedActionInstall,
		TargetPath: "mods/gone.jar",
		StagePath:  ".carbon-panel/staged/gone-row/gone.jar",
		FileName:   "gone.jar",
	})
	require.NoError(t, err)
	// A discard replaces the rows before it removes bytes. Simulate a crash
	// after the replacement and before the removal.
	require.NoError(t, store.DiscardUpdateBatchState(ctx, row.BatchID))

	summary, err := SweepDiscardedStageBytes(ctx, store, nil)
	require.NoError(t, err)
	require.Equal(t, 2, summary.Scanned)
	require.Equal(t, 2, summary.Swept)
	require.Zero(t, summary.Failed)

	if _, err := os.Stat(filepath.Join(data, ".carbon-panel", "staged", "sweep-row")); !os.IsNotExist(err) {
		t.Fatalf("staged row directory survived the sweep: %v", err)
	}
	if _, err := os.Stat(filepath.Join(data, "mods", "live.jar")); err != nil {
		t.Fatalf("sweep removed live data: %v", err)
	}
	if _, err := os.Stat(filepath.Join(data, ".carbon-panel", "undo", "keep", "manifest.json")); err != nil {
		t.Fatalf("sweep removed non-staged recovery data: %v", err)
	}

	swept, err := store.GetStagedContent(ctx, row.ID)
	require.NoError(t, err)
	require.Equal(t, storage.StagedStatusDiscarded, swept.Status)
	require.Empty(t, swept.StagePath)
	missing, err := store.GetStagedContent(ctx, gone.ID)
	require.NoError(t, err)
	require.Empty(t, missing.StagePath)
	require.Empty(t, mustListDiscardedWithBytes(t, store, ctx))
}

func TestSweepDiscardedStageBytesSkipsStillStagedRows(t *testing.T) {
	ctx := context.Background()
	store, data := newStageStore(t)
	server := &storage.Server{ID: "sweep-live", Name: "sweep-live", DataPath: data, Status: storage.StatusStopped}
	require.NoError(t, store.CreateServer(ctx, server))

	// A still-staged row is live work, not a discard leftover. Give it a real
	// staged directory and keep it in its own batch so discarding the other row
	// cannot mark it discarded.
	liveStage := ".carbon-panel/staged/live-row/item.jar"
	require.NoError(t, os.MkdirAll(filepath.Join(data, ".carbon-panel", "staged", "live-row"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(data, filepath.FromSlash(liveStage)), []byte("still staged"), 0o644))
	live, err := store.AddStagedContent(ctx, &storage.StagedContentChange{
		ID:         "live-row",
		ServerID:   server.ID,
		Kind:       storage.StagedKindFile,
		Action:     storage.StagedActionInstall,
		TargetPath: "mods/live.jar",
		StagePath:  liveStage,
		FileName:   "item.jar",
	})
	require.NoError(t, err)
	require.NoError(t, store.CloseUpdateBatch(ctx, live.BatchID, storage.UpdateBatchApplied))

	goneStage := ".carbon-panel/staged/gone-row/item.jar"
	require.NoError(t, os.MkdirAll(filepath.Join(data, ".carbon-panel", "staged", "gone-row"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(data, filepath.FromSlash(goneStage)), []byte("discarded"), 0o644))
	gone, err := store.AddStagedContent(ctx, &storage.StagedContentChange{
		ID:         "gone-row",
		ServerID:   server.ID,
		Kind:       storage.StagedKindFile,
		Action:     storage.StagedActionInstall,
		TargetPath: "mods/gone.jar",
		StagePath:  goneStage,
		FileName:   "item.jar",
	})
	require.NoError(t, err)
	require.NoError(t, store.DiscardUpdateBatchState(ctx, gone.BatchID))

	summary, err := SweepDiscardedStageBytes(ctx, store, nil)
	require.NoError(t, err)
	require.Equal(t, 1, summary.Scanned, "only the discarded row is a sweep candidate")
	require.Equal(t, 1, summary.Swept)
	require.Zero(t, summary.Failed)

	if _, err := os.Stat(filepath.Join(data, ".carbon-panel", "staged", "live-row", "item.jar")); err != nil {
		t.Fatalf("sweep removed a still-staged row's bytes: %v", err)
	}
	kept, err := store.GetStagedContent(ctx, live.ID)
	require.NoError(t, err)
	require.Equal(t, storage.StagedStatusStaged, kept.Status)
	require.Equal(t, liveStage, kept.StagePath, "a still-staged row must keep its stage path")
	swept, err := store.GetStagedContent(ctx, gone.ID)
	require.NoError(t, err)
	require.Empty(t, swept.StagePath)
	if _, err := os.Stat(filepath.Join(data, ".carbon-panel", "staged", "gone-row")); !os.IsNotExist(err) {
		t.Fatalf("discarded row directory survived the sweep: %v", err)
	}
}

func TestSweepDiscardedStageBytesIsolatesAMissingServer(t *testing.T) {
	ctx := context.Background()
	store, data := newStageStore(t)
	server := &storage.Server{ID: "valid-server", Name: "valid-server", DataPath: data, Status: storage.StatusStopped}
	require.NoError(t, store.CreateServer(ctx, server))

	validStage := ".carbon-panel/staged/valid-row/item.jar"
	require.NoError(t, os.MkdirAll(filepath.Join(data, ".carbon-panel", "staged", "valid-row"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(data, filepath.FromSlash(validStage)), []byte("discarded"), 0o644))
	valid, err := store.AddStagedContent(ctx, &storage.StagedContentChange{
		ID:         "valid-row",
		ServerID:   server.ID,
		Kind:       storage.StagedKindFile,
		Action:     storage.StagedActionInstall,
		TargetPath: "mods/valid.jar",
		StagePath:  validStage,
		FileName:   "item.jar",
	})
	require.NoError(t, err)
	require.NoError(t, store.DiscardUpdateBatchState(ctx, valid.BatchID))

	// A row whose server row is gone must fail alone; the valid row still sweeps.
	missingStage := ".carbon-panel/staged/missing-row/item.jar"
	missing, err := store.AddStagedContent(ctx, &storage.StagedContentChange{
		ID:         "missing-row",
		ServerID:   "missing-server",
		Kind:       storage.StagedKindFile,
		Action:     storage.StagedActionInstall,
		TargetPath: "mods/missing.jar",
		StagePath:  missingStage,
		FileName:   "item.jar",
	})
	require.NoError(t, err)
	require.NoError(t, store.DiscardUpdateBatchState(ctx, missing.BatchID))

	summary, err := SweepDiscardedStageBytes(ctx, store, nil)
	require.NoError(t, err)
	require.Equal(t, 2, summary.Scanned)
	require.Equal(t, 1, summary.Swept)
	require.Equal(t, 1, summary.Failed)
	require.Error(t, summary.LastFailure)

	if _, err := os.Stat(filepath.Join(data, ".carbon-panel", "staged", "valid-row")); !os.IsNotExist(err) {
		t.Fatalf("a missing server blocked the valid row's sweep: %v", err)
	}
	swept, err := store.GetStagedContent(ctx, valid.ID)
	require.NoError(t, err)
	require.Empty(t, swept.StagePath)
	kept, err := store.GetStagedContent(ctx, missing.ID)
	require.NoError(t, err)
	require.Equal(t, missingStage, kept.StagePath, "a failed row must keep its durable marker")
	require.Equal(t, storage.StagedStatusDiscarded, kept.Status)
}

func TestSweepDiscardedStageBytesKeepsFailedRowForRetry(t *testing.T) {
	ctx := context.Background()
	store, data := newStageStore(t)
	server := &storage.Server{ID: "sweep-retry", Name: "sweep-retry", DataPath: data, Status: storage.StatusStopped}
	require.NoError(t, store.CreateServer(ctx, server))

	goodStage := ".carbon-panel/staged/good-row/item.jar"
	require.NoError(t, os.MkdirAll(filepath.Join(data, ".carbon-panel", "staged", "good-row"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(data, filepath.FromSlash(goodStage)), []byte("staged"), 0o644))
	failingStage := ".carbon-panel/undo/failing-row/item.jar"
	require.NoError(t, os.MkdirAll(filepath.Join(data, ".carbon-panel", "undo", "failing-row"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(data, ".carbon-panel", "undo", "failing-row", "item.jar"), []byte("keep"), 0o644))

	failing, err := store.AddStagedContent(ctx, &storage.StagedContentChange{
		ID:         "failing-row",
		ServerID:   server.ID,
		Kind:       storage.StagedKindFile,
		Action:     storage.StagedActionInstall,
		TargetPath: "mods/failing.jar",
		StagePath:  failingStage,
		FileName:   "item.jar",
	})
	require.NoError(t, err)
	good, err := store.AddStagedContent(ctx, &storage.StagedContentChange{
		ID:         "good-row",
		ServerID:   server.ID,
		Kind:       storage.StagedKindFile,
		Action:     storage.StagedActionInstall,
		TargetPath: "mods/good.jar",
		StagePath:  goodStage,
		FileName:   "item.jar",
	})
	require.NoError(t, err)
	require.NoError(t, store.DiscardUpdateBatchState(ctx, good.BatchID))

	summary, err := SweepDiscardedStageBytes(ctx, store, nil)
	require.NoError(t, err)
	require.Equal(t, 2, summary.Scanned)
	require.Equal(t, 1, summary.Swept)
	require.Equal(t, 1, summary.Failed)
	require.Error(t, summary.LastFailure)

	kept, err := store.GetStagedContent(ctx, failing.ID)
	require.NoError(t, err)
	require.Equal(t, failingStage, kept.StagePath, "a failed removal must keep its durable marker")
	if _, err := os.Stat(filepath.Join(data, ".carbon-panel", "undo", "failing-row", "item.jar")); err != nil {
		t.Fatalf("sweep removed bytes outside the staged row: %v", err)
	}
	swept, err := store.GetStagedContent(ctx, good.ID)
	require.NoError(t, err)
	require.Empty(t, swept.StagePath)

	// The next startup resumes only the row left behind, not the swept one.
	retry, err := SweepDiscardedStageBytes(ctx, store, nil)
	require.NoError(t, err)
	require.Equal(t, 1, retry.Scanned)
	require.Zero(t, retry.Swept)
	require.Equal(t, 1, retry.Failed)
}

func mustListDiscardedWithBytes(t *testing.T, store *storage.Store, ctx context.Context) []storage.StagedContentChange {
	t.Helper()
	rows, err := store.ListDiscardedContentWithStagePath(ctx)
	require.NoError(t, err)
	return rows
}
