// SPDX-License-Identifier: MPL-2.0
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.

package db

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"carbonmine.dev/panel/internal/domain/jvmmemory"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newRuntimeTestStore(t *testing.T, serverID string) (*Store, *Server) {
	t.Helper()
	ctx := context.Background()
	store := newTestStore(t)
	t.Cleanup(func() { _ = store.Close() })
	server := &Server{
		ID:            serverID,
		Name:          "Runtime Test",
		NodeID:        "local",
		MCVersion:     "1.21.1",
		ModLoader:     ModLoaderFabric,
		LoaderVersion: "0.16.10",
		DockerImage:   "java21",
		DataPath:      t.TempDir(),
	}
	require.NoError(t, store.CreateServer(ctx, server))
	cfg := store.CreateDefaultServerConfig(serverID)
	version := "1.21.1"
	kind := string(ModLoaderFabric)
	cfg.Version = &version
	cfg.Type = &kind
	require.NoError(t, store.SaveServerConfig(ctx, cfg))
	return store, server
}

func TestStageServerRuntimeUpdateIsNextRestartOnly(t *testing.T) {
	ctx := context.Background()
	store, server := newRuntimeTestStore(t, "runtime-window")
	when := time.Now().Add(time.Hour).UTC()

	for _, window := range []UpdateWindow{UpdateWindowAtTime, UpdateWindowIdle} {
		_, err := store.StageServerRuntimeUpdateExpectingRevision(ctx, server.ID, map[string]any{
			RuntimeFieldName: "Renamed",
		}, window, &when, 5, "", 0)
		require.ErrorIs(t, err, ErrRuntimeWindowUnsupported, "window %s", window)
	}
	open, err := store.OpenUpdateBatch(ctx, server.ID)
	require.NoError(t, err)
	require.Nil(t, open, "a refused window must not create a batch")
}

func TestStageServerRuntimeUpdateMergesAndApplies(t *testing.T) {
	ctx := context.Background()
	store, server := newRuntimeTestStore(t, "runtime-apply")

	nameRow, err := store.StageServerRuntimeUpdateExpectingRevision(ctx, server.ID, map[string]any{
		RuntimeFieldName: "New Display Name",
	}, UpdateWindowNextRestart, nil, 0, "", 0)
	require.NoError(t, err)
	require.NotEmpty(t, nameRow.ID)
	require.False(t, RuntimePatchEngineChanged(map[string]any{RuntimeFieldName: "x"}))

	batch, err := store.OpenUpdateBatch(ctx, server.ID)
	require.NoError(t, err)
	require.NotNil(t, batch)
	require.Equal(t, string(UpdateWindowNextRestart), batch.Window)

	engineRow, err := store.StageServerRuntimeUpdateExpectingRevision(ctx, server.ID, map[string]any{
		RuntimeFieldMCVersion:     "1.20.6",
		RuntimeFieldModLoader:     string(ModLoaderFabric),
		RuntimeFieldLoaderVersion: "",
		RuntimeFieldDockerImage:   "java21",
	}, UpdateWindowNextRestart, nil, 0, batch.ID, batch.Revision)
	require.NoError(t, err, "unchanged loader/image values are ignored and the pin clear is explicit")
	require.Equal(t, nameRow.ID, engineRow.ID, "the one runtime item is merged instead of duplicated")

	rows, err := store.ListBatchRuntime(ctx, batch.ID)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.JSONEq(t, `{"name":"New Display Name","mc_version":"1.20.6","loader_version":""}`, rows[0].Payload)
	assert.JSONEq(t, `{"name":"Runtime Test","mc_version":"1.21.1","loader_version":"0.16.10"}`, rows[0].BasePayload,
		"base values stay the reviewed live values for every touched field")

	idempotent, err := store.StageServerRuntimeUpdateExpectingRevision(ctx, server.ID, map[string]any{
		RuntimeFieldName: "New Display Name",
	}, UpdateWindowNextRestart, nil, 0, batch.ID, batch.Revision)
	require.NoError(t, err)
	require.Equal(t, nameRow.ID, idempotent.ID)

	// Staging never writes the live row or config.
	unchanged, err := store.GetServer(ctx, server.ID)
	require.NoError(t, err)
	assert.Equal(t, "Runtime Test", unchanged.Name)
	assert.Equal(t, "1.21.1", unchanged.MCVersion)

	applied, updated, err := store.ApplyStagedRuntimeChange(ctx, rows[0].ID)
	require.NoError(t, err)
	require.Equal(t, StagedStatusApplied, applied.Status)
	require.NotNil(t, applied.AppliedAt)
	require.NotNil(t, updated)
	assert.Equal(t, "New Display Name", updated.Name)
	assert.Equal(t, "1.20.6", updated.MCVersion)
	assert.Empty(t, updated.LoaderVersion)

	live, err := store.GetServer(ctx, server.ID)
	require.NoError(t, err)
	assert.Equal(t, "New Display Name", live.Name)
	assert.Equal(t, "1.20.6", live.MCVersion)
	assert.Empty(t, live.LoaderVersion)

	cfg, err := store.GetServerConfig(ctx, server.ID)
	require.NoError(t, err)
	require.NotNil(t, cfg.Version)
	assert.Equal(t, "1.20.6", *cfg.Version, "MC version mirror follows the runtime field")
	require.NotNil(t, cfg.Type)
	assert.Equal(t, string(ModLoaderFabric), *cfg.Type)

	reverted, err := store.RevertStagedRuntimeApplyToStaged(ctx, applied.ID)
	require.NoError(t, err)
	require.Equal(t, StagedStatusStaged, reverted.Status)
	restored, err := store.GetServer(ctx, server.ID)
	require.NoError(t, err)
	assert.Equal(t, "Runtime Test", restored.Name)
	assert.Equal(t, "1.21.1", restored.MCVersion)
	assert.Equal(t, "0.16.10", restored.LoaderVersion)
	revertedCfg, err := store.GetServerConfig(ctx, server.ID)
	require.NoError(t, err)
	require.NotNil(t, revertedCfg.Version)
	assert.Equal(t, "1.21.1", *revertedCfg.Version)
}

func TestStageServerRuntimeUpdateClearsPinWhenLoaderFamilyChanges(t *testing.T) {
	ctx := context.Background()
	store, server := newRuntimeTestStore(t, "runtime-loader-pin")

	row, err := store.StageServerRuntimeUpdateExpectingRevision(ctx, server.ID, map[string]any{
		RuntimeFieldModLoader: string(ModLoaderForge),
	}, UpdateWindowNextRestart, nil, 0, "", 0)
	require.NoError(t, err)

	rows, err := store.ListBatchRuntime(ctx, row.BatchID)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.JSONEq(t, `{"mod_loader":"forge","loader_version":""}`, rows[0].Payload,
		"the stored patch makes the family clear explicit")
	assert.JSONEq(t, `{"mod_loader":"fabric","loader_version":"0.16.10"}`, rows[0].BasePayload,
		"the base stays the reviewed live values for rollback")

	_, applied, err := store.ApplyStagedRuntimeChange(ctx, rows[0].ID)
	require.NoError(t, err)
	assert.Equal(t, ModLoaderForge, applied.ModLoader)
	assert.Empty(t, applied.LoaderVersion)

	live, err := store.GetServer(ctx, server.ID)
	require.NoError(t, err)
	assert.Equal(t, ModLoaderForge, live.ModLoader)
	assert.Empty(t, live.LoaderVersion)
}

func TestApplyStagedRuntimeChangeClearsHistoricalPinWithoutField(t *testing.T) {
	ctx := context.Background()
	store, server := newRuntimeTestStore(t, "runtime-loader-pin-historical")

	row, err := store.StageServerRuntimeUpdateExpectingRevision(ctx, server.ID, map[string]any{
		RuntimeFieldModLoader:     string(ModLoaderForge),
		RuntimeFieldLoaderVersion: "",
	}, UpdateWindowNextRestart, nil, 0, "", 0)
	require.NoError(t, err)
	// Simulate a row recorded by the older staging code: the loader changes but
	// the payload never names loader_version. Applying it must not carry the
	// historical Fabric pin into Forge.
	require.NoError(t, store.DB().Model(&StagedRuntimeChange{}).
		Where("id = ?", row.ID).Update("payload", `{"mod_loader":"forge"}`).Error)

	_, applied, err := store.ApplyStagedRuntimeChange(ctx, row.ID)
	require.NoError(t, err)
	assert.Equal(t, ModLoaderForge, applied.ModLoader)
	assert.Empty(t, applied.LoaderVersion)

	appliedRow, err := store.GetStagedRuntimeChange(ctx, row.ID)
	require.NoError(t, err)
	var payload map[string]any
	require.NoError(t, json.Unmarshal([]byte(appliedRow.Payload), &payload))
	assert.Equal(t, "", payload[RuntimeFieldLoaderVersion], "the applied row records the explicit clear")

	_, err = store.RevertStagedRuntimeApplyToStaged(ctx, row.ID)
	require.NoError(t, err, "rollback still knows the pre-apply pin it must restore")
	restored, err := store.GetServer(ctx, server.ID)
	require.NoError(t, err)
	assert.Equal(t, ModLoaderFabric, restored.ModLoader)
	assert.Equal(t, "0.16.10", restored.LoaderVersion)
}

