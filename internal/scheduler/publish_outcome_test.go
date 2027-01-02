// SPDX-License-Identifier: MPL-2.0
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.

package scheduler

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	storage "carbonmine.dev/panel/internal/db"
	"carbonmine.dev/panel/internal/docker"
	"carbonmine.dev/panel/internal/module"
	"carbonmine.dev/panel/internal/platform/logger"
	"carbonmine.dev/panel/internal/serverruntime"
	"carbonmine.dev/panel/internal/staging"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func TestClassifyRecreateFailureKeepsPreAcceptanceFailuresDefinite(t *testing.T) {
	old := &docker.RecreateContainerResult{NewContainerID: "old"}
	require.False(t, staging.IsUncertainPublish(classifyRecreateFailure("old", old, errors.New("invalid port"))))
	require.True(t, staging.IsUncertainPublish(classifyRecreateFailure("old", old, context.DeadlineExceeded)))
	require.True(t, staging.IsUncertainPublish(classifyRecreateFailure("old", &docker.RecreateContainerResult{NewContainerID: "replacement"}, errors.New("start failed"))))
	require.True(t, staging.IsUncertainPublish(classifyRecreateFailure("old", nil, errors.New("daemon disconnected"))))
	require.True(t, staging.IsUncertainPublish(classifyRecreateFailure("old", old, &serverruntime.RecreationError{Persistence: errors.New("identity save failed")})))
}

// A module recreate that failed before any container mutation must keep the
// existing compensation path. Only a failure that may have started after the
// old container was replaced is uncertain and retains the batch.
func TestPublishStagedBatchModuleFailuresDetermineOutcome(t *testing.T) {
	for _, tc := range []struct {
		name        string
		recreateErr error
		uncertain   bool
	}{
		{
			name:        "definite pre-mutation failure compensates",
			recreateErr: errors.Join(module.ErrModuleRecreatePreMutation, errors.New("module template lookup failed")),
			uncertain:   false,
		},
		{
			name:        "post-replacement timeout retains",
			recreateErr: context.DeadlineExceeded,
			uncertain:   true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			store := setupTestStore(t)
			t.Cleanup(func() { _ = store.Close() })

			server := &storage.Server{
				ID: "srv-" + tc.name, Name: "server", NodeID: "local",
				Status: storage.StatusStopped, DataPath: t.TempDir(),
			}
			require.NoError(t, store.CreateServer(ctx, server))
			moduleID := "mod-" + tc.name
			seedSchedulerModule(t, store, server.ID, moduleID, "tmpl-"+tc.name, false, "")
			seedStagedPublishBatch(t, store, server, moduleID)
			batch, err := store.OpenUpdateBatch(ctx, server.ID)
			require.NoError(t, err)
			require.NotNil(t, batch)

			scheduler := NewScheduler(store, nil, nil, nil, nil, logger.New())
			scheduler.SetModuleRecreator(func(context.Context, string) error { return tc.recreateErr })

			err = staging.ApplyBatch(ctx, store, nil, server, *batch, scheduler.publishStagedBatch)
			require.Error(t, err)
			require.Equal(t, tc.uncertain, staging.IsUncertainPublish(err))

			body, readErr := os.ReadFile(filepath.Join(server.DataPath, "keep.txt"))
			require.NoError(t, readErr)
			cfg, cfgErr := store.GetServerConfig(ctx, server.ID)
			require.NoError(t, cfgErr)
			require.NotNil(t, cfg.MOTD)
			live, modErr := store.GetModule(ctx, moduleID)
			require.NoError(t, modErr)
			open, openErr := store.OpenUpdateBatch(ctx, server.ID)
			require.NoError(t, openErr)
			require.NotNil(t, open, "the batch stays open in both outcomes")
			active, activeErr := store.ListActiveServerOperations(ctx)
			require.NoError(t, activeErr)

			if tc.uncertain {
				require.Equal(t, "new", string(body), "an uncertain module outcome must not restore live files")
				require.Equal(t, "staged", *cfg.MOTD, "an uncertain module outcome must not revert applied config")
				require.Equal(t, 1024, live.Memory, "an uncertain module outcome must not restore the live module row")
				require.DirExists(t, filepath.Join(server.DataPath, ".carbon-panel", "undo", batch.ID))
				require.Len(t, active, 1)
				require.Equal(t, storage.ServerOperationExecuting, active[0].Phase)
				require.Contains(t, active[0].LastError, "uncertain")
				return
			}

			require.Equal(t, "old", string(body), "a definite module failure restores live files")
			require.Equal(t, "old", *cfg.MOTD, "a definite module failure reverts applied config")
			require.Equal(t, 512, live.Memory, "a definite module failure restores the live module row")
			require.NoDirExists(t, filepath.Join(server.DataPath, ".carbon-panel", "undo", batch.ID))
			require.Empty(t, active, "a definite module failure releases the journal lock")
		})
	}
}

