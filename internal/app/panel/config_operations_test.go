// SPDX-License-Identifier: MPL-2.0
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.

package panel

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"carbonmine.dev/panel/internal/config"
	storage "carbonmine.dev/panel/internal/db"
	"carbonmine.dev/panel/internal/operation"
)

func TestOperationsListAndResolveDoNotRequireDocker(t *testing.T) {
	ctx := context.Background()
	store, err := storage.NewSQLiteStore(&config.Config{
		Database: config.DatabaseConfig{
			Path:        filepath.Join(t.TempDir(), "ops.db"),
			AutoMigrate: true,
		},
		Docker: config.DockerConfig{Host: "unix:///var/run/docker.sock"},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })

	op, _, err := store.BeginServerOperation(ctx, "srv-1", "node-1", "cont-1", "key-1", "start", "digest")
	if err != nil {
		t.Fatal(err)
	}

	var listed bytes.Buffer
	if err := runOperationsCommand(ctx, store, "list", "", "", "", false, &listed); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(listed.String(), op.ID) || !strings.Contains(listed.String(), "\tyes\t") {
		t.Fatalf("list = %q", listed.String())
	}

	var resolved bytes.Buffer
	if err := runOperationsCommand(ctx, store, "resolve", op.ID, "checked the container by hand", "", false, &resolved); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(resolved.String(), "without changing containers") {
		t.Fatalf("resolve = %q", resolved.String())
	}
	if err := store.AssertNoServerOperation(ctx, "srv-1"); err != nil {
		t.Fatal(err)
	}

	var again bytes.Buffer
	if err := runOperationsCommand(ctx, store, "resolve", op.ID, "", "", false, &again); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(again.String(), "already released") {
		t.Fatalf("second resolve = %q", again.String())
	}
	if err := runOperationsCommand(ctx, store, "resolve", "", "", "", false, &bytes.Buffer{}); err == nil {
		t.Fatal("expected resolve without an id to fail")
	}
}

func TestOperationsResolveRefusesAnActiveStagedDiscardWithoutForce(t *testing.T) {
	ctx := context.Background()
	store, err := storage.NewSQLiteStore(&config.Config{
		Database: config.DatabaseConfig{
			Path:        filepath.Join(t.TempDir(), "ops.db"),
			AutoMigrate: true,
		},
		Docker: config.DockerConfig{Host: "unix:///var/run/docker.sock"},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })

	server := &storage.Server{
		ID: "srv-discard", Name: "discard", ModLoader: storage.ModLoaderVanilla, MCVersion: "1.21",
		NodeID: "node-1", Status: storage.StatusStopped, DataPath: t.TempDir(),
	}
	if err := store.CreateServer(ctx, server); err != nil {
		t.Fatal(err)
	}
	row, err := store.AddStagedContent(ctx, &storage.StagedContentChange{
		ServerID:   server.ID,
		Kind:       storage.StagedKindFile,
		Action:     storage.StagedActionInstall,
		TargetPath: "mods/discard.jar",
		StagePath:  ".carbon-panel/staged/discard-row/discard.jar",
		FileName:   "discard.jar",
	})
	if err != nil {
		t.Fatal(err)
	}
	op, _, err := store.BeginServerOperation(ctx, server.ID, server.NodeID, "cont-1", "key-discard", operation.KindDiscardBatch, operation.DiscardBatchPayload(row.BatchID))
	if err != nil {
		t.Fatal(err)
	}

	err = runOperationsCommand(ctx, store, "resolve", op.ID, "", "", false, &bytes.Buffer{})
	if err == nil {
		t.Fatal("resolve released an active staged discard without -force")
	}
	for _, want := range []string{op.ID, server.ID, "-force", "restart", "may not be reconciled"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("refusal = %q, want %q", err.Error(), want)
		}
	}
	active, err := store.GetServerOperation(ctx, op.ID)
	if err != nil {
		t.Fatal(err)
	}
	if active.ActiveServer == nil {
		t.Fatal("refusal released the per-server lock")
	}
	if active.Phase != storage.ServerOperationPrepared {
		t.Fatalf("phase = %s, want %s", active.Phase, storage.ServerOperationPrepared)
	}

	var released bytes.Buffer
	if err := runOperationsCommand(ctx, store, "resolve", op.ID, "operator released it", "", true, &released); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(released.String(), "without changing containers") {
		t.Fatalf("forced resolve = %q", released.String())
	}
	if err := store.AssertNoServerOperation(ctx, server.ID); err != nil {
		t.Fatal(err)
	}
}

func TestOperationListProjectsCorrelationWithoutTheDaemonID(t *testing.T) {
	ctx := context.Background()
	store, err := storage.NewSQLiteStore(&config.Config{
		Database: config.DatabaseConfig{
			Path:        filepath.Join(t.TempDir(), "ops.db"),
			AutoMigrate: true,
		},
		Docker: config.DockerConfig{Host: "unix:///var/run/docker.sock"},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })

	const rawDaemon = "raw-daemon-fingerprint-for-cli"
	node := &storage.Node{
		ID: "node-1", Name: "Node 1", Host: "tcp://127.0.0.1:2375",
		Enabled: true, Status: storage.NodeStatusOnline, DaemonID: rawDaemon,
	}
	if err := store.CreateNode(ctx, node); err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.BeginServerOperation(ctx, "srv-1", node.ID, "cont-1", "key-1", "start", "digest"); err != nil {
		t.Fatal(err)
	}

	var listed bytes.Buffer
	if err := runOperationsCommand(ctx, store, "list", "", "", "", false, &listed); err != nil {
		t.Fatal(err)
	}
	out := listed.String()
	for _, want := range []string{node.ID, "matched", "key-1"} {
		if !strings.Contains(out, want) {
			t.Fatalf("list = %q, want %q", out, want)
		}
	}
	if strings.Contains(out, rawDaemon) {
		t.Fatalf("list leaked the raw daemon id: %q", out)
	}
}

