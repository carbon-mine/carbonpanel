// SPDX-License-Identifier: MPL-2.0
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.

package scheduler

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"carbonmine.dev/panel/internal/activity"
	storage "carbonmine.dev/panel/internal/db"
	"carbonmine.dev/panel/internal/docker"
	"carbonmine.dev/panel/internal/module"
	"carbonmine.dev/panel/internal/platform/logger"
	"carbonmine.dev/panel/internal/staging"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func seedSchedulerModule(t *testing.T, store *storage.Store, serverID, moduleID, templateID string, hostExtension bool, marker string) {
	t.Helper()
	metadata := map[string]string(nil)
	if hostExtension {
		metadata = map[string]string{docker.ModuleSecurityProfileMetadataKey: docker.ModuleProfileHostExtension}
	}
	require.NoError(t, store.DB().Create(&storage.ModuleTemplate{
		ID: templateID, Name: templateID, DockerImage: "example/extension:test",
		Metadata: metadata,
	}).Error)
	require.NoError(t, store.DB().Create(&storage.Module{
		ID: moduleID, Name: moduleID, ServerID: serverID, TemplateID: templateID,
		NodeID: "local", Status: storage.ModuleStatusRunning, ContainerID: "existing",
		HostExtensionApproval: marker,
	}).Error)
}

func TestPublishStagedBatchDeniesHostExtensionWithoutApproval(t *testing.T) {
	ctx := context.Background()
	store := setupTestStore(t)
	t.Cleanup(func() { _ = store.Close() })
	server := &storage.Server{ID: "srv-publish", Name: "server", NodeID: "local", Status: storage.StatusStopped}
	require.NoError(t, store.CreateServer(ctx, server))
	seedSchedulerModule(t, store, server.ID, "mod-publish", "tmpl-host", true, "")

	scheduler := NewScheduler(store, nil, nil, nil, nil, logger.New())
	calls := 0
	scheduler.SetModuleRecreator(func(context.Context, string) error {
		calls++
		return nil
	})

	err := scheduler.publishStagedBatch(ctx, server, staging.Plan{ModuleIDs: []string{"mod-publish"}})
	require.Error(t, err)
	require.True(t, module.IsHostExtensionProvisioningDenied(err))
	require.Zero(t, calls, "a denial must not reach the module recreate callback")
	requireAuditDenial(t, store, "mod-publish")
	stopped, err := store.GetModule(ctx, "mod-publish")
	require.NoError(t, err)
	require.Equal(t, storage.ModuleStatusStopped, stopped.Status, "a denial leaves the module stopped")
}

func TestPublishStagedBatchAllowsHostExtensionWithMatchingApproval(t *testing.T) {
	ctx := context.Background()
	store := setupTestStore(t)
	t.Cleanup(func() { _ = store.Close() })
	server := &storage.Server{ID: "srv-allowed", Name: "server", NodeID: "local", Status: storage.StatusStopped}
	require.NoError(t, store.CreateServer(ctx, server))
	template := &storage.ModuleTemplate{
		ID: "tmpl-allowed", Name: "tmpl-allowed", DockerImage: "example/extension:test",
		Metadata: map[string]string{docker.ModuleSecurityProfileMetadataKey: docker.ModuleProfileHostExtension},
	}
	require.NoError(t, store.DB().Create(template).Error)
	approval, ok := module.BuildHostExtensionApproval(template, "user-1", "operator", false)
	require.True(t, ok)
	require.NoError(t, store.DB().Create(&storage.Module{
		ID: "mod-allowed", Name: "module", ServerID: server.ID, TemplateID: template.ID,
		NodeID: "local", Status: storage.ModuleStatusRunning, ContainerID: "existing",
		HostExtensionApproval: approval,
	}).Error)

	scheduler := NewScheduler(store, nil, nil, nil, nil, logger.New())
	calls := 0
	scheduler.SetModuleRecreator(func(context.Context, string) error {
		calls++
		return nil
	})
	require.NoError(t, scheduler.publishStagedBatch(ctx, server, staging.Plan{ModuleIDs: []string{"mod-allowed"}}))
	require.Equal(t, 1, calls)
}

