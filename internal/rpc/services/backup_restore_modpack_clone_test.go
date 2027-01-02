// SPDX-License-Identifier: MPL-2.0
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.

package services

import (
	"os"
	"path/filepath"
	"testing"

	"connectrpc.com/connect"
	"github.com/stretchr/testify/require"

	v1 "carbonmine.dev/panel/gen/go/carbonpanel/v1"
	appconfig "carbonmine.dev/panel/internal/config"
	storage "carbonmine.dev/panel/internal/db"
	"carbonmine.dev/panel/internal/nodestorage"
	"carbonmine.dev/panel/internal/platform/files"
	"carbonmine.dev/panel/internal/platform/logger"
	"carbonmine.dev/panel/internal/scheduler"
	"carbonmine.dev/panel/internal/worldstore"
)

func writeTree(t *testing.T, root string, tree map[string]string) {
	t.Helper()
	for rel, content := range tree {
		p := filepath.Join(root, filepath.FromSlash(rel))
		require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o700))
		require.NoError(t, os.WriteFile(p, []byte(content), 0o600))
	}
}

func readTreeFile(t *testing.T, root, rel string) string {
	t.Helper()
	content, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
	require.NoError(t, err)
	return string(content)
}

// A backup of the whole data folder leaves the modpack clone out, so a restore
// of it leaves the server without a clone: the restore replaces the folder. The
// server's modpack tasks make the clone again at their next run.
func TestRestoreOfAFolderBackupLeavesNoModpackClone(t *testing.T) {
	svc, db, serverID, root := restoreFixture(t)
	ctx := restoreContext(t)
	dataDir := t.TempDir()
	svc.SetWorldDataDir(dataDir)
	sched := scheduler.NewScheduler(db, nil, nil, &appconfig.Config{Storage: appconfig.StorageConfig{
		DataDir: dataDir, BackupDir: filepath.Join(dataDir, "backups"),
	}}, nil, logger.New())

	writeTree(t, root, map[string]string{
		"world/level.dat":                         "level at the backup",
		"config/modpack.json":                     "pack file at the backup",
		".carbon-panel_modpack_git/.git/HEAD":     "ref: refs/heads/main\n",
		".carbon-panel_modpack_git/mods/pack.jar": "pack at the backup",
	})
	task := &storage.ScheduledTask{
		ID: "nightly-task", ServerID: serverID, Name: "nightly", TaskType: storage.TaskTypeBackup,
		Status: storage.TaskStatusEnabled, Schedule: storage.ScheduleTypeInterval, IntervalSecs: 3600,
	}
	require.NoError(t, db.CreateScheduledTask(ctx, task))
	run, err := sched.TriggerTask(ctx, task.ID)
	require.NoError(t, err)
	require.Equal(t, storage.ExecutionStatusCompleted, run.Status, run.Error)
	records, err := db.ListBackupRecords(ctx, serverID, 0)
	require.NoError(t, err)
	require.Len(t, records, 1)

	writeTree(t, root, map[string]string{
		"world/level.dat":                         "level after the backup",
		".carbon-panel_modpack_git/mods/pack.jar": "pack of a later commit",
	})
	resp, err := svc.RestoreBackup(ctx, connect.NewRequest(&v1.RestoreBackupRequest{Id: records[0].ID}))
	require.NoError(t, err)
	require.True(t, resp.Msg.Success)

	require.Equal(t, "level at the backup", readTreeFile(t, root, "world/level.dat"))
	require.Equal(t, "pack file at the backup", readTreeFile(t, root, "config/modpack.json"))
	require.NoDirExists(t, filepath.Join(root, ".carbon-panel_modpack_git"))
}

// A backup that holds a modpack clone, as every backup of the whole folder did
// before, is restored as it is: the clone comes back as it was archived.
func TestRestoreOfABackupThatHoldsAModpackCloneBringsItBack(t *testing.T) {
	svc, db, serverID, root := restoreFixture(t)
	ctx := restoreContext(t)
	svc.SetWorldDataDir(t.TempDir())

	archived := t.TempDir()
	writeTree(t, archived, map[string]string{
		"world/level.dat":                         "level at the backup",
		".carbon-panel_modpack_git/.git/HEAD":     "ref: refs/heads/main\n",
		".carbon-panel_modpack_git/mods/pack.jar": "pack at the backup",
	})
	acc, err := nodestorage.NewLocal(archived)
	require.NoError(t, err)
	archive := filepath.Join(t.TempDir(), "older.zip")
	_, err = worldstore.BackupToAccessor(acc, archive, nil)
	require.NoError(t, acc.Close())
	require.NoError(t, err)
	sum, err := files.SHA256File(archive)
	require.NoError(t, err)
	rec := newBackupRecord("b-older", serverID, archive)
	rec.SHA256 = sum
	require.NoError(t, db.CreateBackupRecord(ctx, rec))

	writeTree(t, root, map[string]string{
		"world/level.dat":                          "level after the backup",
		".carbon-panel_modpack_git/mods/pack.jar":  "pack of a later commit",
		".carbon-panel_modpack_git/mods/later.jar": "added by a later commit",
	})
	resp, err := svc.RestoreBackup(ctx, connect.NewRequest(&v1.RestoreBackupRequest{Id: rec.ID}))
	require.NoError(t, err)
	require.True(t, resp.Msg.Success)

	require.Equal(t, "level at the backup", readTreeFile(t, root, "world/level.dat"))
	require.Equal(t, "pack at the backup", readTreeFile(t, root, ".carbon-panel_modpack_git/mods/pack.jar"))
	require.Equal(t, "ref: refs/heads/main\n", readTreeFile(t, root, ".carbon-panel_modpack_git/.git/HEAD"))
	require.NoFileExists(t, filepath.Join(root, ".carbon-panel_modpack_git", "mods", "later.jar"))
}