func TestStageServerRuntimeUpdateResolvesPinAgainstStagedLoader(t *testing.T) {
	ctx := context.Background()
	store, server := newRuntimeTestStore(t, "runtime-loader-pin-staged-overlap")

	first, err := store.StageServerRuntimeUpdateExpectingRevision(ctx, server.ID, map[string]any{
		RuntimeFieldModLoader:     string(ModLoaderForge),
		RuntimeFieldLoaderVersion: "54.0.1",
	}, UpdateWindowNextRestart, nil, 0, "", 0)
	require.NoError(t, err)

	batch, err := store.OpenUpdateBatch(ctx, server.ID)
	require.NoError(t, err)
	require.NotNil(t, batch)
	_, err = store.StageServerRuntimeUpdateExpectingRevision(ctx, server.ID, map[string]any{
		RuntimeFieldModLoader: string(ModLoaderFabric),
	}, UpdateWindowNextRestart, nil, 0, batch.ID, batch.Revision)
	require.NoError(t, err, "an omitted pin on a second family change clears the Forge build")

	rows, err := store.ListBatchRuntime(ctx, first.BatchID)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.JSONEq(t, `{"loader_version":""}`, rows[0].Payload,
		"the staged pair must not keep the previous family's pinned build; the loader returns to the live value and only the clear remains")

	_, applied, err := store.ApplyStagedRuntimeChange(ctx, rows[0].ID)
	require.NoError(t, err)
	assert.Equal(t, ModLoaderFabric, applied.ModLoader)
	assert.Empty(t, applied.LoaderVersion)
}

func TestStageServerRuntimeUpdateRejectsPinOnlyAcrossStagedFamily(t *testing.T) {
	ctx := context.Background()
	store, server := newRuntimeTestStore(t, "runtime-loader-pin-staged-foreign")

	first, err := store.StageServerRuntimeUpdateExpectingRevision(ctx, server.ID, map[string]any{
		RuntimeFieldModLoader: string(ModLoaderForge),
	}, UpdateWindowNextRestart, nil, 0, "", 0)
	require.NoError(t, err)

	batch, err := store.OpenUpdateBatch(ctx, server.ID)
	require.NoError(t, err)
	require.NotNil(t, batch)
	_, err = store.StageServerRuntimeUpdateExpectingRevision(ctx, server.ID, map[string]any{
		RuntimeFieldLoaderVersion: "0.16.9",
	}, UpdateWindowNextRestart, nil, 0, batch.ID, batch.Revision)
	require.ErrorIs(t, err, ErrInvalidRuntimePatch,
		"a pin supplied without a loader must not be paired with the staged Forge family")

	rows, err := store.ListBatchRuntime(ctx, first.BatchID)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.JSONEq(t, `{"mod_loader":"forge","loader_version":""}`, rows[0].Payload,
		"the refused patch leaves the reviewed batch untouched")
}

func TestStageServerRuntimeUpdateRejectsPinForStagedPinFreeLoader(t *testing.T) {
	ctx := context.Background()
	store, server := newRuntimeTestStore(t, "runtime-loader-pin-staged-pin-free")

	first, err := store.StageServerRuntimeUpdateExpectingRevision(ctx, server.ID, map[string]any{
		RuntimeFieldModLoader: string(ModLoaderPaper),
	}, UpdateWindowNextRestart, nil, 0, "", 0)
	require.NoError(t, err)

	batch, err := store.OpenUpdateBatch(ctx, server.ID)
	require.NoError(t, err)
	require.NotNil(t, batch)
	_, err = store.StageServerRuntimeUpdateExpectingRevision(ctx, server.ID, map[string]any{
		RuntimeFieldLoaderVersion: "0.16.10",
	}, UpdateWindowNextRestart, nil, 0, batch.ID, batch.Revision)
	require.ErrorIs(t, err, ErrInvalidRuntimePatch,
		"the pin is validated against the staged Paper loader, not the live Fabric loader")

	rows, err := store.ListBatchRuntime(ctx, first.BatchID)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.JSONEq(t, `{"mod_loader":"paper","loader_version":""}`, rows[0].Payload)
}

func TestStageServerRuntimeUpdateReplacesPinWhenStagedLoaderIsNamed(t *testing.T) {
	ctx := context.Background()
	store, server := newRuntimeTestStore(t, "runtime-loader-pin-staged-replace")

	first, err := store.StageServerRuntimeUpdateExpectingRevision(ctx, server.ID, map[string]any{
		RuntimeFieldModLoader:     string(ModLoaderForge),
		RuntimeFieldLoaderVersion: "54.0.1",
	}, UpdateWindowNextRestart, nil, 0, "", 0)
	require.NoError(t, err)

	batch, err := store.OpenUpdateBatch(ctx, server.ID)
	require.NoError(t, err)
	require.NotNil(t, batch)
	_, err = store.StageServerRuntimeUpdateExpectingRevision(ctx, server.ID, map[string]any{
		RuntimeFieldModLoader:     string(ModLoaderForge),
		RuntimeFieldLoaderVersion: "52.0.1",
	}, UpdateWindowNextRestart, nil, 0, batch.ID, batch.Revision)
	require.NoError(t, err, "naming the staged loader makes the replacement unambiguous")

	rows, err := store.ListBatchRuntime(ctx, first.BatchID)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.JSONEq(t, `{"mod_loader":"forge","loader_version":"52.0.1"}`, rows[0].Payload)
}

func TestStageServerRuntimeUpdateMemoryRoundTripsAndReverts(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)
	t.Cleanup(func() { _ = store.Close() })
	server := &Server{
		ID: "runtime-memory", Name: "Runtime Memory", NodeID: "local",
		Memory: 2048, MCVersion: "1.21.1", ModLoader: ModLoaderFabric, DataPath: t.TempDir(),
	}
	require.NoError(t, store.CreateServer(ctx, server))
	cfg := store.CreateDefaultServerConfig(server.ID)
	memory := "2048M"
	cfg.Memory, cfg.MaxMemory, cfg.InitMemory = &memory, nil, nil
	require.NoError(t, store.SaveServerConfig(ctx, cfg))

	row, err := store.StageServerRuntimeUpdateExpectingRevision(ctx, server.ID, map[string]any{
		RuntimeFieldMemory: 2045,
	}, UpdateWindowNextRestart, nil, 0, "", 0)
	require.NoError(t, err)
	require.Equal(t, "Memory: 2045 MB", RuntimePatchSummary(row.Payload))

	live, err := store.GetServer(ctx, server.ID)
	require.NoError(t, err)
	require.Equal(t, 2048, live.Memory, "staging must not write the live memory")
	unchangedCfg, err := store.GetServerConfig(ctx, server.ID)
	require.NoError(t, err)
	require.Equal(t, "2048M", *unchangedCfg.Memory, "staging must not rewrite the config mirror")

	applied, updated, err := store.ApplyStagedRuntimeChange(ctx, row.ID)
	require.NoError(t, err)
	require.NotNil(t, applied)
	require.Equal(t, 2045, updated.Memory)
	want := jvmmemory.CalculateMemoryAllocation(2045)
	updatedCfg, err := store.GetServerConfig(ctx, server.ID)
	require.NoError(t, err)
	require.Equal(t, want.MaxMemoryStr, *updatedCfg.MaxMemory)
	require.Equal(t, want.InitMemoryStr, *updatedCfg.InitMemory)
	require.Equal(t, want.MaxMemoryStr, *updatedCfg.Memory)
	assert.Contains(t, applied.PreviousPayload, `"memory":2048`)

	reverted, err := store.RevertStagedRuntimeApplyToStaged(ctx, applied.ID)
	require.NoError(t, err)
	require.Equal(t, StagedStatusStaged, reverted.Status)
	restored, err := store.GetServer(ctx, server.ID)
	require.NoError(t, err)
	require.Equal(t, 2048, restored.Memory)
	restoredCfg, err := store.GetServerConfig(ctx, server.ID)
	require.NoError(t, err)
	require.Equal(t, "2048M", *restoredCfg.Memory)
	assert.Nil(t, restoredCfg.MaxMemory, "compensation restores the formerly nil mirror instead of recalculating it")
	assert.Nil(t, restoredCfg.InitMemory)
}