// Once an earlier module container has been recreated, a later module's
// definite pre-mutation failure must not run the batch-wide module undo: that
// would put the earlier row back (for example memory 1024 -> 512) under a
// runtime that already runs the staged value. The batch, snapshot and journal
// stay for identity reconciliation instead.
// Both module containers in this batch are replaced before the live server
// config read fails. The read happens after the recreate loop, so a plain error
// would run the batch-wide undo and put mod-a back to 512 under the runtime that
// already runs 1024. It must be an uncertain outcome instead.
func TestApplyBatchConfigReadFailureAfterModuleRecreateRetainsEarlierModule(t *testing.T) {
	ctx := context.Background()
	store := setupTestStore(t)
	t.Cleanup(func() { _ = store.Close() })

	server := &storage.Server{
		ID: "srv-config-read", Name: "server", NodeID: "local", Port: 25565,
		Status: storage.StatusStopped, ContainerID: "original", DataPath: t.TempDir(),
	}
	require.NoError(t, store.CreateServer(ctx, server))
	// Stage the config before the content: admission refuses a conflicting
	// window once the open batch has reviewed content, and this fixture only
	// needs both rows in one at-time batch.
	when := time.Now().Add(-time.Minute).UTC()
	_, err := store.StageServerConfigUpdate(ctx, server.ID, map[string]any{"motd": "staged"}, storage.UpdateWindowAtTime, &when, 0)
	require.NoError(t, err)
	stageSchedulerFile(t, store, server, "keep.txt", "new")
	for _, moduleID := range []string{"mod-a", "mod-b"} {
		seedSchedulerModule(t, store, server.ID, moduleID, "tmpl-"+moduleID, false, "")
		live, getErr := store.GetModule(ctx, moduleID)
		require.NoError(t, getErr)
		live.Memory = 512
		require.NoError(t, store.UpdateModule(ctx, live))
	}
	for _, staged := range []struct {
		moduleID string
		memory   int
	}{{"mod-a", 1024}, {"mod-b", 2048}} {
		_, stageErr := staging.StageModuleChange(ctx, store, server, staged.moduleID,
			"module "+staged.moduleID, true,
			map[string]staging.ModuleField{"memory": {Base: 512, Value: staged.memory}})
		require.NoError(t, stageErr)
		// ListBatchContent orders by created_at; keep the recreate order stable.
		time.Sleep(2 * time.Millisecond)
	}
	batch, err := store.OpenUpdateBatch(ctx, server.ID)
	require.NoError(t, err)
	require.NotNil(t, batch)

	readErr := errors.New("server configuration read unavailable")
	failConfigRead := false
	require.NoError(t, store.DB().Callback().Query().Before("gorm:query").Register("test:fail_after_module_recreate", func(tx *gorm.DB) {
		if failConfigRead && tx.Statement.Schema != nil && tx.Statement.Schema.Table == "server_configs" {
			_ = tx.AddError(readErr)
		}
	}))

	client, err := docker.NewClient("tcp://127.0.0.1:1", logger.New())
	require.NoError(t, err)
	t.Cleanup(func() { _ = client.Close() })
	scheduler := NewScheduler(store, client, nil, nil, nil, logger.New())
	var recreated []string
	scheduler.SetModuleRecreator(func(_ context.Context, moduleID string) error {
		recreated = append(recreated, moduleID)
		if len(recreated) == 2 {
			// Fail only the config read after the module loop has recreated
			// every container, mirroring the review's transient probe.
			failConfigRead = true
		}
		return nil
	})

	err = staging.ApplyBatch(ctx, store, nil, server, *batch, scheduler.publishStagedBatch)
	failConfigRead = false
	require.Error(t, err)
	require.ErrorIs(t, err, readErr)
	require.Equal(t, []string{"mod-a", "mod-b"}, recreated, "both module containers were recreated before the read failed")
	require.True(t, staging.IsUncertainPublish(err), "a post-recreate config read failure must retain the batch; got %v", err)

	a, err := store.GetModule(ctx, "mod-a")
	require.NoError(t, err)
	require.Equal(t, 1024, a.Memory, "the already-recreated module row must not be reverted under its replacement runtime")
	b, err := store.GetModule(ctx, "mod-b")
	require.NoError(t, err)
	require.Equal(t, 2048, b.Memory, "applied module rows stay for identity reconciliation")
	body, err := os.ReadFile(filepath.Join(server.DataPath, "keep.txt"))
	require.NoError(t, err)
	require.Equal(t, "new", string(body), "live files stay under the retained batch")
	cfg, err := store.GetServerConfig(ctx, server.ID)
	require.NoError(t, err)
	require.NotNil(t, cfg.MOTD)
	require.Equal(t, "staged", *cfg.MOTD, "applied config stays under the retained batch")

	open, err := store.OpenUpdateBatch(ctx, server.ID)
	require.NoError(t, err)
	require.NotNil(t, open, "the batch stays open for identity reconciliation")
	require.DirExists(t, filepath.Join(server.DataPath, ".carbon-panel", "undo", batch.ID), "the undo snapshot is retained")
	active, err := store.ListActiveServerOperations(ctx)
	require.NoError(t, err)
	require.Len(t, active, 1)
	require.Equal(t, storage.ServerOperationExecuting, active[0].Phase)
	require.Contains(t, active[0].LastError, "uncertain")
}