func TestPublishStagedBatchBaselineNeedsNoApproval(t *testing.T) {
	ctx := context.Background()
	store := setupTestStore(t)
	t.Cleanup(func() { _ = store.Close() })
	server := &storage.Server{ID: "srv-baseline", Name: "server", NodeID: "local", Status: storage.StatusStopped}
	require.NoError(t, store.CreateServer(ctx, server))
	seedSchedulerModule(t, store, server.ID, "mod-baseline", "tmpl-baseline", false, "")

	scheduler := NewScheduler(store, nil, nil, nil, nil, logger.New())
	calls := 0
	scheduler.SetModuleRecreator(func(context.Context, string) error {
		calls++
		return nil
	})
	require.NoError(t, scheduler.publishStagedBatch(ctx, server, staging.Plan{ModuleIDs: []string{"mod-baseline"}}))
	require.Equal(t, 1, calls)
}

// seedStagedPublishBatch stages a due at-time batch containing live file bytes,
// a live config change and a module recreate so a denial can prove none of them
// were written.
func seedStagedPublishBatch(t *testing.T, store *storage.Store, server *storage.Server, moduleID string) {
	t.Helper()
	ctx := context.Background()
	require.NoError(t, os.WriteFile(filepath.Join(server.DataPath, "keep.txt"), []byte("old"), 0o644))
	cfg := store.CreateDefaultServerConfig(server.ID)
	old := "old"
	cfg.MOTD = &old
	require.NoError(t, store.SaveServerConfig(ctx, cfg))

	when := time.Now().Add(-time.Minute).UTC()
	_, err := store.StageServerConfigUpdate(ctx, server.ID, map[string]any{"motd": "staged"}, storage.UpdateWindowAtTime, &when, 0)
	require.NoError(t, err)
	stageSchedulerFile(t, store, server, "keep.txt", "new")
	_, err = staging.StageModuleChange(ctx, store, server, moduleID, "memory", true,
		map[string]staging.ModuleField{"memory": {Base: 512, Value: 1024}})
	require.NoError(t, err)
}

func stageSchedulerFile(t *testing.T, store *storage.Store, server *storage.Server, name, body string) {
	t.Helper()
	id := server.ID + "-" + name
	rel := ".carbon-panel/staged/" + id + "/" + name
	require.NoError(t, os.MkdirAll(filepath.Join(server.DataPath, ".carbon-panel", "staged", id), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(server.DataPath, rel), []byte(body), 0o644))
	_, err := store.AddStagedContent(context.Background(), &storage.StagedContentChange{
		ID: id, ServerID: server.ID, Kind: storage.StagedKindFile, Action: storage.StagedActionInstall,
		TargetPath: name, StagePath: rel, FileName: name,
	})
	require.NoError(t, err)
}

func hostExtensionApprovalCheck(store *storage.Store) staging.ModulePreflight {
	return func(ctx context.Context, moduleID string) error {
		return module.CheckHostExtensionProvisioning(ctx, store, moduleID, logger.New())
	}
}