func TestStageServerRuntimeUpdateMemoryRefusesMovedLiveValue(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)
	t.Cleanup(func() { _ = store.Close() })
	server := &Server{
		ID: "runtime-memory-moved", Name: "Runtime Memory Moved", NodeID: "local",
		Memory: 2048, MCVersion: "1.21.1", ModLoader: ModLoaderFabric, DataPath: t.TempDir(),
	}
	require.NoError(t, store.CreateServer(ctx, server))
	require.NoError(t, store.SaveServerConfig(ctx, store.CreateDefaultServerConfig(server.ID)))

	row, err := store.StageServerRuntimeUpdateExpectingRevision(ctx, server.ID, map[string]any{
		RuntimeFieldMemory: 2045,
	}, UpdateWindowNextRestart, nil, 0, "", 0)
	require.NoError(t, err)
	require.NoError(t, store.UpdateServerFields(ctx, server.ID, map[string]any{"memory": 3000}))

	_, _, err = store.ApplyStagedRuntimeChange(ctx, row.ID)
	require.ErrorIs(t, err, ErrStagedRuntimeMoved)
	live, getErr := store.GetServer(ctx, server.ID)
	require.NoError(t, getErr)
	require.Equal(t, 3000, live.Memory, "the manual value wins and is never overwritten")
}

func TestRuntimeMemoryCompensationRestoresCustomConfigMirrors(t *testing.T) {
	ctx := context.Background()
	store, server := newRuntimeTestStore(t, "runtime-memory-custom")
	require.NoError(t, store.UpdateServerFields(ctx, server.ID, map[string]any{"memory": 2048}))
	server.Memory = 2048
	cfg, err := store.GetServerConfig(ctx, server.ID)
	require.NoError(t, err)
	customMemory, customMax, customInit := "2048M", "5000M", "2500M"
	cfg.Memory, cfg.MaxMemory, cfg.InitMemory = &customMemory, &customMax, &customInit
	require.NoError(t, store.SaveServerConfig(ctx, cfg))

	row, err := store.StageServerRuntimeUpdateExpectingRevision(ctx, server.ID, map[string]any{
		RuntimeFieldMemory: 2045,
	}, UpdateWindowNextRestart, nil, 0, "", 0)
	require.NoError(t, err)
	applied, _, err := store.ApplyStagedRuntimeChange(ctx, row.ID)
	require.NoError(t, err)
	require.NotEmpty(t, applied.ConfigMirrorPayload, "apply records the pre-publication config mirrors")

	var evidence map[string]any
	require.NoError(t, json.Unmarshal([]byte(applied.ConfigMirrorPayload), &evidence))
	assert.Equal(t, true, evidence["present"])
	assert.Equal(t, customMemory, evidence["memory"])
	assert.Equal(t, customMax, evidence["max_memory"])
	assert.Equal(t, customInit, evidence["init_memory"])

	appliedCfg, err := store.GetServerConfig(ctx, server.ID)
	require.NoError(t, err)
	alloc := jvmmemory.CalculateMemoryAllocation(2045)
	assert.Equal(t, alloc.MaxMemoryStr, *appliedCfg.Memory)
	assert.Equal(t, alloc.MaxMemoryStr, *appliedCfg.MaxMemory)
	assert.Equal(t, alloc.InitMemoryStr, *appliedCfg.InitMemory)

	reverted, err := store.RevertStagedRuntimeApplyToStaged(ctx, applied.ID)
	require.NoError(t, err)
	assert.Empty(t, reverted.ConfigMirrorPayload, "the transient snapshot is cleared once compensated")
	restored, err := store.GetServer(ctx, server.ID)
	require.NoError(t, err)
	assert.Equal(t, 2048, restored.Memory)
	restoredCfg, err := store.GetServerConfig(ctx, server.ID)
	require.NoError(t, err)
	assert.Equal(t, customMemory, *restoredCfg.Memory, "compensation restores the exact custom value")
	assert.Equal(t, customMax, *restoredCfg.MaxMemory)
	assert.Equal(t, customInit, *restoredCfg.InitMemory)
}

func TestRuntimeMemoryCompensationRestoresFormerlyNilConfigMirrors(t *testing.T) {
	ctx := context.Background()
	store, server := newRuntimeTestStore(t, "runtime-memory-nil")
	require.NoError(t, store.UpdateServerFields(ctx, server.ID, map[string]any{"memory": 2048}))
	server.Memory = 2048
	cfg, err := store.GetServerConfig(ctx, server.ID)
	require.NoError(t, err)
	cfg.Memory, cfg.MaxMemory, cfg.InitMemory = nil, nil, nil
	require.NoError(t, store.SaveServerConfig(ctx, cfg))

	row, err := store.StageServerRuntimeUpdateExpectingRevision(ctx, server.ID, map[string]any{
		RuntimeFieldMemory: 2045,
	}, UpdateWindowNextRestart, nil, 0, "", 0)
	require.NoError(t, err)
	applied, _, err := store.ApplyStagedRuntimeChange(ctx, row.ID)
	require.NoError(t, err)

	var evidence map[string]any
	require.NoError(t, json.Unmarshal([]byte(applied.ConfigMirrorPayload), &evidence))
	assert.Nil(t, evidence["memory"], "a formerly NULL mirror is serialized distinctly")
	assert.Nil(t, evidence["max_memory"])
	assert.Nil(t, evidence["init_memory"])

	appliedCfg, err := store.GetServerConfig(ctx, server.ID)
	require.NoError(t, err)
	assert.Nil(t, appliedCfg.Memory, "apply never invents a memory value that was NULL")
	require.NotNil(t, appliedCfg.MaxMemory)
	require.NotNil(t, appliedCfg.InitMemory)

	_, err = store.RevertStagedRuntimeApplyToStaged(ctx, applied.ID)
	require.NoError(t, err)
	restoredCfg, err := store.GetServerConfig(ctx, server.ID)
	require.NoError(t, err)
	assert.Nil(t, restoredCfg.Memory, "compensation restores NULL instead of retaining the applied value")
	assert.Nil(t, restoredCfg.MaxMemory)
	assert.Nil(t, restoredCfg.InitMemory)
}

func TestRuntimeMemoryCompensationLeavesUnrelatedMemoryColumn(t *testing.T) {
	ctx := context.Background()
	store, server := newRuntimeTestStore(t, "runtime-memory-unrelated")
	require.NoError(t, store.UpdateServerFields(ctx, server.ID, map[string]any{"memory": 2048}))
	server.Memory = 2048
	cfg, err := store.GetServerConfig(ctx, server.ID)
	require.NoError(t, err)
	cfg.Memory, cfg.MaxMemory, cfg.InitMemory = nil, nil, nil
	require.NoError(t, store.SaveServerConfig(ctx, cfg))

	row, err := store.StageServerRuntimeUpdateExpectingRevision(ctx, server.ID, map[string]any{
		RuntimeFieldMemory: 2045,
	}, UpdateWindowNextRestart, nil, 0, "", 0)
	require.NoError(t, err)
	applied, _, err := store.ApplyStagedRuntimeChange(ctx, row.ID)
	require.NoError(t, err)
	appliedCfg, err := store.GetServerConfig(ctx, server.ID)
	require.NoError(t, err)
	require.Nil(t, appliedCfg.Memory, "apply did not write a NULL memory column")

	// A later writer owns a column publication never changed; compensation
	// leaves it alone while still restoring the max/init mirrors it did write.
	require.NoError(t, store.DB().Model(&ServerConfig{}).
		Where("server_id = ?", server.ID).Update("memory", "4096M").Error)
	_, err = store.RevertStagedRuntimeApplyToStaged(ctx, applied.ID)
	require.NoError(t, err)
	restoredCfg, err := store.GetServerConfig(ctx, server.ID)
	require.NoError(t, err)
	assert.Equal(t, "4096M", *restoredCfg.Memory, "an unrelated newer value is preserved")
	assert.Nil(t, restoredCfg.MaxMemory)
	assert.Nil(t, restoredCfg.InitMemory)
}