func TestOperationListRedactsPersistedErrorCredentials(t *testing.T) {
	ctx := context.Background()
	store, err := storage.NewSQLiteStore(&config.Config{
		Database: config.DatabaseConfig{
			Path:        filepath.Join(t.TempDir(), "ops.db"),
			AutoMigrate: true,
		},
		Docker: config.DockerConfig{Host: "unix:///var/run/docker.sock"},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })

	secretOp, _, err := store.BeginServerOperation(ctx, "srv-secret", "node-1", "cont-1", "key-secret", "start", "digest")
	if err != nil {
		t.Fatal(err)
	}
	recorded := "dial tcp://user:pass@10.0.0.9:2375?token=abc\n" +
		"Authorization: Bearer secret-token-value /var/run/docker.sock: connection refused"
	if err := store.NoteActiveServerOperation(ctx, secretOp.ID, recorded); err != nil {
		t.Fatal(err)
	}

	cleanOp, _, err := store.BeginServerOperation(ctx, "srv-clean", "node-1", "cont-2", "key-clean", "stop", "digest")
	if err != nil {
		t.Fatal(err)
	}
	const cleanDetail = "failed to remove server container abc123 on unix:///var/run/docker.sock: permission denied"
	if err := store.NoteActiveServerOperation(ctx, cleanOp.ID, cleanDetail); err != nil {
		t.Fatal(err)
	}

	var listed bytes.Buffer
	if err := runOperationsCommand(ctx, store, "list", "", "", "", false, &listed); err != nil {
		t.Fatal(err)
	}
	out := listed.String()

	for _, secret := range []string{"user:pass", "token=abc", "secret-token-value"} {
		if strings.Contains(out, secret) {
			t.Fatalf("list leaked %q: %q", secret, out)
		}
	}
	if !strings.Contains(out, "token=<redacted>") || !strings.Contains(out, "Bearer <redacted>") {
		t.Fatalf("list did not show redacted credentials: %q", out)
	}
	for _, evidence := range []string{"10.0.0.9:2375", "/var/run/docker.sock", "connection refused"} {
		if !strings.Contains(out, evidence) {
			t.Fatalf("list dropped evidence %q: %q", evidence, out)
		}
	}
	if !strings.Contains(out, cleanDetail) {
		t.Fatalf("list changed a clean error: %q", out)
	}
	if rows := strings.Count(strings.TrimSuffix(out, "\n"), "\n"); rows != 2 {
		t.Fatalf("list rows = %d, want header plus one row per operation: %q", rows, out)
	}
}

func TestReleasePortKeepsALiveServerAndItsWorld(t *testing.T) {
	ctx := context.Background()
	store, err := storage.NewSQLiteStore(&config.Config{
		Database: config.DatabaseConfig{
			Path:        filepath.Join(t.TempDir(), "ops.db"),
			AutoMigrate: true,
		},
		Docker: config.DockerConfig{Host: "unix:///var/run/docker.sock"},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })

	world := t.TempDir()
	marker := filepath.Join(world, "world.dat")
	if err := os.WriteFile(marker, []byte("world"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := store.CreateServer(ctx, &storage.Server{
		ID: "live", Name: "Live", ModLoader: storage.ModLoaderVanilla, MCVersion: "1.21",
		NodeID: "node-a", Status: storage.StatusRunning, Port: 25566, DataPath: world,
		ContainerID: "still-running",
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.DB().Create(&storage.BackendPortLease{NodeID: "node-a", Port: 25566, ServerID: "live"}).Error; err != nil {
		t.Fatal(err)
	}
	if err := store.DB().Create(&storage.BackendPortLease{NodeID: "node-a", Port: 25580, ServerID: "gone"}).Error; err != nil {
		t.Fatal(err)
	}

	var listed bytes.Buffer
	if err := runOperationsCommand(ctx, store, "ports", "", "", "", false, &listed); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(listed.String(), "node-a\t25566\tlive\tyes") || !strings.Contains(listed.String(), "node-a\t25580\tgone\tno") {
		t.Fatalf("ports = %q", listed.String())
	}

	if err := runOperationsCommand(ctx, store, "release-port", "", "", "live", false, &bytes.Buffer{}); err == nil {
		t.Fatal("release-port removed ports for a server that still exists")
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("world stat = %v", err)
	}
	if _, err := store.GetServer(ctx, "live"); err != nil {
		t.Fatal(err)
	}

	var released bytes.Buffer
	if err := runOperationsCommand(ctx, store, "release-port", "", "", "gone", false, &released); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(released.String(), "node-a:25580") || !strings.Contains(released.String(), "without stopping a container or deleting files") {
		t.Fatalf("release = %q", released.String())
	}
	var left []storage.BackendPortLease
	if err := store.DB().Order("port").Find(&left).Error; err != nil {
		t.Fatal(err)
	}
	if len(left) != 1 || left[0].ServerID != "live" || left[0].Port != 25566 {
		t.Fatalf("leases = %+v", left)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("world stat after release = %v", err)
	}
	if err := runOperationsCommand(ctx, store, "release-port", "", "", "", false, &bytes.Buffer{}); err == nil {
		t.Fatal("expected release-port without a server id to fail")
	}
}