func seedPublishModuleWithMemory(t *testing.T, ctx context.Context, store *storage.Store, serverID, moduleID, templateID string, memory int, hostExtension bool) {
	t.Helper()
	seedSchedulerModule(t, store, serverID, moduleID, templateID, hostExtension, "")
	live, err := store.GetModule(ctx, moduleID)
	require.NoError(t, err)
	live.Memory = memory
	require.NoError(t, store.UpdateModule(ctx, live))
}

func stagePublishModuleMemory(t *testing.T, ctx context.Context, store *storage.Store, server *storage.Server, moduleID string, from, to int) {
	t.Helper()
	_, err := staging.StageModuleChange(ctx, store, server, moduleID, "module "+moduleID, true,
		map[string]staging.ModuleField{"memory": {Base: from, Value: to}})
	require.NoError(t, err)
	// ListBatchContent orders by created_at; keep the recreate order stable.
	time.Sleep(2 * time.Millisecond)
}

// newDeniedHostExtensionFixture builds a two-module batch where mod-a recreates
// before mod-b's host-extension approval is denied.
func newDeniedHostExtensionFixture(t *testing.T, ctx context.Context, store *storage.Store, serverID string) (*storage.Server, *storage.ServerUpdateBatch, *Scheduler, *[]string) {
	t.Helper()
	server := &storage.Server{
		ID: serverID, Name: "server", NodeID: "local",
		Status: storage.StatusStopped, DataPath: t.TempDir(),
	}
	require.NoError(t, store.CreateServer(ctx, server))
	stageSchedulerFile(t, store, server, "keep.txt", "new")
	seedPublishModuleWithMemory(t, ctx, store, server.ID, "mod-a", "tmpl-mod-a", 512, false)
	seedPublishModuleWithMemory(t, ctx, store, server.ID, "mod-b", "tmpl-mod-b", 512, true)
	stagePublishModuleMemory(t, ctx, store, server, "mod-a", 512, 1024)
	stagePublishModuleMemory(t, ctx, store, server, "mod-b", 512, 2048)
	batch, err := store.OpenUpdateBatch(ctx, server.ID)
	require.NoError(t, err)
	require.NotNil(t, batch)

	scheduler := NewScheduler(store, nil, nil, nil, nil, logger.New())
	recreated := &[]string{}
	scheduler.SetModuleRecreator(func(_ context.Context, moduleID string) error {
		*recreated = append(*recreated, moduleID)
		return nil
	})
	return server, batch, scheduler, recreated
}