func TestRuntimeMemoryCompensationPreservesMissingConfigRow(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)
	t.Cleanup(func() { _ = store.Close() })
	server := &Server{
		ID: "runtime-memory-no-config", Name: "Runtime Memory No Config", NodeID: "local",
		Memory: 2048, MCVersion: "1.21.1", ModLoader: ModLoaderFabric, DataPath: t.TempDir(),
	}
	require.NoError(t, store.CreateServer(ctx, server))
	require.NoError(t, store.DB().Where("server_id = ?", server.ID).Delete(&ServerConfig{}).Error)

	row, err := store.StageServerRuntimeUpdateExpectingRevision(ctx, server.ID, map[string]any{
		RuntimeFieldMemory: 2045,
	}, UpdateWindowNextRestart, nil, 0, "", 0)
	require.NoError(t, err)
	applied, updated, err := store.ApplyStagedRuntimeChange(ctx, row.ID)
	require.NoError(t, err)
	assert.Equal(t, 2045, updated.Memory)
	var evidence map[string]any
	require.NoError(t, json.Unmarshal([]byte(applied.ConfigMirrorPayload), &evidence))
	assert.Equal(t, false, evidence["present"], "a missing config row is recorded distinctly")
	_, err = store.GetServerConfig(ctx, server.ID)
	require.ErrorIs(t, err, ErrServerConfigNotFound, "apply must not create a config row")

	_, err = store.RevertStagedRuntimeApplyToStaged(ctx, applied.ID)
	require.NoError(t, err)
	restored, err := store.GetServer(ctx, server.ID)
	require.NoError(t, err)
	assert.Equal(t, 2048, restored.Memory)
	_, err = store.GetServerConfig(ctx, server.ID)
	require.ErrorIs(t, err, ErrServerConfigNotFound, "compensation must not create a config row")
}

func TestRuntimeMemoryCompensationRefusesNewerConfigChangeAndRetries(t *testing.T) {
	ctx := context.Background()
	store, server := newRuntimeTestStore(t, "runtime-memory-config-moved")
	require.NoError(t, store.UpdateServerFields(ctx, server.ID, map[string]any{"memory": 2048}))
	server.Memory = 2048
	cfg, err := store.GetServerConfig(ctx, server.ID)
	require.NoError(t, err)
	customMemory, customMax, customInit := "2048M", "5000M", "2500M"
	cfg.Memory, cfg.MaxMemory, cfg.InitMemory = &customMemory, &customMax, &customInit
	require.NoError(t, store.SaveServerConfig(ctx, cfg))

	row, err := store.StageServerRuntimeUpdateExpectingRevision(ctx, server.ID, map[string]any{
		RuntimeFieldMemory: 2045,
	}, UpdateWindowNextRestart, nil, 0, "", 0)
	require.NoError(t, err)
	applied, _, err := store.ApplyStagedRuntimeChange(ctx, row.ID)
	require.NoError(t, err)
	alloc := jvmmemory.CalculateMemoryAllocation(2045)

	// A later third-party mirror write must win instead of being overwritten
	// by compensation.
	require.NoError(t, store.DB().Model(&ServerConfig{}).
		Where("server_id = ?", server.ID).Update("max_memory", "9999M").Error)
	_, err = store.RevertStagedRuntimeApplyToStaged(ctx, applied.ID)
	require.ErrorIs(t, err, ErrStagedRuntimeMoved)
	live, err := store.GetServer(ctx, server.ID)
	require.NoError(t, err)
	assert.Equal(t, 2045, live.Memory, "a refused compensation leaves the applied runtime in place")
	movedCfg, err := store.GetServerConfig(ctx, server.ID)
	require.NoError(t, err)
	assert.Equal(t, "9999M", *movedCfg.MaxMemory)
	got, err := store.GetStagedRuntimeChange(ctx, applied.ID)
	require.NoError(t, err)
	assert.Equal(t, StagedStatusApplied, got.Status)
	assert.NotEmpty(t, got.ConfigMirrorPayload, "the snapshot survives a refused compensation for retry")

	// Resolving the third-party value back to the applied mirror lets the same
	// applied row compensate exactly once.
	require.NoError(t, store.DB().Model(&ServerConfig{}).
		Where("server_id = ?", server.ID).Update("max_memory", alloc.MaxMemoryStr).Error)
	_, err = store.RevertStagedRuntimeApplyToStaged(ctx, applied.ID)
	require.NoError(t, err)
	restored, err := store.GetServer(ctx, server.ID)
	require.NoError(t, err)
	assert.Equal(t, 2048, restored.Memory)
	restoredCfg, err := store.GetServerConfig(ctx, server.ID)
	require.NoError(t, err)
	assert.Equal(t, customMemory, *restoredCfg.Memory)
	assert.Equal(t, customMax, *restoredCfg.MaxMemory)
	assert.Equal(t, customInit, *restoredCfg.InitMemory)
}

func TestRuntimeMemoryCompensationLegacyRowWithoutMirrorEvidence(t *testing.T) {
	ctx := context.Background()
	store, server := newRuntimeTestStore(t, "runtime-memory-legacy")
	require.NoError(t, store.UpdateServerFields(ctx, server.ID, map[string]any{"memory": 2048}))
	server.Memory = 2048
	cfg, err := store.GetServerConfig(ctx, server.ID)
	require.NoError(t, err)
	cfg.Memory, cfg.MaxMemory, cfg.InitMemory = nil, nil, nil
	require.NoError(t, store.SaveServerConfig(ctx, cfg))

	row, err := store.StageServerRuntimeUpdateExpectingRevision(ctx, server.ID, map[string]any{
		RuntimeFieldMemory: 2045,
	}, UpdateWindowNextRestart, nil, 0, "", 0)
	require.NoError(t, err)
	applied, _, err := store.ApplyStagedRuntimeChange(ctx, row.ID)
	require.NoError(t, err)
	require.NoError(t, store.DB().Model(&StagedRuntimeChange{}).
		Where("id = ?", applied.ID).Update("config_mirror_payload", "").Error)

	_, err = store.RevertStagedRuntimeApplyToStaged(ctx, applied.ID)
	require.NoError(t, err, "an applied row written before this evidence survives compensation")
	restored, err := store.GetServer(ctx, server.ID)
	require.NoError(t, err)
	assert.Equal(t, 2048, restored.Memory)
	restoredCfg, err := store.GetServerConfig(ctx, server.ID)
	require.NoError(t, err)
	legacy := jvmmemory.CalculateMemoryAllocation(2048)
	assert.Equal(t, legacy.MaxMemoryStr, *restoredCfg.MaxMemory)
	assert.Equal(t, legacy.InitMemoryStr, *restoredCfg.InitMemory)
	assert.Nil(t, restoredCfg.Memory)
}

func TestStageServerRuntimeUpdateRefusesIncompatibleBatchAndStaleFence(t *testing.T) {
	ctx := context.Background()
	store, server := newRuntimeTestStore(t, "runtime-fence")
	when := time.Now().Add(time.Hour).UTC()
	staged, err := store.StageServerConfigUpdate(ctx, server.ID, map[string]any{"motd": "timed"}, UpdateWindowAtTime, &when, 0)
	require.NoError(t, err)

	_, err = store.StageServerRuntimeUpdateExpectingRevision(ctx, server.ID, map[string]any{
		RuntimeFieldName: "Refused",
	}, UpdateWindowNextRestart, nil, 0, staged.BatchID, 0)
	require.ErrorIs(t, err, ErrUpdateBatchConflict, "a timed config batch must not be retargeted")

	// A next-restart config batch is compatible, but a stale revision or a
	// replacement batch id is refused.
	batch, err := store.OpenUpdateBatch(ctx, server.ID)
	require.NoError(t, err)
	require.NotNil(t, batch)
	_, err = store.StageServerRuntimeUpdateExpectingRevision(ctx, server.ID, map[string]any{
		RuntimeFieldName: "Stale",
	}, UpdateWindowNextRestart, nil, 0, batch.ID, batch.Revision+1)
	require.ErrorIs(t, err, ErrUpdateBatchConflict)

	_, err = store.StageServerRuntimeUpdateExpectingRevision(ctx, server.ID, map[string]any{
		RuntimeFieldName: "Replacement",
	}, UpdateWindowNextRestart, nil, 0, "different-batch", batch.Revision)
	require.ErrorIs(t, err, ErrUpdateBatchConflict)

	rows, err := store.ListBatchRuntime(ctx, batch.ID)
	require.NoError(t, err)
	require.Empty(t, rows)
}