// A background staged publish must decide the host-extension approval before
// ApplyBatch writes live files, config rows or module rows. A denial leaves the
// whole batch staged and recoverable instead of relying on the undo path.
func TestStagedPublishDeniesHostExtensionBeforeMutation(t *testing.T) {
	ctx := context.Background()
	store := setupTestStore(t)
	t.Cleanup(func() { _ = store.Close() })
	server := &storage.Server{ID: "srv-staged-deny", Name: "server", NodeID: "local", Status: storage.StatusRunning, DataPath: t.TempDir()}
	require.NoError(t, store.CreateServer(ctx, server))
	seedSchedulerModule(t, store, server.ID, "mod-staged-deny", "tmpl-staged-deny", true, "")
	seedStagedPublishBatch(t, store, server, "mod-staged-deny")

	published := 0
	err := staging.SweepWithModulePreflight(ctx, store, nil, time.Now(), nil, func(context.Context, *storage.Server, staging.Plan) error {
		published++
		return nil
	}, hostExtensionApprovalCheck(store))
	require.Error(t, err)
	require.True(t, module.IsHostExtensionProvisioningDenied(err))
	require.Zero(t, published, "a denial must not reach the publisher")

	body, readErr := os.ReadFile(filepath.Join(server.DataPath, "keep.txt"))
	require.NoError(t, readErr)
	require.Equal(t, "old", string(body), "live file bytes stay untouched")
	cfg, cfgErr := store.GetServerConfig(ctx, server.ID)
	require.NoError(t, cfgErr)
	require.NotNil(t, cfg.MOTD)
	require.Equal(t, "old", *cfg.MOTD, "live config stays untouched")
	live, modErr := store.GetModule(ctx, "mod-staged-deny")
	require.NoError(t, modErr)
	require.Equal(t, 512, live.Memory, "live module row stays untouched")

	rows, listErr := store.ListStagedContent(ctx, server.ID)
	require.NoError(t, listErr)
	require.Len(t, rows, 2, "file and module rows stay staged")
	open, openErr := store.OpenUpdateBatch(ctx, server.ID)
	require.NoError(t, openErr)
	require.NotNil(t, open, "the batch stays open for a later grant or retry")
	configs, configErr := store.ListBatchConfig(ctx, open.ID)
	require.NoError(t, configErr)
	require.Len(t, configs, 1)
	require.Equal(t, storage.StagedStatusStaged, configs[0].Status)
	requireAuditDenial(t, store, "mod-staged-deny")
}

// The approved path still applies the same file, config and module row, and
// reaches the publisher with the staged module id.
func TestStagedPublishAllowsHostExtensionWithMatchingApproval(t *testing.T) {
	ctx := context.Background()
	store := setupTestStore(t)
	t.Cleanup(func() { _ = store.Close() })
	server := &storage.Server{ID: "srv-staged-ok", Name: "server", NodeID: "local", Status: storage.StatusRunning, DataPath: t.TempDir()}
	require.NoError(t, store.CreateServer(ctx, server))
	seedSchedulerModule(t, store, server.ID, "mod-staged-ok", "tmpl-staged-ok", true, "")
	template, err := store.GetModuleTemplate(ctx, "tmpl-staged-ok")
	require.NoError(t, err)
	approval, ok := module.BuildHostExtensionApproval(template, "user-1", "operator", false)
	require.True(t, ok)
	require.NoError(t, store.UpdateModuleHostExtensionApproval(ctx, "mod-staged-ok", approval))
	seedStagedPublishBatch(t, store, server, "mod-staged-ok")

	var plan staging.Plan
	err = staging.SweepWithModulePreflight(ctx, store, nil, time.Now(), nil, func(_ context.Context, _ *storage.Server, got staging.Plan) error {
		plan = got
		return nil
	}, hostExtensionApprovalCheck(store))
	require.NoError(t, err)
	require.Equal(t, []string{"mod-staged-ok"}, plan.ModuleIDs)

	body, readErr := os.ReadFile(filepath.Join(server.DataPath, "keep.txt"))
	require.NoError(t, readErr)
	require.Equal(t, "new", string(body))
	cfg, cfgErr := store.GetServerConfig(ctx, server.ID)
	require.NoError(t, cfgErr)
	require.NotNil(t, cfg.MOTD)
	require.Equal(t, "staged", *cfg.MOTD)
	live, modErr := store.GetModule(ctx, "mod-staged-ok")
	require.NoError(t, modErr)
	require.Equal(t, 1024, live.Memory)
	open, openErr := store.OpenUpdateBatch(ctx, server.ID)
	require.NoError(t, openErr)
	require.Nil(t, open, "a successful publication closes the batch")
}