// A host-extension denial after an earlier module container was recreated is
// uncertain: the batch-wide undo would restore mod-a to 512 under the
// replacement that already runs 1024.
func TestApplyBatchHostExtensionDenialAfterModuleRecreateRetainsEarlierModule(t *testing.T) {
	ctx := context.Background()
	store := setupTestStore(t)
	t.Cleanup(func() { _ = store.Close() })
	server, batch, scheduler, recreated := newDeniedHostExtensionFixture(t, ctx, store, "srv-denied-after-recreate")

	err := staging.ApplyBatch(ctx, store, nil, server, *batch, scheduler.publishStagedBatch)
	require.Error(t, err)
	require.True(t, module.IsHostExtensionProvisioningDenied(err), "the denial must remain the cause; got %v", err)
	require.True(t, staging.IsUncertainPublish(err), "a post-recreate host-extension denial must retain the batch")
	require.Equal(t, []string{"mod-a"}, *recreated, "the denied module must not reach its recreate callback")

	a, err := store.GetModule(ctx, "mod-a")
	require.NoError(t, err)
	require.Equal(t, 1024, a.Memory, "the already-recreated module row must not be reverted")
	b, err := store.GetModule(ctx, "mod-b")
	require.NoError(t, err)
	require.Equal(t, 2048, b.Memory, "all applied module rows stay for identity reconciliation")
	body, err := os.ReadFile(filepath.Join(server.DataPath, "keep.txt"))
	require.NoError(t, err)
	require.Equal(t, "new", string(body), "live files stay under the retained batch")

	open, err := store.OpenUpdateBatch(ctx, server.ID)
	require.NoError(t, err)
	require.NotNil(t, open, "the batch stays open for identity reconciliation")
	require.DirExists(t, filepath.Join(server.DataPath, ".carbon-panel", "undo", batch.ID), "the undo snapshot is retained")
	active, err := store.ListActiveServerOperations(ctx)
	require.NoError(t, err)
	require.Len(t, active, 1)
	require.Equal(t, storage.ServerOperationExecuting, active[0].Phase)
	require.Contains(t, active[0].LastError, "uncertain")
	requireAuditDenial(t, store, "mod-b")
}