// TestStageServerRuntimeUpdateReceiptNamesCommittedBatchAfterReplacement proves
// the receipt returned to a multi-section caller names the batch its own
// transaction committed, not the server's later open batch. A discard plus a
// fresh stage is exactly the replacement a post-commit open-batch read would
// confuse for the caller's batch.
func TestStageServerRuntimeUpdateReceiptNamesCommittedBatchAfterReplacement(t *testing.T) {
	ctx := context.Background()
	store, server := newRuntimeTestStore(t, "runtime-stage-receipt")

	first, receipt, err := store.StageServerRuntimeUpdateExpectingRevisionReceipt(ctx, server.ID, map[string]any{
		RuntimeFieldName: "Scheduled Name",
	}, UpdateWindowNextRestart, nil, 0, "", 0)
	require.NoError(t, err)
	require.NotEmpty(t, receipt.BatchID)
	assert.Equal(t, first.BatchID, receipt.BatchID)
	open, err := store.OpenUpdateBatch(ctx, server.ID)
	require.NoError(t, err)
	require.NotNil(t, open)
	assert.Equal(t, open.ID, receipt.BatchID)
	assert.Equal(t, open.Revision, receipt.Revision)

	require.NoError(t, store.DiscardOpenUpdateBatchExpecting(ctx, server.ID, receipt.BatchID, receipt.Revision))
	replacement, replacementReceipt, err := store.StageServerRuntimeUpdateExpectingRevisionReceipt(ctx, server.ID, map[string]any{
		RuntimeFieldName: "Later Name",
	}, UpdateWindowNextRestart, nil, 0, "", 0)
	require.NoError(t, err)
	require.NotEmpty(t, replacementReceipt.BatchID)
	assert.NotEqual(t, receipt.BatchID, replacementReceipt.BatchID, "a replacement batch must not inherit the captured identity")
	assert.Equal(t, replacement.BatchID, replacementReceipt.BatchID)

	closed, err := store.GetUpdateBatch(ctx, receipt.BatchID)
	require.NoError(t, err)
	assert.Equal(t, UpdateBatchDiscarded, closed.Status, "the captured identity still names the committed batch")
	open, err = store.OpenUpdateBatch(ctx, server.ID)
	require.NoError(t, err)
	require.NotNil(t, open)
	assert.Equal(t, replacementReceipt.BatchID, open.ID)
	assert.Equal(t, replacementReceipt.Revision, open.Revision)
}

// TestStageServerRuntimeUpdateReceiptClearsWhenFullRevertClosesBatch keeps the
// durable no-op/empty final revert distinct from a live batch identity.
func TestStageServerRuntimeUpdateReceiptClearsWhenFullRevertClosesBatch(t *testing.T) {
	ctx := context.Background()
	store, server := newRuntimeTestStore(t, "runtime-stage-receipt-revert")

	first, firstReceipt, err := store.StageServerRuntimeUpdateExpectingRevisionReceipt(ctx, server.ID, map[string]any{
		RuntimeFieldName: "Scheduled Name",
	}, UpdateWindowNextRestart, nil, 0, "", 0)
	require.NoError(t, err)
	require.NotEmpty(t, firstReceipt.BatchID)

	reverted, receipt, err := store.StageServerRuntimeUpdateExpectingRevisionReceipt(ctx, server.ID, map[string]any{
		RuntimeFieldName: "Runtime Test",
	}, UpdateWindowNextRestart, nil, 0, firstReceipt.BatchID, firstReceipt.Revision)
	require.NoError(t, err)
	require.Nil(t, reverted, "the last runtime item is removed")
	require.Empty(t, receipt.BatchID, "a closed batch has no identity to continue on")
	require.Zero(t, receipt.Revision)
	open, err := store.OpenUpdateBatch(ctx, server.ID)
	require.NoError(t, err)
	require.Nil(t, open)
	assert.Equal(t, first.BatchID, firstReceipt.BatchID)
}

func TestRuntimeAndConfigMirrorFieldsCannotMixInOneBatch(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name         string
		runtimeKey   string
		runtimeValue any
		configKey    string
		configValue  any
	}{
		{"version", RuntimeFieldMCVersion, "1.21.4", "version", "1.20.6"},
		{"loader", RuntimeFieldModLoader, string(ModLoaderPaper), "type", "PAPER"},
		{"memory", RuntimeFieldMemory, 2045, "memory", "4096M"},
		{"maxMemory", RuntimeFieldMemory, 2045, "maxMemory", "4096M"},
		{"initMemory", RuntimeFieldMemory, 2045, "initMemory", "1024M"},
	}
	for _, tc := range cases {
		t.Run(tc.name+"/runtime-first", func(t *testing.T) {
			store, server := newRuntimeTestStore(t, "runtime-config-conflict-"+strings.ToLower(tc.name)+"-runtime-first")
			_, err := store.StageServerRuntimeUpdateExpectingRevision(ctx, server.ID, map[string]any{
				tc.runtimeKey: tc.runtimeValue,
			}, UpdateWindowNextRestart, nil, 0, "", 0)
			require.NoError(t, err)

			_, err = store.StageServerConfigUpdate(ctx, server.ID, map[string]any{
				tc.configKey: tc.configValue,
			}, UpdateWindowNextRestart, nil, 0)
			require.ErrorIs(t, err, ErrUpdateBatchConflict)
			require.Contains(t, err.Error(), fmt.Sprintf("runtime field %q", tc.runtimeKey))
			require.Contains(t, err.Error(), fmt.Sprintf("config field %q", tc.configKey))

			batch, err := store.OpenUpdateBatch(ctx, server.ID)
			require.NoError(t, err)
			configRows, err := store.ListBatchConfig(ctx, batch.ID)
			require.NoError(t, err)
			require.Empty(t, configRows, "a refused config write must not mutate the batch")
			runtimeRows, err := store.ListBatchRuntime(ctx, batch.ID)
			require.NoError(t, err)
			require.Len(t, runtimeRows, 1)
		})
		t.Run(tc.name+"/config-first", func(t *testing.T) {
			store, server := newRuntimeTestStore(t, "runtime-config-conflict-"+strings.ToLower(tc.name)+"-config-first")
			_, err := store.StageServerConfigUpdate(ctx, server.ID, map[string]any{
				tc.configKey: tc.configValue,
			}, UpdateWindowNextRestart, nil, 0)
			require.NoError(t, err)
			batch, err := store.OpenUpdateBatch(ctx, server.ID)
			require.NoError(t, err)
			require.NotNil(t, batch)

			_, err = store.StageServerRuntimeUpdateExpectingRevision(ctx, server.ID, map[string]any{
				tc.runtimeKey: tc.runtimeValue,
			}, UpdateWindowNextRestart, nil, 0, batch.ID, batch.Revision)
			require.ErrorIs(t, err, ErrUpdateBatchConflict)
			require.Contains(t, err.Error(), fmt.Sprintf("config field %q", tc.configKey))
			require.Contains(t, err.Error(), fmt.Sprintf("runtime field %q", tc.runtimeKey))

			runtimeRows, err := store.ListBatchRuntime(ctx, batch.ID)
			require.NoError(t, err)
			require.Empty(t, runtimeRows, "a refused runtime write must not mutate the batch")
			configRows, err := store.ListBatchConfig(ctx, batch.ID)
			require.NoError(t, err)
			require.Len(t, configRows, 1)
		})
	}
}

