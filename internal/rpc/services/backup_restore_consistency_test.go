// SPDX-License-Identifier: MPL-2.0
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.

package services

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	v1 "carbonmine.dev/panel/gen/go/carbonpanel/v1"
	"carbonmine.dev/panel/internal/auth"
	"carbonmine.dev/panel/internal/backupcrypt"
	appconfig "carbonmine.dev/panel/internal/config"
	storage "carbonmine.dev/panel/internal/db"
	"carbonmine.dev/panel/internal/nodestorage"
	"carbonmine.dev/panel/internal/platform/files"
	"carbonmine.dev/panel/internal/platform/logger"
	"carbonmine.dev/panel/internal/rbac"
	"carbonmine.dev/panel/internal/worldlib"
	"connectrpc.com/connect"
)

func restoreFixture(t *testing.T) (*BackupService, *storage.Store, string, string) {
	t.Helper()
	store := setupTestStore(t)
	t.Cleanup(func() { _ = store.Close() })

	svc := NewBackupService(store, nil, nil, appconfig.S3Config{}, logger.New())
	enforcer, err := rbac.NewEnforcer(store.DB())
	if err != nil {
		t.Fatalf("NewEnforcer: %v", err)
	}
	_ = enforcer.SeedDefaultPolicies(false)
	svc.SetEnforcer(enforcer)

	serverDataDir := t.TempDir()
	serverID := "srv-restore-consistency"
	if err := store.CreateServer(context.Background(), &storage.Server{
		ID:       serverID,
		Name:     "restore-consistency",
		DataPath: serverDataDir,
		NodeID:   "local",
	}); err != nil {
		t.Fatalf("CreateServer: %v", err)
	}
	return svc, store, serverID, serverDataDir
}

func restoreContext(t *testing.T) context.Context {
	t.Helper()
	return auth.WithUser(context.Background(), &auth.AuthenticatedUser{ID: "u-admin", Username: "admin", Roles: []string{"admin"}})
}

// restoreBackupRecord writes a valid archive holding one server.properties file
// and registers it as a complete backup for serverID. It extends the shared
// restore fixture so gate tests share the same archive/record shape.
func restoreBackupRecord(t *testing.T, store *storage.Store, ctx context.Context, id, serverID, motd string) {
	t.Helper()
	srcDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(srcDir, "server.properties"), []byte(motd), 0o644); err != nil {
		t.Fatal(err)
	}
	archive := filepath.Join(t.TempDir(), id+".zip")
	if _, err := files.CreateZipArchive([]string{"server.properties"}, srcDir, archive, true); err != nil {
		t.Fatal(err)
	}
	sum, err := files.SHA256File(archive)
	if err != nil {
		t.Fatal(err)
	}
	rec := newBackupRecord(id, serverID, archive)
	rec.SHA256 = sum
	if err := store.CreateBackupRecord(ctx, rec); err != nil {
		t.Fatal(err)
	}
}