// A baseline module keeps the existing behavior: the background preflight asks
// the same helper but it returns nil without a marker.
func TestStagedPublishBaselineModuleNeedsNoApproval(t *testing.T) {
	ctx := context.Background()
	store := setupTestStore(t)
	t.Cleanup(func() { _ = store.Close() })
	server := &storage.Server{ID: "srv-staged-base", Name: "server", NodeID: "local", Status: storage.StatusRunning, DataPath: t.TempDir()}
	require.NoError(t, store.CreateServer(ctx, server))
	seedSchedulerModule(t, store, server.ID, "mod-staged-base", "tmpl-staged-base", false, "")
	seedStagedPublishBatch(t, store, server, "mod-staged-base")

	published := 0
	err := staging.SweepWithModulePreflight(ctx, store, nil, time.Now(), nil, func(context.Context, *storage.Server, staging.Plan) error {
		published++
		return nil
	}, hostExtensionApprovalCheck(store))
	require.NoError(t, err)
	require.Equal(t, 1, published)
	live, modErr := store.GetModule(ctx, "mod-staged-base")
	require.NoError(t, modErr)
	require.Equal(t, 1024, live.Memory)
}

func TestScheduledRestartStagedModuleDeniedWithoutApproval(t *testing.T) {
	ctx := context.Background()
	store := setupTestStore(t)
	t.Cleanup(func() { _ = store.Close() })
	server := &storage.Server{
		ID: "srv-restart", Name: "server", NodeID: "local", Status: storage.StatusRunning,
		DataPath: t.TempDir(),
	}
	require.NoError(t, store.CreateServer(ctx, server))
	seedSchedulerModule(t, store, server.ID, "mod-restart", "tmpl-restart", true, "")
	require.NoError(t, os.WriteFile(filepath.Join(server.DataPath, "keep.txt"), []byte("old"), 0o644))
	cfg := store.CreateDefaultServerConfig(server.ID)
	old := "old"
	cfg.MOTD = &old
	require.NoError(t, store.SaveServerConfig(ctx, cfg))

	_, err := staging.StageModuleChange(ctx, store, server, "mod-restart", "restart", true,
		map[string]staging.ModuleField{"memory": {Base: 512, Value: 1024}})
	require.NoError(t, err)
	_, err = store.StageConfigChange(ctx, server.ID, map[string]any{"motd": "staged"}, storage.StagedApplyOnRestart, "")
	require.NoError(t, err)
	stageSchedulerFile(t, store, server, "keep.txt", "new")

	// A denial must be decided before the live-mutation step runs. End state
	// cannot show that: the old write-then-undo ordering also restores the file,
	// config and module row, so observe the live module-row writes themselves.
	// CommitNextRestartFiles writes the staged module row before it asks about
	// the recreate, so any update to the modules table during the call means the
	// refusal came too late.
	liveModuleWrites := 0
	require.NoError(t, store.DB().Callback().Update().Before("gorm:update").Register("test:denial-before-live-module-write", func(tx *gorm.DB) {
		if tx.Statement.Schema != nil && tx.Statement.Schema.Table == "modules" {
			liveModuleWrites++
		}
	}))

	calls := 0
	handled, err := recreateForPendingStagedConfig(ctx, store, nil, logger.New(), server, true, true,
		func(context.Context, string) error {
			calls++
			return nil
		}, nil)
	require.True(t, handled)
	require.Error(t, err)
	require.True(t, module.IsHostExtensionProvisioningDenied(err))
	require.Zero(t, calls, "scheduled restart must not reach the module recreate callback")
	require.Zero(t, liveModuleWrites, "a denial must be decided before the staged content commit writes a live module row")

	body, readErr := os.ReadFile(filepath.Join(server.DataPath, "keep.txt"))
	require.NoError(t, readErr)
	require.Equal(t, "old", string(body), "denial happens before the first live file write")
	cfg, cfgErr := store.GetServerConfig(ctx, server.ID)
	require.NoError(t, cfgErr)
	require.NotNil(t, cfg.MOTD)
	require.Equal(t, "old", *cfg.MOTD, "denial happens before the live config row is written")

	// The staged rows, config row and live module fields stay recoverable for
	// an operator grant rather than being silently dropped.
	rows, listErr := store.ListStagedContent(ctx, server.ID)
	require.NoError(t, listErr)
	require.Len(t, rows, 2)
	live, getErr := store.GetModule(ctx, "mod-restart")
	require.NoError(t, getErr)
	require.Equal(t, 512, live.Memory, "denial must not apply the live module row")
	open, openErr := store.OpenUpdateBatch(ctx, server.ID)
	require.NoError(t, openErr)
	require.NotNil(t, open)
	configs, configErr := store.ListBatchConfig(ctx, open.ID)
	require.NoError(t, configErr)
	require.Len(t, configs, 1)
	require.Equal(t, storage.StagedStatusStaged, configs[0].Status)
	requireAuditDenial(t, store, "mod-restart")
}