func TestRuntimeMemoryMirrorAllowsUnrelatedConfigField(t *testing.T) {
	ctx := context.Background()
	for _, direction := range []string{"runtime-first", "config-first"} {
		t.Run(direction, func(t *testing.T) {
			store, server := newRuntimeTestStore(t, "runtime-config-unrelated-"+direction)
			if direction == "runtime-first" {
				_, err := store.StageServerRuntimeUpdateExpectingRevision(ctx, server.ID, map[string]any{
					RuntimeFieldMemory: 2045,
				}, UpdateWindowNextRestart, nil, 0, "", 0)
				require.NoError(t, err)
				_, err = store.StageServerConfigUpdate(ctx, server.ID, map[string]any{
					"motd": "keep me",
				}, UpdateWindowNextRestart, nil, 0)
				require.NoError(t, err)
			} else {
				_, err := store.StageServerConfigUpdate(ctx, server.ID, map[string]any{
					"motd": "keep me",
				}, UpdateWindowNextRestart, nil, 0)
				require.NoError(t, err)
				batch, err := store.OpenUpdateBatch(ctx, server.ID)
				require.NoError(t, err)
				require.NotNil(t, batch)
				_, err = store.StageServerRuntimeUpdateExpectingRevision(ctx, server.ID, map[string]any{
					RuntimeFieldMemory: 2045,
				}, UpdateWindowNextRestart, nil, 0, batch.ID, batch.Revision)
				require.NoError(t, err)
			}

			batch, err := store.OpenUpdateBatch(ctx, server.ID)
			require.NoError(t, err)
			configRows, err := store.ListBatchConfig(ctx, batch.ID)
			require.NoError(t, err)
			require.Len(t, configRows, 1)
			runtimeRows, err := store.ListBatchRuntime(ctx, batch.ID)
			require.NoError(t, err)
			require.Len(t, runtimeRows, 1)
		})
	}

	// Name-only runtime metadata is not the ServerConfig serverName field.
	t.Run("name-only-runtime", func(t *testing.T) {
		store, server := newRuntimeTestStore(t, "runtime-config-unrelated-name")
		_, err := store.StageServerRuntimeUpdateExpectingRevision(ctx, server.ID, map[string]any{
			RuntimeFieldName: "Named",
		}, UpdateWindowNextRestart, nil, 0, "", 0)
		require.NoError(t, err)
		_, err = store.StageServerConfigUpdate(ctx, server.ID, map[string]any{
			"serverName": "Config Name",
		}, UpdateWindowNextRestart, nil, 0)
		require.NoError(t, err)
	})
}

func TestApplyStagedRuntimeChangeRefusesMovedField(t *testing.T) {
	ctx := context.Background()
	store, server := newRuntimeTestStore(t, "runtime-moved")
	row, err := store.StageServerRuntimeUpdateExpectingRevision(ctx, server.ID, map[string]any{
		RuntimeFieldName: "Scheduled",
	}, UpdateWindowNextRestart, nil, 0, "", 0)
	require.NoError(t, err)
	require.NoError(t, store.UpdateServerFields(ctx, server.ID, map[string]any{"name": "Someone Else"}))

	_, _, err = store.ApplyStagedRuntimeChange(ctx, row.ID)
	require.ErrorIs(t, err, ErrStagedRuntimeMoved)
	live, err := store.GetServer(ctx, server.ID)
	require.NoError(t, err)
	assert.Equal(t, "Someone Else", live.Name, "publication must not overwrite the moved value")
	got, err := store.GetStagedRuntimeChange(ctx, row.ID)
	require.NoError(t, err)
	assert.Equal(t, StagedStatusStaged, got.Status, "a refused apply leaves the item retryable")
}

func TestDiscardRuntimeBatchItemAndWholeBatch(t *testing.T) {
	ctx := context.Background()
	store, server := newRuntimeTestStore(t, "runtime-discard")
	row, err := store.StageServerRuntimeUpdateExpectingRevision(ctx, server.ID, map[string]any{
		RuntimeFieldName: "Discard Me",
	}, UpdateWindowNextRestart, nil, 0, "", 0)
	require.NoError(t, err)
	batch, err := store.OpenUpdateBatch(ctx, server.ID)
	require.NoError(t, err)

	removed, err := store.DiscardBatchItemExpecting(ctx, server.ID, batch.ID, row.ID, batch.Revision)
	require.NoError(t, err)
	require.Nil(t, removed, "a runtime item owns no staged bytes")
	got, err := store.GetStagedRuntimeChange(ctx, row.ID)
	require.NoError(t, err)
	assert.Equal(t, StagedStatusDiscarded, got.Status)
	open, err := store.OpenUpdateBatch(ctx, server.ID)
	require.NoError(t, err)
	require.Nil(t, open, "removing the last runtime item closes the batch")

	row, err = store.StageServerRuntimeUpdateExpectingRevision(ctx, server.ID, map[string]any{
		RuntimeFieldName: "Whole Batch",
	}, UpdateWindowNextRestart, nil, 0, "", 0)
	require.NoError(t, err)
	batch, err = store.OpenUpdateBatch(ctx, server.ID)
	require.NoError(t, err)
	require.NoError(t, store.DiscardOpenUpdateBatchExpecting(ctx, server.ID, batch.ID, batch.Revision))
	got, err = store.GetStagedRuntimeChange(ctx, row.ID)
	require.NoError(t, err)
	assert.Equal(t, StagedStatusDiscarded, got.Status)
	open, err = store.OpenUpdateBatch(ctx, server.ID)
	require.NoError(t, err)
	require.Nil(t, open)
}

func TestApplyStagedRuntimeChangeNameOnlyPreservesCustomTPSAndLegacyEmpties(t *testing.T) {
	ctx := context.Background()
	store, server := newRuntimeTestStore(t, "runtime-name-only-apply")
	require.NoError(t, store.UpdateServerFields(ctx, server.ID, map[string]any{
		"tps_command":  "custom tps",
		"docker_image": "",
		"mc_version":   "",
		"mod_loader":   "",
	}))
	row, err := store.StageServerRuntimeUpdateExpectingRevision(ctx, server.ID, map[string]any{
		RuntimeFieldName: "Renamed",
	}, UpdateWindowNextRestart, nil, 0, "", 0)
	require.NoError(t, err)

	_, updated, err := store.ApplyStagedRuntimeChange(ctx, row.ID)
	require.NoError(t, err, "a name-only apply must not validate unrelated empty legacy fields")
	require.Equal(t, "Renamed", updated.Name)
	require.Equal(t, "custom tps", updated.TPSCommand, "name-only apply must not recompute TPSCommand")
	require.Empty(t, updated.DockerImage)
	require.Empty(t, updated.MCVersion)
	require.Empty(t, updated.ModLoader)
}

func TestApplyStagedRuntimeChangeVersionOnlyPreservesCustomTPS(t *testing.T) {
	ctx := context.Background()
	store, server := newRuntimeTestStore(t, "runtime-version-only-apply")
	require.NoError(t, store.UpdateServerFields(ctx, server.ID, map[string]any{"tps_command": "custom tps"}))
	row, err := store.StageServerRuntimeUpdateExpectingRevision(ctx, server.ID, map[string]any{
		RuntimeFieldMCVersion: "1.20.6",
	}, UpdateWindowNextRestart, nil, 0, "", 0)
	require.NoError(t, err)

	_, updated, err := store.ApplyStagedRuntimeChange(ctx, row.ID)
	require.NoError(t, err)
	require.Equal(t, "1.20.6", updated.MCVersion)
	require.Equal(t, "custom tps", updated.TPSCommand, "version-only apply must not recompute TPSCommand")
	require.Equal(t, ModLoaderFabric, updated.ModLoader)
}

func TestApplyStagedRuntimeChangeLoaderChangeRecomputesTPS(t *testing.T) {
	ctx := context.Background()
	store, server := newRuntimeTestStore(t, "runtime-loader-apply")
	require.NoError(t, store.UpdateServerFields(ctx, server.ID, map[string]any{"tps_command": "custom tps"}))
	row, err := store.StageServerRuntimeUpdateExpectingRevision(ctx, server.ID, map[string]any{
		RuntimeFieldModLoader: string(ModLoaderPaper),
	}, UpdateWindowNextRestart, nil, 0, "", 0)
	require.NoError(t, err)

	_, updated, err := store.ApplyStagedRuntimeChange(ctx, row.ID)
	require.NoError(t, err)
	require.Equal(t, ModLoaderPaper, updated.ModLoader)
	require.Equal(t, runtimeTPSCommand(ModLoaderPaper), updated.TPSCommand,
		"a staged loader change is the only apply that recomputes TPSCommand")
}