// A proven definite server-recreate failure is promoted to uncertain once an
// earlier module container was recreated, so the module row is not undone
// underneath its replacement runtime.
func TestApplyBatchDefiniteServerRecreateFailureAfterModuleRecreateIsUncertain(t *testing.T) {
	ctx := context.Background()
	store := setupTestStore(t)
	t.Cleanup(func() { _ = store.Close() })

	server := &storage.Server{
		ID: "srv-definite-after-module", Name: "server", NodeID: "local",
		// Port 0 makes validateServerPorts reject the recreation before any
		// daemon call, which classifyRecreateFailure treats as definite.
		Status: storage.StatusStopped, ContainerID: "original", DataPath: t.TempDir(),
	}
	require.NoError(t, store.CreateServer(ctx, server))
	// Stage the config before the content: admission refuses a conflicting
	// window once the open batch has reviewed content, and this fixture only
	// needs both rows in one at-time batch.
	when := time.Now().Add(-time.Minute).UTC()
	_, err := store.StageServerConfigUpdate(ctx, server.ID, map[string]any{"motd": "staged"}, storage.UpdateWindowAtTime, &when, 0)
	require.NoError(t, err)
	stageSchedulerFile(t, store, server, "keep.txt", "new")
	seedPublishModuleWithMemory(t, ctx, store, server.ID, "mod-a", "tmpl-mod-a", 512, false)
	stagePublishModuleMemory(t, ctx, store, server, "mod-a", 512, 1024)
	batch, err := store.OpenUpdateBatch(ctx, server.ID)
	require.NoError(t, err)
	require.NotNil(t, batch)

	client, err := docker.NewClient("tcp://127.0.0.1:1", logger.New())
	require.NoError(t, err)
	t.Cleanup(func() { _ = client.Close() })
	scheduler := NewScheduler(store, client, nil, nil, nil, logger.New())
	var recreated []string
	scheduler.SetModuleRecreator(func(_ context.Context, moduleID string) error {
		recreated = append(recreated, moduleID)
		return nil
	})

	err = staging.ApplyBatch(ctx, store, nil, server, *batch, scheduler.publishStagedBatch)
	require.Error(t, err)
	require.Equal(t, []string{"mod-a"}, recreated)
	require.Contains(t, err.Error(), "invalid container port", "the server recreate must fail definitely")
	require.True(t, staging.IsUncertainPublish(err), "a definite server failure after a module recreate must retain the batch")

	a, err := store.GetModule(ctx, "mod-a")
	require.NoError(t, err)
	require.Equal(t, 1024, a.Memory, "the already-recreated module row must not be reverted")
	body, err := os.ReadFile(filepath.Join(server.DataPath, "keep.txt"))
	require.NoError(t, err)
	require.Equal(t, "new", string(body), "live files stay under the retained batch")
	cfg, err := store.GetServerConfig(ctx, server.ID)
	require.NoError(t, err)
	require.NotNil(t, cfg.MOTD)
	require.Equal(t, "staged", *cfg.MOTD, "applied config stays under the retained batch")

	open, err := store.OpenUpdateBatch(ctx, server.ID)
	require.NoError(t, err)
	require.NotNil(t, open, "the batch stays open for identity reconciliation")
	require.DirExists(t, filepath.Join(server.DataPath, ".carbon-panel", "undo", batch.ID), "the undo snapshot is retained")
	active, err := store.ListActiveServerOperations(ctx)
	require.NoError(t, err)
	require.Len(t, active, 1)
	require.Equal(t, storage.ServerOperationExecuting, active[0].Phase)
	require.Contains(t, active[0].LastError, "uncertain")
}

// Once a retained batch owns the active operation lock, a second ApplyBatch
// must not recreate anything or touch the earlier row.
func TestApplyBatchSecondAttemptAgainstRetainedBatchIsRefused(t *testing.T) {
	ctx := context.Background()
	store := setupTestStore(t)
	t.Cleanup(func() { _ = store.Close() })
	server, batch, scheduler, recreated := newDeniedHostExtensionFixture(t, ctx, store, "srv-second-attempt")

	err := staging.ApplyBatch(ctx, store, nil, server, *batch, scheduler.publishStagedBatch)
	require.Error(t, err)
	require.True(t, staging.IsUncertainPublish(err))
	require.Equal(t, []string{"mod-a"}, *recreated)

	retryErr := staging.ApplyBatch(ctx, store, nil, server, *batch, scheduler.publishStagedBatch)
	require.Error(t, retryErr)
	require.ErrorIs(t, retryErr, storage.ErrActiveOperation, "the retained journal lock refuses a second publication")
	require.Equal(t, []string{"mod-a"}, *recreated, "the refused attempt must not recreate any module")
	a, err := store.GetModule(ctx, "mod-a")
	require.NoError(t, err)
	require.Equal(t, 1024, a.Memory, "the earlier row stays under the retained runtime")
}

func TestStagedPublishConfigOutcome(t *testing.T) {
	readErr := errors.New("read failed")
	cfg := &storage.ServerConfig{ID: "cfg"}
	for _, tc := range []struct {
		name      string
		recreated int
		cfg       *storage.ServerConfig
		readErr   error
		uncertain bool
		wantEmpty bool
	}{
		{name: "no recreate keeps a successful read", cfg: cfg},
		{name: "recreate keeps a successful read", recreated: 1, cfg: cfg},
		{name: "no recreate keeps a read failure definite", readErr: readErr},
		{name: "recreate makes a read failure uncertain", recreated: 1, readErr: readErr, uncertain: true},
		{name: "no recreate keeps an empty config definite", wantEmpty: true},
		{name: "recreate makes an empty config uncertain", recreated: 1, wantEmpty: true, uncertain: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := stagedPublishConfig(tc.recreated, tc.cfg, tc.readErr)
			if tc.readErr == nil && !tc.wantEmpty {
				require.NoError(t, err)
				require.Same(t, tc.cfg, got)
				return
			}
			require.Error(t, err)
			require.Nil(t, got)
			require.Equal(t, tc.uncertain, staging.IsUncertainPublish(err))
			if tc.readErr != nil {
				require.ErrorIs(t, err, readErr)
			} else {
				require.Contains(t, err.Error(), "server configuration is empty")
			}
		})
	}
}