// The scheduler must pass the real host-extension check into
// CommitNextRestartFiles, not nil, and that check must run before the commit
// writes anything. With nil the live file and module row would be written and
// only the later recreate callback would refuse; the end state matches after the
// undo, so observe the live module-row writes themselves.
func TestScheduledRestartCommitNextRestartFilesUsesRealHostExtensionCheck(t *testing.T) {
	ctx := context.Background()
	store := setupTestStore(t)
	t.Cleanup(func() { _ = store.Close() })
	server := &storage.Server{
		ID: "srv-restart-check", Name: "server", NodeID: "local", Status: storage.StatusRunning,
		DataPath: t.TempDir(),
	}
	require.NoError(t, store.CreateServer(ctx, server))
	seedSchedulerModule(t, store, server.ID, "mod-restart-check", "tmpl-restart-check", true, "")
	require.NoError(t, os.WriteFile(filepath.Join(server.DataPath, "keep.txt"), []byte("old"), 0o644))
	_, err := staging.StageModuleChange(ctx, store, server, "mod-restart-check", "restart", true,
		map[string]staging.ModuleField{"memory": {Base: 512, Value: 1024}})
	require.NoError(t, err)
	stageSchedulerFile(t, store, server, "keep.txt", "new")

	liveModuleWrites := 0
	require.NoError(t, store.DB().Callback().Update().Before("gorm:update").Register("test:commit-time-host-extension-check", func(tx *gorm.DB) {
		if tx.Statement.Schema != nil && tx.Statement.Schema.Table == "modules" {
			liveModuleWrites++
		}
	}))

	recreates := 0
	handled, err := recreateForPendingStagedConfig(ctx, store, nil, logger.New(), server, true, true,
		func(context.Context, string) error {
			recreates++
			return nil
		}, nil)
	require.True(t, handled)
	require.Error(t, err)
	require.True(t, module.IsHostExtensionProvisioningDenied(err))
	require.Zero(t, liveModuleWrites, "the commit must receive the real check and refuse before writing the live module row")
	require.Zero(t, recreates, "a denial must not reach the module recreate callback")

	body, readErr := os.ReadFile(filepath.Join(server.DataPath, "keep.txt"))
	require.NoError(t, readErr)
	require.Equal(t, "old", string(body), "the commit-time denial happens before the first live file write")
	live, getErr := store.GetModule(ctx, "mod-restart-check")
	require.NoError(t, getErr)
	require.Equal(t, 512, live.Memory)
	open, openErr := store.OpenUpdateBatch(ctx, server.ID)
	require.NoError(t, openErr)
	require.NotNil(t, open, "the batch stays staged for a later grant")
	requireAuditDenial(t, store, "mod-restart-check")
}

func requireAuditDenial(t *testing.T, store *storage.Store, moduleID string) {
	t.Helper()
	var rows []storage.ActivityLog
	require.NoError(t, store.DB().Where("event = ? AND subject_id = ?", activity.EventModuleHostExtensionProvisionDenied, moduleID).Find(&rows).Error)
	// A refused batch must audit the denial once. A second row would mean the
	// gate was evaluated again for the same refusal, which a passing end state
	// alone would not reveal.
	require.Len(t, rows, 1, "denial must be written to the activity audit trail exactly once")
	var props map[string]string
	require.NoError(t, json.Unmarshal([]byte(rows[0].Properties), &props))
	require.Equal(t, moduleID, props["module_id"])
	require.NotEmpty(t, props["reason"])
	require.NotEmpty(t, props["template_id"])
	require.NotEmpty(t, props["server_id"])
}