func TestStageRuntimeEngineRevertDropsFieldAndItem(t *testing.T) {
	ctx := context.Background()
	store, server := newRuntimeTestStore(t, "runtime-engine-revert")
	row, err := store.StageServerRuntimeUpdateExpectingRevision(ctx, server.ID, map[string]any{
		RuntimeFieldMCVersion: "1.20.6",
	}, UpdateWindowNextRestart, nil, 0, "", 0)
	require.NoError(t, err)
	batch, err := store.OpenUpdateBatch(ctx, server.ID)
	require.NoError(t, err)
	require.NotNil(t, batch)

	_, err = store.StageServerRuntimeUpdateExpectingRevision(ctx, server.ID, map[string]any{
		RuntimeFieldMCVersion: "1.21.1",
	}, UpdateWindowNextRestart, nil, 0, batch.ID, batch.Revision)
	require.NoError(t, err, "reverting an engine field to its live value is a no-op, not an error")

	rows, err := store.ListBatchRuntime(ctx, batch.ID)
	require.NoError(t, err)
	require.Empty(t, rows, "the item is dropped when nothing remains")
	_, err = store.GetStagedRuntimeChange(ctx, row.ID)
	require.Error(t, err, "the empty item is removed rather than left unpublishable")
	open, err := store.OpenUpdateBatch(ctx, server.ID)
	require.NoError(t, err)
	require.Nil(t, open, "a full revert closes the now-empty batch like the last item discard")
}

func TestStageRuntimeEngineRevertKeepsOtherStagedFields(t *testing.T) {
	ctx := context.Background()
	store, server := newRuntimeTestStore(t, "runtime-engine-revert-keeps")
	row, err := store.StageServerRuntimeUpdateExpectingRevision(ctx, server.ID, map[string]any{
		RuntimeFieldName:      "Renamed",
		RuntimeFieldMCVersion: "1.20.6",
	}, UpdateWindowNextRestart, nil, 0, "", 0)
	require.NoError(t, err)
	batch, err := store.OpenUpdateBatch(ctx, server.ID)
	require.NoError(t, err)

	_, err = store.StageServerRuntimeUpdateExpectingRevision(ctx, server.ID, map[string]any{
		RuntimeFieldMCVersion: "1.21.1",
	}, UpdateWindowNextRestart, nil, 0, batch.ID, batch.Revision)
	require.NoError(t, err)

	rows, err := store.ListBatchRuntime(ctx, batch.ID)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.Equal(t, row.ID, rows[0].ID)
	assert.JSONEq(t, `{"name":"Renamed"}`, rows[0].Payload)
	assert.JSONEq(t, `{"name":"Runtime Test"}`, rows[0].BasePayload)
	require.False(t, RuntimePatchEngineChanged(map[string]any{RuntimeFieldName: "Renamed"}))
}

func TestHasAppliedRuntimeEngineChangeTracksOpenBatch(t *testing.T) {
	ctx := context.Background()
	store, server := newRuntimeTestStore(t, "runtime-applied-marker")

	nameRow, err := store.StageServerRuntimeUpdateExpectingRevision(ctx, server.ID, map[string]any{
		RuntimeFieldName: "Applied Name",
	}, UpdateWindowNextRestart, nil, 0, "", 0)
	require.NoError(t, err)
	_, _, err = store.ApplyStagedRuntimeChange(ctx, nameRow.ID)
	require.NoError(t, err)
	pending, err := store.HasAppliedRuntimeEngineChange(ctx, server.ID)
	require.NoError(t, err)
	require.False(t, pending, "a name-only applied row must not request a recreate")

	batch, err := store.OpenUpdateBatch(ctx, server.ID)
	require.NoError(t, err)
	require.NotNil(t, batch)
	engineRow, err := store.StageServerRuntimeUpdateExpectingRevision(ctx, server.ID, map[string]any{
		RuntimeFieldMCVersion: "1.20.6",
	}, UpdateWindowNextRestart, nil, 0, batch.ID, batch.Revision)
	require.NoError(t, err)
	_, _, err = store.ApplyStagedRuntimeChange(ctx, engineRow.ID)
	require.NoError(t, err)
	pending, err = store.HasAppliedRuntimeEngineChange(ctx, server.ID)
	require.NoError(t, err)
	require.True(t, pending, "an applied engine row in the open batch is the crash-window marker")

	batch, err = store.OpenUpdateBatch(ctx, server.ID)
	require.NoError(t, err)
	require.NotNil(t, batch)
	require.NoError(t, store.CloseUpdateBatch(ctx, batch.ID, UpdateBatchApplied))
	pending, err = store.HasAppliedRuntimeEngineChange(ctx, server.ID)
	require.NoError(t, err)
	require.False(t, pending, "a closed batch no longer owes a recreate")
}

func TestDiscardRefusesAppliedEngineRuntimeCrashMarker(t *testing.T) {
	ctx := context.Background()
	store, server := newRuntimeTestStore(t, "runtime-applied-discard-engine")
	row, err := store.StageServerRuntimeUpdateExpectingRevision(ctx, server.ID, map[string]any{
		RuntimeFieldMCVersion: "1.20.6",
	}, UpdateWindowNextRestart, nil, 0, "", 0)
	require.NoError(t, err)
	_, _, err = store.ApplyStagedRuntimeChange(ctx, row.ID)
	require.NoError(t, err)
	batch, err := store.OpenUpdateBatch(ctx, server.ID)
	require.NoError(t, err)
	require.NotNil(t, batch)

	_, err = store.DiscardBatchItemExpecting(ctx, server.ID, batch.ID, row.ID, batch.Revision)
	require.ErrorIs(t, err, ErrUpdateBatchConflict, "the applied engine item must not be discarded")
	require.Contains(t, err.Error(), "already applied")

	err = store.DiscardOpenUpdateBatchExpecting(ctx, server.ID, batch.ID, batch.Revision)
	require.ErrorIs(t, err, ErrUpdateBatchConflict, "whole-batch discard must not erase the marker")
	require.Contains(t, err.Error(), "applied runtime engine change")
	require.Contains(t, err.Error(), "recreate the container")

	got, err := store.GetStagedRuntimeChange(ctx, row.ID)
	require.NoError(t, err)
	assert.Equal(t, StagedStatusApplied, got.Status)
	pending, err := store.HasAppliedRuntimeEngineChange(ctx, server.ID)
	require.NoError(t, err)
	assert.True(t, pending, "the crash marker survives the refused discard")
	open, err := store.OpenUpdateBatch(ctx, server.ID)
	require.NoError(t, err)
	require.NotNil(t, open)
}

func TestDiscardAllowsAppliedNameOnlyRuntimeItem(t *testing.T) {
	ctx := context.Background()
	store, server := newRuntimeTestStore(t, "runtime-applied-discard-name")
	row, err := store.StageServerRuntimeUpdateExpectingRevision(ctx, server.ID, map[string]any{
		RuntimeFieldName: "Renamed",
	}, UpdateWindowNextRestart, nil, 0, "", 0)
	require.NoError(t, err)
	_, _, err = store.ApplyStagedRuntimeChange(ctx, row.ID)
	require.NoError(t, err)
	batch, err := store.OpenUpdateBatch(ctx, server.ID)
	require.NoError(t, err)
	require.NotNil(t, batch)

	_, err = store.DiscardBatchItemExpecting(ctx, server.ID, batch.ID, row.ID, batch.Revision)
	require.NoError(t, err, "a name-only applied row owns no container spec and can be discarded")
	got, err := store.GetStagedRuntimeChange(ctx, row.ID)
	require.NoError(t, err)
	assert.Equal(t, StagedStatusDiscarded, got.Status)
	open, err := store.OpenUpdateBatch(ctx, server.ID)
	require.NoError(t, err)
	require.Nil(t, open, "discarding the last name-only item closes the batch")

	// The whole-batch path must accept the same name-only state.
	row, err = store.StageServerRuntimeUpdateExpectingRevision(ctx, server.ID, map[string]any{
		RuntimeFieldName: "Renamed Again",
	}, UpdateWindowNextRestart, nil, 0, "", 0)
	require.NoError(t, err)
	_, _, err = store.ApplyStagedRuntimeChange(ctx, row.ID)
	require.NoError(t, err)
	batch, err = store.OpenUpdateBatch(ctx, server.ID)
	require.NoError(t, err)
	require.NotNil(t, batch)
	require.NoError(t, store.DiscardOpenUpdateBatchExpecting(ctx, server.ID, batch.ID, batch.Revision))
	got, err = store.GetStagedRuntimeChange(ctx, row.ID)
	require.NoError(t, err)
	assert.Equal(t, StagedStatusApplied, got.Status, "applied rows stay as history; the closed batch drops the marker")
	open, err = store.OpenUpdateBatch(ctx, server.ID)
	require.NoError(t, err)
	require.Nil(t, open)
}