func TestApplyBatchMultiModuleDefiniteFailureAfterRecreateRetainsEarlierModule(t *testing.T) {
	ctx := context.Background()
	store := setupTestStore(t)
	t.Cleanup(func() { _ = store.Close() })

	server := &storage.Server{
		ID: "srv-multi-module", Name: "server", NodeID: "local",
		Status: storage.StatusStopped, DataPath: t.TempDir(),
	}
	require.NoError(t, store.CreateServer(ctx, server))
	stageSchedulerFile(t, store, server, "keep.txt", "new")
	for _, moduleID := range []string{"mod-a", "mod-b"} {
		templateID := "tmpl-" + moduleID
		require.NoError(t, store.DB().Create(&storage.ModuleTemplate{
			ID: templateID, Name: templateID, DockerImage: "example/extension:test",
		}).Error)
		require.NoError(t, store.DB().Create(&storage.Module{
			ID: moduleID, Name: moduleID, ServerID: server.ID, TemplateID: templateID,
			NodeID: "local", Status: storage.ModuleStatusRunning, ContainerID: "existing", Memory: 512,
		}).Error)
	}
	for _, staged := range []struct {
		moduleID string
		memory   int
	}{{"mod-a", 1024}, {"mod-b", 2048}} {
		_, err := staging.StageModuleChange(ctx, store, server, staged.moduleID,
			"module "+staged.moduleID, true,
			map[string]staging.ModuleField{"memory": {Base: 512, Value: staged.memory}})
		require.NoError(t, err)
		// ListBatchContent orders by created_at; keep the recreate order stable.
		time.Sleep(2 * time.Millisecond)
	}
	batch, err := store.OpenUpdateBatch(ctx, server.ID)
	require.NoError(t, err)
	require.NotNil(t, batch)

	var recreated []string
	scheduler := NewScheduler(store, nil, nil, nil, nil, logger.New())
	scheduler.SetModuleRecreator(func(_ context.Context, moduleID string) error {
		recreated = append(recreated, moduleID)
		if moduleID == "mod-b" {
			return errors.Join(module.ErrModuleRecreatePreMutation, errors.New("module template lookup failed before mutation"))
		}
		return nil
	})

	err = staging.ApplyBatch(ctx, store, nil, server, *batch, scheduler.publishStagedBatch)
	require.Error(t, err)
	require.Equal(t, []string{"mod-a", "mod-b"}, recreated, "modules are recreated in plan order")
	require.True(t, staging.IsUncertainPublish(err), "a definite later-module failure after a successful recreate retains the batch")

	a, err := store.GetModule(ctx, "mod-a")
	require.NoError(t, err)
	require.Equal(t, 1024, a.Memory, "the already-recreated module row must not be reverted")
	b, err := store.GetModule(ctx, "mod-b")
	require.NoError(t, err)
	require.Equal(t, 2048, b.Memory, "all applied rows stay for identity reconciliation")
	body, err := os.ReadFile(filepath.Join(server.DataPath, "keep.txt"))
	require.NoError(t, err)
	require.Equal(t, "new", string(body), "live files stay under the retained batch")

	open, err := store.OpenUpdateBatch(ctx, server.ID)
	require.NoError(t, err)
	require.NotNil(t, open, "the batch stays open for identity reconciliation")
	require.DirExists(t, filepath.Join(server.DataPath, ".carbon-panel", "undo", batch.ID), "the undo snapshot is retained")
	active, err := store.ListActiveServerOperations(ctx)
	require.NoError(t, err)
	require.Len(t, active, 1)
	require.Equal(t, storage.ServerOperationExecuting, active[0].Phase)
	require.Contains(t, active[0].LastError, "uncertain")
}