// TestRestoreBackupLegacyZipPurgesStaleFiles pins the clean-restore rule at
// the caller seam (OSS-235): files removed between backup and restore never
// survive a successful restore, and the response reports verified recovery
// evidence rather than bare success.
func TestRestoreBackupLegacyZipPurgesStaleFiles(t *testing.T) {
	svc, store, serverID, serverDataDir := restoreFixture(t)
	ctx := restoreContext(t)

	// The live tree carries a stale file that is not in the archive.
	if err := os.WriteFile(filepath.Join(serverDataDir, "stale.txt"), []byte("left over"), 0o644); err != nil {
		t.Fatal(err)
	}

	srcDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(srcDir, "server.properties"), []byte("motd=Carbon\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	backupDir := t.TempDir()
	archive := filepath.Join(backupDir, "clean.zip")
	if _, err := files.CreateZipArchive([]string{"server.properties"}, srcDir, archive, true); err != nil {
		t.Fatal(err)
	}
	sum, err := files.SHA256File(archive)
	if err != nil {
		t.Fatal(err)
	}
	rec := newBackupRecord("b-clean", serverID, archive)
	rec.SHA256 = sum
	if err := store.CreateBackupRecord(ctx, rec); err != nil {
		t.Fatal(err)
	}

	resp, err := svc.RestoreBackup(ctx, connect.NewRequest(&v1.RestoreBackupRequest{Id: "b-clean"}))
	if err != nil || !resp.Msg.Success {
		t.Fatalf("restore failed: %v %+v", err, resp)
	}
	if _, err := os.Stat(filepath.Join(serverDataDir, "stale.txt")); !os.IsNotExist(err) {
		t.Fatalf("stale file survived a successful restore, stat err = %v", err)
	}
	if !strings.Contains(resp.Msg.Message, "swapped in cleanly") || !strings.Contains(resp.Msg.Message, "world verified") {
		t.Fatalf("restore must report verified recovery evidence, got %q", resp.Msg.Message)
	}
}

// TestRestoreBackupEncryptedArtifact verifies the full pipeline (OSS-236
// repro): an encrypted artifact restores with the right key and is rejected
// with wrong or missing keys before any data mutation.
func TestRestoreBackupEncryptedArtifact(t *testing.T) {
	svc, store, serverID, serverDataDir := restoreFixture(t)
	ctx := restoreContext(t)

	key := strings.Repeat("ab", 32)
	srcDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(srcDir, "server.properties"), []byte("motd=Secret\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	plainZip := filepath.Join(t.TempDir(), "plain.zip")
	if _, err := files.CreateZipArchive([]string{"server.properties"}, srcDir, plainZip, true); err != nil {
		t.Fatal(err)
	}

	backupDir := t.TempDir()
	artifact := filepath.Join(backupDir, "secret.zip")
	testKey, err := backupcrypt.ParseKey("key-2026", key)
	if err != nil {
		t.Fatal(err)
	}
	if err := backupcrypt.EncryptFile(plainZip, artifact, testKey); err != nil {
		t.Fatal(err)
	}
	sum, err := files.SHA256File(artifact)
	if err != nil {
		t.Fatal(err)
	}

	// Wrong and missing keys must be refused before any data mutation.
	rec := newBackupRecord("b-secret", serverID, artifact)
	rec.SHA256 = sum
	rec.Encrypted = true
	rec.EncryptionKeyID = "key-2026"
	if err := store.CreateBackupRecord(ctx, rec); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(serverDataDir, "stale.txt"), []byte("untouched"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Missing key.
	_, err = svc.RestoreBackup(ctx, connect.NewRequest(&v1.RestoreBackupRequest{Id: "b-secret"}))
	if err == nil || connect.CodeOf(err) != connect.CodeFailedPrecondition {
		t.Fatalf("missing key must be refused with CodeFailedPrecondition, got %v", err)
	}
	assertUntouched := func(stage string) {
		t.Helper()
		data, rerr := os.ReadFile(filepath.Join(serverDataDir, "stale.txt"))
		if rerr != nil || string(data) != "untouched" {
			t.Fatalf("%s: world must be untouched, got %q, %v", stage, data, rerr)
		}
	}
	assertUntouched("missing key")

	// Wrong key.
	if err := svc.SetBackupEncryption("key-2026", strings.Repeat("cd", 32)); err != nil {
		t.Fatal(err)
	}
	_, err = svc.RestoreBackup(ctx, connect.NewRequest(&v1.RestoreBackupRequest{Id: "b-secret"}))
	if err == nil {
		t.Fatal("wrong key must be refused")
	}
	assertUntouched("wrong key")

	// Right key restores the world.
	if err := svc.SetBackupEncryption("key-2026", key); err != nil {
		t.Fatal(err)
	}
	resp, err := svc.RestoreBackup(ctx, connect.NewRequest(&v1.RestoreBackupRequest{Id: "b-secret"}))
	if err != nil || !resp.Msg.Success {
		t.Fatalf("restore with the right key failed: %v %+v", err, resp)
	}
	data, err := os.ReadFile(filepath.Join(serverDataDir, "server.properties"))
	if err != nil || string(data) != "motd=Secret\n" {
		t.Fatalf("restored content = %q, %v", data, err)
	}
	if _, err := os.Stat(filepath.Join(serverDataDir, "stale.txt")); !os.IsNotExist(err) {
		t.Fatalf("stale file survived the encrypted restore, stat err = %v", err)
	}
}

// TestRestoreBackupRefusedWhileOperationOwnsWorld pins the shared
// coordination acceptance (OSS-235): no restore writes while another
// lifecycle mutation owns the world.
func TestRestoreBackupRefusedWhileOperationOwnsWorld(t *testing.T) {
	svc, store, serverID, _ := restoreFixture(t)
	ctx := restoreContext(t)

	srcDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(srcDir, "server.properties"), []byte("motd=Carbon\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	archive := filepath.Join(t.TempDir(), "clean.zip")
	if _, err := files.CreateZipArchive([]string{"server.properties"}, srcDir, archive, true); err != nil {
		t.Fatal(err)
	}
	sum, err := files.SHA256File(archive)
	if err != nil {
		t.Fatal(err)
	}
	rec := newBackupRecord("b-journaled", serverID, archive)
	rec.SHA256 = sum
	if err := store.CreateBackupRecord(ctx, rec); err != nil {
		t.Fatal(err)
	}

	// Another lifecycle mutation (e.g. a recreate) owns the world.
	if _, _, err := store.BeginServerOperation(ctx, serverID, "local", "c-1", "other-op", "recreate", "digest"); err != nil {
		t.Fatal(err)
	}

	_, err = svc.RestoreBackup(ctx, connect.NewRequest(&v1.RestoreBackupRequest{Id: "b-journaled"}))
	connErr, ok := err.(*connect.Error)
	if !ok || connErr.Code() != connect.CodeAborted {
		t.Fatalf("RestoreBackup error = %T %v, want CodeAborted", err, err)
	}
	if !strings.Contains(err.Error(), "restore") {
		t.Fatalf("refusal must name the operation, got %v", err)
	}
}

// bindingRestoreFixture adds a bound world to the shared restore fixture. The
// live level carries "original-world" bytes and the archive carries
// "restored-world" bytes, so a mutation is directly observable.
func bindingRestoreFixture(t *testing.T, withBinding bool) (*BackupService, *storage.Store, string, string) {
	t.Helper()
	svc, store, serverID, serverDataDir := restoreFixture(t)
	ctx := restoreContext(t)

	worldDir := filepath.Join(serverDataDir, "world")
	if err := os.MkdirAll(worldDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(worldDir, "level.dat"), []byte("original-world"), 0o600); err != nil {
		t.Fatal(err)
	}
	if withBinding {
		if err := store.CreateWorldBinding(ctx, &storage.WorldBinding{
			ID: "wlb-restore-probe", ServerID: serverID, LevelName: "world",
			RevisionID: "rev_old", NodeID: "local", Generation: 1, Consistency: "verified",
		}); err != nil {
			t.Fatal(err)
		}
	}

	srcDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(srcDir, "world"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srcDir, "world", "level.dat"), []byte("restored-world"), 0o600); err != nil {
		t.Fatal(err)
	}
	archive := filepath.Join(t.TempDir(), "restore.zip")
	if _, err := files.CreateZipArchive([]string{"world"}, srcDir, archive, true); err != nil {
		t.Fatal(err)
	}
	sum, err := files.SHA256File(archive)
	if err != nil {
		t.Fatal(err)
	}
	rec := newBackupRecord("b-binding-restore", serverID, archive)
	rec.SHA256 = sum
	if err := store.CreateBackupRecord(ctx, rec); err != nil {
		t.Fatal(err)
	}
	return svc, store, serverID, serverDataDir
}

// TestRestoreBackupRefusedWhileWorldBindingActive pins the fail-closed guard:
// a bound world cannot have its bytes replaced by an ordinary restore.
func TestRestoreBackupRefusedWhileWorldBindingActive(t *testing.T) {
	svc, _, _, serverDataDir := bindingRestoreFixture(t, true)
	ctx := restoreContext(t)

	_, err := svc.RestoreBackup(ctx, connect.NewRequest(&v1.RestoreBackupRequest{Id: "b-binding-restore"}))
	if err == nil || connect.CodeOf(err) != connect.CodeFailedPrecondition {
		t.Fatalf("restore error = %v, want CodeFailedPrecondition", err)
	}
	if !strings.Contains(err.Error(), "use Unbind for each level") {
		t.Fatalf("refusal must name the operator unbind step, got %v", err)
	}
	got, err := os.ReadFile(filepath.Join(serverDataDir, "world", "level.dat"))
	if err != nil || string(got) != "original-world" {
		t.Fatalf("world bytes changed on refusal: %q, %v", got, err)
	}
}

// TestRestoreBackupRefusalPreservesWorldBindingAndRevision checks that the
// guard leaves the authoritative binding and immutable revision untouched.
func TestRestoreBackupRefusalPreservesWorldBindingAndRevision(t *testing.T) {
	svc, store, serverID, serverDataDir := bindingRestoreFixture(t, true)
	ctx := restoreContext(t)
	if err := store.CreateWorldEntry(ctx, &storage.WorldEntry{
		ID: "wld-restore-probe", Name: "probe", Edition: "java",
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.PutWorldRevision(ctx, &storage.WorldRevision{
		ID: "rev_old", WorldEntryID: "wld-restore-probe", SHA256: strings.Repeat("a", 64),
	}); err != nil {
		t.Fatal(err)
	}

	_, err := svc.RestoreBackup(ctx, connect.NewRequest(&v1.RestoreBackupRequest{Id: "b-binding-restore"}))
	if err == nil || connect.CodeOf(err) != connect.CodeFailedPrecondition {
		t.Fatalf("restore error = %v, want CodeFailedPrecondition", err)
	}

	binding, err := store.GetWorldBinding(ctx, serverID, "world")
	if err != nil {
		t.Fatalf("binding vanished after refusal: %v", err)
	}
	if binding.ID != "wlb-restore-probe" || binding.RevisionID != "rev_old" || binding.NodeID != "local" || binding.Generation != 1 {
		t.Fatalf("binding changed after refusal: %+v", binding)
	}
	bindings, err := store.ListWorldBindings(ctx, serverID, "")
	if err != nil || len(bindings) != 1 {
		t.Fatalf("bindings after refusal = %+v, %v", bindings, err)
	}
	revision, err := store.GetWorldRevision(ctx, "rev_old")
	if err != nil || revision.SHA256 != strings.Repeat("a", 64) {
		t.Fatalf("revision changed after refusal: %+v, %v", revision, err)
	}
	got, err := os.ReadFile(filepath.Join(serverDataDir, "world", "level.dat"))
	if err != nil || string(got) != "original-world" {
		t.Fatalf("world bytes changed on refusal: %q, %v", got, err)
	}
	rec, err := store.GetBackupRecord(ctx, "b-binding-restore")
	if err != nil || rec.Status != "complete" {
		t.Fatalf("backup record after refusal = %+v, %v", rec, err)
	}
}

// TestRestoreBackupSucceedsAfterWorldBindingRemoved verifies the ordinary
// unbound restore path after refusing the same archive while it was bound.
func TestRestoreBackupSucceedsAfterWorldBindingRemoved(t *testing.T) {
	svc, store, serverID, serverDataDir := bindingRestoreFixture(t, true)
	ctx := restoreContext(t)
	req := connect.NewRequest(&v1.RestoreBackupRequest{Id: "b-binding-restore"})
	if _, err := svc.RestoreBackup(ctx, req); connect.CodeOf(err) != connect.CodeFailedPrecondition {
		t.Fatalf("bound restore error = %v, want CodeFailedPrecondition", err)
	}

	binder := worldlib.NewBinder(store, logger.New(), nodestorage.NewResolver(nil), nil, nil, t.TempDir())
	world := &WorldService{binder: binder, store: store}
	unbound, err := world.UnbindWorld(ctx, connect.NewRequest(&v1.UnbindWorldRequest{
		ServerId: serverID, LevelName: "world",
	}))
	if err != nil || !unbound.Msg.Removed {
		t.Fatalf("unbind failed: %v %+v", err, unbound)
	}

	resp, err := svc.RestoreBackup(ctx, req)
	if err != nil || !resp.Msg.Success {
		t.Fatalf("unbound restore failed: %v %+v", err, resp)
	}
	got, err := os.ReadFile(filepath.Join(serverDataDir, "world", "level.dat"))
	if err != nil || string(got) != "restored-world" {
		t.Fatalf("restored world bytes = %q, %v", got, err)
	}
	bindings, err := store.ListWorldBindings(ctx, serverID, "")
	if err != nil || len(bindings) != 0 {
		t.Fatalf("bindings after unbound restore = %+v, %v", bindings, err)
	}
}

func TestRestoreBackupRefusedWhenBindingsCannotBeRead(t *testing.T) {
	svc, store, _, serverDataDir := bindingRestoreFixture(t, false)
	ctx := restoreContext(t)
	if err := store.DB().Migrator().DropTable(&storage.WorldBinding{}); err != nil {
		t.Fatal(err)
	}

	_, err := svc.RestoreBackup(ctx, connect.NewRequest(&v1.RestoreBackupRequest{Id: "b-binding-restore"}))
	if connect.CodeOf(err) != connect.CodeInternal || !strings.Contains(err.Error(), "cannot verify world bindings") {
		t.Fatalf("binding lookup failure must refuse restore, got %v", err)
	}
	got, err := os.ReadFile(filepath.Join(serverDataDir, "world", "level.dat"))
	if err != nil || string(got) != "original-world" {
		t.Fatalf("world bytes changed on binding lookup failure: %q, %v", got, err)
	}
	rec, err := store.GetBackupRecord(ctx, "b-binding-restore")
	if err != nil || rec.Status != "complete" {
		t.Fatalf("archive status changed on binding lookup failure: %+v, %v", rec, err)
	}
}