func TestAppliedEngineRuntimeBatchRefusesRetargetAndCronJoin(t *testing.T) {
	ctx := context.Background()
	store, server := newRuntimeTestStore(t, "runtime-applied-guards")
	row, err := store.StageServerRuntimeUpdateExpectingRevision(ctx, server.ID, map[string]any{
		RuntimeFieldMCVersion: "1.20.6",
	}, UpdateWindowNextRestart, nil, 0, "", 0)
	require.NoError(t, err)
	_, _, err = store.ApplyStagedRuntimeChange(ctx, row.ID)
	require.NoError(t, err)
	batch, err := store.OpenUpdateBatch(ctx, server.ID)
	require.NoError(t, err)
	require.NotNil(t, batch)
	when := time.Now().Add(time.Hour).UTC()

	_, err = store.UpdateOpenBatchWindow(ctx, server.ID, batch.ID, UpdateWindowAtTime, &when, 0, batch.Revision)
	require.ErrorIs(t, err, ErrUpdateBatchConflict)
	_, err = store.UpdateOpenBatchWindow(ctx, server.ID, batch.ID, UpdateWindowIdle, nil, 10, batch.Revision)
	require.ErrorIs(t, err, ErrUpdateBatchConflict)

	_, err = store.StageConfigChange(ctx, server.ID, map[string]any{"motd": "cron"}, StagedApplyScheduled, "0 3 * * *")
	require.ErrorIs(t, err, ErrUpdateBatchConflict, "a legacy cron row must not join an applied engine batch")
	_, err = store.StageServerConfigUpdate(ctx, server.ID, map[string]any{"motd": "timed"}, UpdateWindowAtTime, &when, 0)
	require.ErrorIs(t, err, ErrUpdateBatchConflict, "a timed config must not retarget an applied engine batch")

	updated, err := store.UpdateOpenBatchWindow(ctx, server.ID, batch.ID, UpdateWindowNextRestart, nil, 0, batch.Revision)
	require.NoError(t, err, "the existing next-restart-only contract stays available")
	require.Equal(t, string(UpdateWindowNextRestart), updated.Window)
}

func TestConsumeAppliedRuntimeEngineKeepsOtherStagedItems(t *testing.T) {
	ctx := context.Background()
	store, server := newRuntimeTestStore(t, "runtime-consume")
	row, err := store.StageServerRuntimeUpdateExpectingRevision(ctx, server.ID, map[string]any{
		RuntimeFieldMCVersion: "1.20.6",
	}, UpdateWindowNextRestart, nil, 0, "", 0)
	require.NoError(t, err)
	batch, err := store.OpenUpdateBatch(ctx, server.ID)
	require.NoError(t, err)
	require.NotNil(t, batch)
	_, err = store.StageServerConfigUpdateExpectingRevision(ctx, server.ID, map[string]any{"motd": "later"}, UpdateWindowNextRestart, nil, 0, batch.ID, batch.Revision)
	require.NoError(t, err)
	_, _, err = store.ApplyStagedRuntimeChange(ctx, row.ID)
	require.NoError(t, err)
	pending, err := store.HasAppliedRuntimeEngineChange(ctx, server.ID)
	require.NoError(t, err)
	require.True(t, pending)

	consumed, err := store.ConsumeAppliedRuntimeEngineChanges(ctx, server.ID)
	require.NoError(t, err)
	require.EqualValues(t, 1, consumed)
	pending, err = store.HasAppliedRuntimeEngineChange(ctx, server.ID)
	require.NoError(t, err)
	require.False(t, pending, "the marker is consumed after one successful replacement")

	got, err := store.GetStagedRuntimeChange(ctx, row.ID)
	require.NoError(t, err)
	assert.Equal(t, StagedStatusConsumed, got.Status)
	configs, err := store.ListBatchConfig(ctx, batch.ID)
	require.NoError(t, err)
	require.Len(t, configs, 1, "unrelated staged items stay pending")
	open, err := store.OpenUpdateBatch(ctx, server.ID)
	require.NoError(t, err)
	require.NotNil(t, open)

	consumed, err = store.ConsumeAppliedRuntimeEngineChanges(ctx, server.ID)
	require.NoError(t, err)
	require.Zero(t, consumed, "consuming is idempotent")
}

func TestRuntimeBatchCannotRetargetToTimedOrIdleWindow(t *testing.T) {
	ctx := context.Background()
	store, server := newRuntimeTestStore(t, "runtime-retarget-window")
	_, err := store.StageServerRuntimeUpdateExpectingRevision(ctx, server.ID, map[string]any{
		RuntimeFieldName: "Scheduled",
	}, UpdateWindowNextRestart, nil, 0, "", 0)
	require.NoError(t, err)
	batch, err := store.OpenUpdateBatch(ctx, server.ID)
	require.NoError(t, err)
	require.NotNil(t, batch)
	when := time.Now().Add(time.Hour).UTC()

	_, err = store.UpdateOpenBatchWindow(ctx, server.ID, batch.ID, UpdateWindowAtTime, &when, 0, batch.Revision)
	require.ErrorIs(t, err, ErrUpdateBatchConflict)
	_, err = store.UpdateOpenBatchWindow(ctx, server.ID, batch.ID, UpdateWindowIdle, nil, 10, batch.Revision)
	require.ErrorIs(t, err, ErrUpdateBatchConflict)

	updated, err := store.UpdateOpenBatchWindow(ctx, server.ID, batch.ID, UpdateWindowNextRestart, nil, 0, batch.Revision)
	require.NoError(t, err, "the existing next-restart-only contract stays available")
	require.Equal(t, string(UpdateWindowNextRestart), updated.Window)
}

func TestRuntimeBatchRefusesCronAndTimedConfigJoin(t *testing.T) {
	ctx := context.Background()
	store, server := newRuntimeTestStore(t, "runtime-retarget-config")
	_, err := store.StageServerRuntimeUpdateExpectingRevision(ctx, server.ID, map[string]any{
		RuntimeFieldName: "Scheduled",
	}, UpdateWindowNextRestart, nil, 0, "", 0)
	require.NoError(t, err)
	batch, err := store.OpenUpdateBatch(ctx, server.ID)
	require.NoError(t, err)

	_, err = store.StageConfigChange(ctx, server.ID, map[string]any{"motd": "cron"}, StagedApplyScheduled, "0 3 * * *")
	require.ErrorIs(t, err, ErrUpdateBatchConflict, "a cron config must not join a runtime batch")

	when := time.Now().Add(time.Hour).UTC()
	_, err = store.StageServerConfigUpdate(ctx, server.ID, map[string]any{"motd": "timed"}, UpdateWindowAtTime, &when, 0)
	require.ErrorIs(t, err, ErrUpdateBatchConflict, "a timed config must not retarget a runtime batch")

	open, err := store.OpenUpdateBatch(ctx, server.ID)
	require.NoError(t, err)
	require.NotNil(t, open)
	require.Equal(t, batch.ID, open.ID)
	require.Equal(t, string(UpdateWindowNextRestart), open.Window)
}

func TestStageServerRuntimeUpdateRejectsUnknownAndEmptyFields(t *testing.T) {
	ctx := context.Background()
	store, server := newRuntimeTestStore(t, "runtime-invalid")

	_, err := store.StageServerRuntimeUpdateExpectingRevision(ctx, server.ID, map[string]any{
		"motd": "not-runtime",
	}, UpdateWindowNextRestart, nil, 0, "", 0)
	require.ErrorContains(t, err, "unknown runtime field")

	_, err = store.StageServerRuntimeUpdateExpectingRevision(ctx, server.ID, map[string]any{
		RuntimeFieldName: "  ",
	}, UpdateWindowNextRestart, nil, 0, "", 0)
	require.ErrorContains(t, err, "server name is required")

	_, err = store.StageServerRuntimeUpdateExpectingRevision(ctx, server.ID, map[string]any{
		RuntimeFieldMCVersion: "1.21.1",
	}, UpdateWindowNextRestart, nil, 0, "", 0)
	require.ErrorContains(t, err, "no differences")
}
