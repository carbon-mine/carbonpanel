// SPDX-License-Identifier: MPL-2.0
package staging

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	storage "carbonmine.dev/panel/internal/db"
	"github.com/stretchr/testify/require"
)

// PreflightStagedModules decides a staged container recreate before the
// next-restart commit touches the live tree. It must check only the staged
// modules that need a recreate, stop at the first refusal, and never mutate a
// live row or file while doing so.
func TestPreflightStagedModulesChecksOnlyRecreatesBeforeMutation(t *testing.T) {
	ctx := context.Background()
	store, data := newStageStore(t)
	server := &storage.Server{ID: "preflight", Name: "preflight", DataPath: data, Status: storage.StatusRunning}
	require.NoError(t, store.CreateServer(ctx, server))
	batchID := openBatch(t, store, server.ID, storage.UpdateWindowNextRestart, nil, 0)
	require.NoError(t, store.DB().Create(&storage.Module{
		ID: "recreate-module", Name: "extension", ServerID: server.ID, TemplateID: "tpl",
		NodeID: "local", Status: storage.ModuleStatusRunning, Config: "old", Memory: 512,
	}).Error)
	require.NoError(t, store.DB().Create(&storage.Module{
		ID: "inplace-module", Name: "baseline", ServerID: server.ID, TemplateID: "tpl",
		NodeID: "local", Status: storage.ModuleStatusRunning, Config: "old", Memory: 512,
	}).Error)
	_, err := StageModuleChange(ctx, store, server, "recreate-module", "recreate", true,
		map[string]ModuleField{"memory": {Base: 512, Value: 1024}})
	require.NoError(t, err)
	_, err = StageModuleChange(ctx, store, server, "inplace-module", "in place", false,
		map[string]ModuleField{"config": {Base: "old", Value: "new"}})
	require.NoError(t, err)
	stageFile(t, store, data, batchID, server.ID, "mod.jar", "bytes")

	var checked []string
	check := func(_ context.Context, moduleID string) error {
		checked = append(checked, moduleID)
		return nil
	}
	require.NoError(t, PreflightStagedModules(ctx, store, server, check))
	require.Equal(t, []string{"recreate-module"}, checked)

	// A nil check is the background scheduler's deferred caller check.
	require.NoError(t, PreflightStagedModules(ctx, store, server, nil))

	// The preflight is read-only: no live module fields and no live file.
	for _, moduleID := range []string{"recreate-module", "inplace-module"} {
		mod, getErr := store.GetModule(ctx, moduleID)
		require.NoError(t, getErr)
		require.Equal(t, "old", mod.Config)
		require.Equal(t, 512, mod.Memory)
	}
	require.NoFileExists(t, filepath.Join(data, "mod.jar"))
	rows, err := store.ListBatchContent(ctx, batchID)
	require.NoError(t, err)
	require.Len(t, rows, 3)

	// A refusal stops the batch before any later module is inspected.
	denial := errors.New("no elevated grant")
	require.ErrorIs(t, PreflightStagedModules(ctx, store, server, func(context.Context, string) error {
		return denial
	}), denial)
	require.FileExists(t, filepath.Join(data, ".carbon-panel", "staged", "preflight-mod.jar", "mod.jar"))
}

// A batch waiting for a clock time or an idle window is not published by an
// incidental start/restart, so the preflight must leave it alone too.
func TestPreflightStagedModulesSkipsDeferredWindows(t *testing.T) {
	ctx := context.Background()
	store, data := newStageStore(t)
	server := &storage.Server{ID: "deferred", Name: "deferred", DataPath: data, Status: storage.StatusRunning}
	require.NoError(t, store.CreateServer(ctx, server))
	when := time.Now().Add(time.Hour).UTC()
	openBatch(t, store, server.ID, storage.UpdateWindowAtTime, &when, 0)
	_, err := StageModuleChange(ctx, store, server, "deferred-module", "deferred", true,
		map[string]ModuleField{"memory": {Base: 0, Value: 512}})
	require.NoError(t, err)

	called := false
	require.NoError(t, PreflightStagedModules(ctx, store, server, func(context.Context, string) error {
		called = true
		return errors.New("deferred window must not be preflighted")
	}))
	require.False(t, called)
}

// The module undo must not depend on the request context: a canceled or timed
// out caller would otherwise leave the live row mutated and the stage row
// stuck. The file undo already runs on a bounded detached context.
func TestApplyStagedModulesUndoSurvivesCanceledRequest(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	store, data := newStageStore(t)
	server := &storage.Server{ID: "cancel", Name: "cancel", DataPath: data, Status: storage.StatusRunning}
	require.NoError(t, store.CreateServer(ctx, server))
	require.NoError(t, store.DB().Create(&storage.Module{
		ID: "cancel-module", Name: "module", ServerID: server.ID, TemplateID: "tpl",
		NodeID: "local", Status: storage.ModuleStatusRunning, Config: "old",
	}).Error)
	openBatch(t, store, server.ID, storage.UpdateWindowNextRestart, nil, 0)
	_, err := StageModuleChange(ctx, store, server, "cancel-module", "config", false,
		map[string]ModuleField{"config": {Base: "old", Value: "new"}})
	require.NoError(t, err)
	batch, err := store.OpenUpdateBatch(ctx, server.ID)
	require.NoError(t, err)
	rows, err := store.ListBatchContent(ctx, batch.ID)
	require.NoError(t, err)
	require.Len(t, rows, 1)

	// Prove the store honors a canceled context, so this test can discriminate
	// the detached recovery context from the request context.
	live, err := store.GetModule(ctx, "cancel-module")
	require.NoError(t, err)
	probe, probeErr := store.GetModule(ctx, "cancel-module")
	require.NoError(t, probeErr)
	cancel()
	probe.Config = "probe"
	if err := store.UpdateModule(ctx, probe); err == nil {
		t.Skip("store ignores a canceled context; the detached undo cannot be observed")
	}

	applyCtx, applyCancel := context.WithCancel(context.Background())
	_, undo, err := applyStagedModules(applyCtx, store, server, rows, nil)
	require.NoError(t, err)
	applied, err := store.GetModule(context.Background(), "cancel-module")
	require.NoError(t, err)
	require.Equal(t, "new", applied.Config)

	applyCancel()
	require.NoError(t, undo(), "module undo must survive a canceled request")
	restored, err := store.GetModule(context.Background(), "cancel-module")
	require.NoError(t, err)
	require.Equal(t, live.Config, restored.Config)
}
