// SPDX-License-Identifier: MPL-2.0
package services

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"connectrpc.com/connect"

	v1 "carbonmine.dev/panel/gen/go/carbonpanel/v1"
	"carbonmine.dev/panel/internal/activity"
	storage "carbonmine.dev/panel/internal/db"
	"carbonmine.dev/panel/internal/worldlib"
)

// freshRevisionArchive builds a Java revision whose level.dat is real NBT and
// whose region folder makes the edition and dimensions detected. That keeps a
// compatibility report from being dominated by unrelated unknown findings.
func freshRevisionArchive(t *testing.T, dataVersion string) []byte {
	t.Helper()
	levelData, err := worldlib.WriteFreshLevelData(map[string]string{"level-name": "world"}, dataVersion)
	if err != nil {
		t.Fatalf("write level.dat: %v", err)
	}
	path := filepath.Join(t.TempDir(), "revision.zip")
	writeLayoutArchive(t, path, map[string]string{
		"world/level.dat":        string(levelData),
		"world/region/r.0.0.mca": "region-bytes",
	})
	return readFileBytes(t, path)
}

// multiFamilyRevisionArchive models a documented split-dimension backup: the
// selected world family carries level.dat and overworld regions, and its
// nether sibling is a separate top-level family.
func multiFamilyRevisionArchive(t *testing.T, dataVersion string) []byte {
	t.Helper()
	levelData, err := worldlib.WriteFreshLevelData(map[string]string{"level-name": "world"}, dataVersion)
	if err != nil {
		t.Fatalf("write level.dat: %v", err)
	}
	path := filepath.Join(t.TempDir(), "multi-family.zip")
	writeLayoutArchive(t, path, map[string]string{
		"world/level.dat":               string(levelData),
		"world/region/r.0.0.mca":        "overworld-region",
		"world_nether/level.dat":        string(levelData),
		"world_nether/region/r.0.0.mca": "nether-region",
	})
	return readFileBytes(t, path)
}

func storeRevisionArchive(t *testing.T, store *storage.Store, libraryRoot, name string, archive []byte, mcVersion, dataVersion string) *storage.WorldRevision {
	t.Helper()
	path := filepath.Join(libraryRoot, name+".zip")
	if err := os.WriteFile(path, archive, 0o644); err != nil {
		t.Fatal(err)
	}
	sha := sha256Hex(archive)
	rev := &storage.WorldRevision{
		ID: worldlib.RevisionID(sha), WorldEntryID: "wld_" + name, SHA256: sha,
		SizeBytes: int64(len(archive)), EntryCount: 2, MCVersion: mcVersion,
		DataVersion: dataVersion, ModLoader: "vanilla", StoragePath: path,
	}
	if err := store.PutWorldRevision(context.Background(), rev); err != nil {
		t.Fatal(err)
	}
	return rev
}

func TestCreateWorldFromConfigRefusesUnsupportedEdition(t *testing.T) {
	ctx := context.Background()
	store := newWorldRPCStore(t)
	libraryRoot := t.TempDir()
	svc := newWorldRPCService(t, store, libraryRoot, &worldTestLifecycle{})

	res, err := svc.CreateWorldFromConfig(ctx, connect.NewRequest(&v1.CreateWorldFromConfigRequest{
		Name: "Bedrock world", Edition: "bedrock", McVersion: "1.21.1",
		ModLoader: v1.ModLoader_MOD_LOADER_VANILLA, DataVersion: "3955",
		Values: map[string]string{"level-name": "world"}, RequestId: "create-bedrock",
	}))
	if err == nil {
		t.Fatalf("non-Java creation succeeded: %+v", res.Msg)
	}
	if connect.CodeOf(err) != connect.CodeInvalidArgument {
		t.Fatalf("non-Java creation error = %v (%v), want invalid_argument", connect.CodeOf(err), err)
	}
	if !strings.Contains(strings.ToLower(err.Error()), "java") {
		t.Fatalf("non-Java creation error = %v, want an explicit supported-edition reason", err)
	}
	var entries, revisions int64
	store.DB().Model(&storage.WorldEntry{}).Count(&entries)
	store.DB().Model(&storage.WorldRevision{}).Count(&revisions)
	if entries != 0 || revisions != 0 {
		t.Fatalf("refused creation wrote entries=%d revisions=%d", entries, revisions)
	}
	if files, err := os.ReadDir(libraryRoot); err != nil || len(files) != 0 {
		t.Fatalf("refused creation left library files: %v, %v", files, err)
	}
}

func TestPreviewWorldConfigReportsUnsupportedEdition(t *testing.T) {
	ctx := context.Background()
	store := newWorldRPCStore(t)
	svc := newWorldRPCService(t, store, t.TempDir(), &worldTestLifecycle{})
	res, err := svc.PreviewWorldConfig(ctx, connect.NewRequest(&v1.PreviewWorldConfigRequest{
		Edition: "bedrock", McVersion: "1.21.1",
		ModLoader: v1.ModLoader_MOD_LOADER_VANILLA, DataVersion: "3955",
		Values: map[string]string{"level-name": "world"},
	}))
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.ToLower(strings.Join(res.Msg.GetPreview().GetValidationErrors(), "; "))
	if !strings.Contains(joined, "java") {
		t.Fatalf("preview validation errors = %v, want an explicit Java-only reason", res.Msg.GetPreview().GetValidationErrors())
	}
}

func TestCreateWorldFromConfigDeduplicatedRevisionReturnsItsEntry(t *testing.T) {
	ctx := context.Background()
	store := newWorldRPCStore(t)
	libraryRoot := t.TempDir()
	svc := newWorldRPCService(t, store, libraryRoot, &worldTestLifecycle{})
	req := func(requestID string) *v1.CreateWorldFromConfigRequest {
		return &v1.CreateWorldFromConfigRequest{
			Name: "Repeated world", Edition: "java", McVersion: "1.21.1",
			ModLoader: v1.ModLoader_MOD_LOADER_VANILLA, DataVersion: "3955",
			Values: map[string]string{"level-name": "world"}, RequestId: requestID,
		}
	}

	first, err := svc.CreateWorldFromConfig(ctx, connect.NewRequest(req("create-once")))
	if err != nil {
		t.Fatal(err)
	}
	second, err := svc.CreateWorldFromConfig(ctx, connect.NewRequest(req("create-twice")))
	if err != nil {
		t.Fatal(err)
	}
	if first.Msg.GetEntry().GetId() == "" || first.Msg.GetRevision().GetId() == "" {
		t.Fatalf("first creation incomplete: %+v", first.Msg)
	}
	if second.Msg.GetEntry() == nil || second.Msg.GetEntry().GetId() != first.Msg.GetEntry().GetId() {
		t.Fatalf("deduplicated creation entry = %+v, want %q", second.Msg.GetEntry(), first.Msg.GetEntry().GetId())
	}
	if second.Msg.GetRevision().GetId() != first.Msg.GetRevision().GetId() {
		t.Fatalf("deduplicated creation revision = %q, want %q", second.Msg.GetRevision().GetId(), first.Msg.GetRevision().GetId())
	}
	var entries int64
	store.DB().Model(&storage.WorldEntry{}).Count(&entries)
	if entries != 1 {
		t.Fatalf("deduplicated creation wrote %d entries, want 1", entries)
	}
}

func TestListWorldEntriesReportsRevisionCount(t *testing.T) {
	ctx := context.Background()
	store := newWorldRPCStore(t)
	svc := newWorldRPCService(t, store, t.TempDir(), &worldTestLifecycle{})
	entry := &storage.WorldEntry{ID: "wld_counted", Name: "Counted", Edition: "java"}
	if err := store.CreateWorldEntry(ctx, entry); err != nil {
		t.Fatal(err)
	}
	for i, sum := range []string{strings.Repeat("a", 64), strings.Repeat("b", 64)} {
		rev := &storage.WorldRevision{
			ID: worldlib.RevisionID(sum), WorldEntryID: entry.ID, SHA256: sum,
			SizeBytes: int64(i + 1), EntryCount: 1,
		}
		if err := store.PutWorldRevision(ctx, rev); err != nil {
			t.Fatal(err)
		}
	}

	res, err := svc.ListWorldEntries(ctx, connect.NewRequest(&v1.ListWorldEntriesRequest{}))
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Msg.GetEntries()) != 1 {
		t.Fatalf("entries = %+v", res.Msg.GetEntries())
	}
	if got := res.Msg.GetEntries()[0].GetRevisionCount(); got != 2 {
		t.Fatalf("revision_count = %d, want 2", got)
	}
}

func TestCheckCompatibilityInspectsConfiguredFamily(t *testing.T) {
	ctx := context.Background()
	store := newWorldRPCStore(t)
	root := t.TempDir()
	libraryRoot := filepath.Join(root, "library")
	dataRoot := filepath.Join(root, "server")
	server, _ := seedWorldRPC(t, store, dataRoot, libraryRoot, 7)
	server.MCVersion = "1.21.1"
	server.ModLoader = storage.ModLoaderVanilla
	if err := store.UpdateServer(ctx, server); err != nil {
		t.Fatal(err)
	}
	archive := multiFamilyRevisionArchive(t, "3953")
	rev := storeRevisionArchive(t, store, libraryRoot, "multi-family", archive, "1.21", "")
	svc := newWorldRPCService(t, store, libraryRoot, &worldTestLifecycle{})

	res, err := svc.CheckCompatibility(ctx, connect.NewRequest(&v1.CheckCompatibilityRequest{
		RevisionId: rev.ID, ServerId: server.ID,
	}))
	if err != nil {
		t.Fatal(err)
	}
	report := res.Msg.GetReport()
	finding := func(subject string) *v1.CompatibilityFinding {
		t.Helper()
		for _, f := range report.GetFindings() {
			if f.GetSubject() == subject {
				return f
			}
		}
		t.Fatalf("report has no %s finding: %+v", subject, report.GetFindings())
		return nil
	}
	if got := finding("edition"); got.GetConfidence() != "detected" || got.GetValue() != "java" {
		t.Fatalf("edition = %+v, want detected java", got)
	}
	if got := finding("data_version"); got.GetConfidence() != "detected" || got.GetValue() != "3953" {
		t.Fatalf("data_version = %+v, want detected 3953", got)
	}
	dimensions := finding("dimensions")
	if !strings.Contains(dimensions.GetValue(), "world") || !strings.Contains(dimensions.GetValue(), "world_nether") {
		t.Fatalf("dimensions = %q, want the configured family and its sibling", dimensions.GetValue())
	}
	if got := report.GetOverall(); got != "compatible" {
		t.Fatalf("overall = %q, want compatible", got)
	}
}

func TestCheckCompatibilityUsesTargetVersionNotRevisionDataVersion(t *testing.T) {
	ctx := context.Background()
	store := newWorldRPCStore(t)
	root := t.TempDir()
	libraryRoot := filepath.Join(root, "library")
	dataRoot := filepath.Join(root, "server")
	server, _ := seedWorldRPC(t, store, dataRoot, libraryRoot, 7)
	server.MCVersion = "1.20.1"
	server.ModLoader = storage.ModLoaderVanilla
	if err := store.UpdateServer(ctx, server); err != nil {
		t.Fatal(err)
	}
	archive := freshRevisionArchive(t, "3953")
	rev := storeRevisionArchive(t, store, libraryRoot, "newer", archive, "1.21", "3953")
	svc := newWorldRPCService(t, store, libraryRoot, &worldTestLifecycle{})

	res, err := svc.CheckCompatibility(ctx, connect.NewRequest(&v1.CheckCompatibilityRequest{
		RevisionId: rev.ID, ServerId: server.ID,
	}))
	if err != nil {
		t.Fatal(err)
	}
	if got := res.Msg.GetReport().GetOverall(); got != "blocked" {
		t.Fatalf("overall = %q, want blocked for a downgrade target", got)
	}
	found := false
	for _, tr := range res.Msg.GetReport().GetTransforms() {
		if tr.GetName() == "in_place_downgrade" && tr.GetStatus() == "blocked" {
			found = true
		}
	}
	if !found {
		t.Fatalf("transforms = %+v, want blocked in_place_downgrade", res.Msg.GetReport().GetTransforms())
	}
}

func TestBindWorldRefusesRevisionNewerThanTargetVersion(t *testing.T) {
	ctx := context.Background()
	store := newWorldRPCStore(t)
	root := t.TempDir()
	libraryRoot := filepath.Join(root, "library")
	dataRoot := filepath.Join(root, "server")
	server, _ := seedWorldRPC(t, store, dataRoot, libraryRoot, 7)
	server.MCVersion = "1.20.1"
	server.ModLoader = storage.ModLoaderVanilla
	if err := store.UpdateServer(ctx, server); err != nil {
		t.Fatal(err)
	}
	archive := multiFamilyRevisionArchive(t, "3953")
	rev := storeRevisionArchive(t, store, libraryRoot, "bind-newer", archive, "1.21", "3953")
	live := filepath.Join(dataRoot, "world", "level.dat")
	if err := os.WriteFile(live, []byte("existing-live"), 0o644); err != nil {
		t.Fatal(err)
	}
	life := &worldTestLifecycle{running: true}
	svc := newWorldRPCService(t, store, libraryRoot, life)
	archiveHash := sha256Hex(readFileBytes(t, rev.StoragePath))

	res, err := svc.BindWorld(ctx, connect.NewRequest(&v1.BindWorldRequest{
		ServerId: server.ID, LevelName: "world", RevisionId: rev.ID, RequestId: "bind-downgrade",
	}))
	if connect.CodeOf(err) != connect.CodeFailedPrecondition {
		t.Fatalf("bind newer revision = %v (%v) response=%+v, want failed_precondition", connect.CodeOf(err), err, res)
	}
	if life.stops != 0 || life.starts != 0 || !life.running {
		t.Fatalf("refused bind mutated lifecycle: %+v", life)
	}
	if got := string(readFileBytes(t, live)); got != "existing-live" {
		t.Fatalf("refused bind changed live bytes: %q", got)
	}
	if got := sha256Hex(readFileBytes(t, rev.StoragePath)); got != archiveHash {
		t.Fatalf("refused bind changed immutable revision bytes: %s -> %s", archiveHash, got)
	}
	if ops, err := store.ListServerOperations(ctx); err != nil || len(ops) != 0 {
		t.Fatalf("refused bind created a journal row: %+v, %v", ops, err)
	}
	if _, err := store.GetWorldBinding(ctx, server.ID, "world"); err == nil {
		t.Fatal("refused bind created a binding")
	}
}

func TestCheckCompatibilityReportsServerIdentityMode(t *testing.T) {
	ctx := context.Background()
	store := newWorldRPCStore(t)
	root := t.TempDir()
	libraryRoot := filepath.Join(root, "library")
	dataRoot := filepath.Join(root, "server")
	server, _ := seedWorldRPC(t, store, dataRoot, libraryRoot, 7)
	server.MCVersion = "1.21.1"
	server.ModLoader = storage.ModLoaderVanilla
	if err := store.UpdateServer(ctx, server); err != nil {
		t.Fatal(err)
	}
	archive := freshRevisionArchive(t, "3953")
	rev := storeRevisionArchive(t, store, libraryRoot, "identity", archive, "1.21", "")
	svc := newWorldRPCService(t, store, libraryRoot, &worldTestLifecycle{})

	check := func(label string) *v1.CompatibilityReport {
		t.Helper()
		res, err := svc.CheckCompatibility(ctx, connect.NewRequest(&v1.CheckCompatibilityRequest{
			RevisionId: rev.ID, ServerId: server.ID,
		}))
		if err != nil {
			t.Fatalf("%s: %v", label, err)
		}
		return res.Msg.GetReport()
	}
	identityValue := func(report *v1.CompatibilityReport) string {
		t.Helper()
		for _, finding := range report.GetFindings() {
			if finding.GetSubject() == "player_identity" {
				return finding.GetValue()
			}
		}
		t.Fatalf("report has no player_identity finding: %+v", report.GetFindings())
		return ""
	}

	// The panel default is online mode; an unset pointer must not be reported
	// as an offline server.
	report := check("default online mode")
	if got := identityValue(report); got != "online" {
		t.Fatalf("default player_identity = %q, want online", got)
	}
	if got := report.GetOverall(); got != "compatible" {
		t.Fatalf("default overall = %q, want compatible", got)
	}

	offline := false
	cfg, err := store.GetServerConfig(ctx, server.ID)
	if err != nil {
		t.Fatal(err)
	}
	cfg.OnlineMode = &offline
	if err := store.SaveServerConfig(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	report = check("offline mode")
	if got := identityValue(report); got != "offline" {
		t.Fatalf("offline player_identity = %q, want offline", got)
	}
	if got := report.GetOverall(); got != "requires_decision" {
		t.Fatalf("offline overall = %q, want requires_decision", got)
	}
}

func TestUnbindWorldMissingBindingIsNotFoundAndEmitsNoEvent(t *testing.T) {
	ctx := context.Background()
	store := newWorldRPCStore(t)
	root := t.TempDir()
	libraryRoot := filepath.Join(root, "library")
	server, _ := seedWorldRPC(t, store, filepath.Join(root, "data"), libraryRoot, 7)
	svc := newWorldRPCService(t, store, libraryRoot, &worldTestLifecycle{})

	_, err := svc.UnbindWorld(ctx, connect.NewRequest(&v1.UnbindWorldRequest{
		ServerId: server.ID, LevelName: "world", RequestId: "unbind-fresh-noop",
	}))
	if connect.CodeOf(err) != connect.CodeNotFound {
		t.Fatalf("fresh unbind with no binding = %v (%v), want not_found", connect.CodeOf(err), err)
	}
	if got := countWorldEvents(t, store, activity.EventWorldUnbind, server.ID, "unbind-fresh-noop"); got != 0 {
		t.Fatalf("fresh no-op unbind events = %d, want 0", got)
	}
}

func TestCreateWorldFromConfigRecordsTimestampsAndProvenance(t *testing.T) {
	ctx := context.Background()
	store := newWorldRPCStore(t)
	svc := newWorldRPCService(t, store, t.TempDir(), &worldTestLifecycle{})
	res, err := svc.CreateWorldFromConfig(ctx, connect.NewRequest(&v1.CreateWorldFromConfigRequest{
		Name: "Provenanced", Edition: "java", McVersion: "1.21.1",
		ModLoader: v1.ModLoader_MOD_LOADER_VANILLA, DataVersion: "3955",
		Values:             map[string]string{"level-name": "world"},
		LicenseAttestation: "Panel-generated world owned by the operator",
		RequestId:          "create-provenance",
	}))
	if err != nil {
		t.Fatal(err)
	}
	if res.Msg.GetEntry().GetCreatedAt() == nil || res.Msg.GetEntry().GetCreatedAt().AsTime().IsZero() {
		t.Fatalf("entry createdAt = %v", res.Msg.GetEntry().GetCreatedAt())
	}
	if got := res.Msg.GetEntry().GetEdition(); got != "java" {
		t.Fatalf("entry edition = %q, want explicit java", got)
	}
	if res.Msg.GetEntry().GetRevisionCount() != 1 {
		t.Fatalf("entry revision_count = %d, want 1", res.Msg.GetEntry().GetRevisionCount())
	}
	if res.Msg.GetRevision().GetCreatedAt() == nil || res.Msg.GetRevision().GetCreatedAt().AsTime().IsZero() {
		t.Fatalf("revision createdAt = %v", res.Msg.GetRevision().GetCreatedAt())
	}
	prov, err := storage.DecodeWorldProvenance(res.Msg.GetRevision().GetProvenance())
	if err != nil {
		t.Fatal(err)
	}
	if prov.SHA256 != res.Msg.GetRevision().GetSha256() || prov.SHA256 == "" {
		t.Fatalf("provenance sha = %q, want revision sha %q", prov.SHA256, res.Msg.GetRevision().GetSha256())
	}
	if prov.License != "Panel-generated world owned by the operator" {
		t.Fatalf("provenance license = %q", prov.License)
	}
}

// TestCreateWorldFromConfigSameSHALoserKeepsWinnerArchive models the concurrent
// create race without a scheduler: the stored revision keeps the winner's
// content-addressed archive path but has a synthetic, non-content-addressed id,
// so the deterministic pre-check misses and the next identical create reaches
// PutWorldRevision with the same SHA. The failed insert must re-query by hash,
// keep the shared archive, and return the existing entry instead of deleting
// bytes the winner's immutable revision still references.
func TestCreateWorldFromConfigSameSHALoserKeepsWinnerArchive(t *testing.T) {
	ctx := context.Background()
	store := newWorldRPCStore(t)
	libraryRoot := t.TempDir()
	svc := newWorldRPCService(t, store, libraryRoot, &worldTestLifecycle{})
	req := func(requestID string) *v1.CreateWorldFromConfigRequest {
		return &v1.CreateWorldFromConfigRequest{
			Name: "Racing world", Edition: "java", McVersion: "1.21.1",
			ModLoader: v1.ModLoader_MOD_LOADER_VANILLA, DataVersion: "3955",
			Values: map[string]string{"level-name": "world"}, RequestId: requestID,
		}
	}

	first, err := svc.CreateWorldFromConfig(ctx, connect.NewRequest(req("create-race-winner")))
	if err != nil {
		t.Fatal(err)
	}
	winnerEntryID := first.Msg.GetEntry().GetId()
	winnerRevisionID := first.Msg.GetRevision().GetId()
	if winnerEntryID == "" || winnerRevisionID == "" {
		t.Fatalf("winner creation incomplete: %+v", first.Msg)
	}

	// Synthetic same-SHA conflict: same bytes and same storage path, different
	// revision id so the deterministic revision-id pre-check cannot see it.
	syntheticID := "rev_synthetic_same_sha_winner"
	if syntheticID == winnerRevisionID {
		t.Fatal("synthetic revision id collides with the content-addressed id")
	}
	updated := store.DB().Model(&storage.WorldRevision{}).Where("id = ?", winnerRevisionID).Update("id", syntheticID)
	if updated.Error != nil || updated.RowsAffected != 1 {
		t.Fatalf("synthetic revision update = %v rows=%d", updated.Error, updated.RowsAffected)
	}
	updated = store.DB().Model(&storage.WorldEntry{}).Where("id = ?", winnerEntryID).Update("current_revision_id", syntheticID)
	if updated.Error != nil || updated.RowsAffected != 1 {
		t.Fatalf("synthetic entry update = %v rows=%d", updated.Error, updated.RowsAffected)
	}

	winner, err := store.GetWorldRevision(ctx, syntheticID)
	if err != nil {
		t.Fatal(err)
	}
	archivePath := winner.StoragePath
	winnerSHA := sha256Hex(readFileBytes(t, archivePath))

	// Two retries prove the loser never removes the archive and always returns
	// a usable entry tied to the existing revision.
	for attempt := 1; attempt <= 2; attempt++ {
		res, err := svc.CreateWorldFromConfig(ctx, connect.NewRequest(req(fmt.Sprintf("create-race-loser-%d", attempt))))
		if err != nil {
			t.Fatalf("attempt %d: %v", attempt, err)
		}
		if got := res.Msg.GetEntry().GetId(); got != winnerEntryID {
			t.Fatalf("attempt %d entry = %q, want winner %q", attempt, got, winnerEntryID)
		}
		if got := res.Msg.GetRevision().GetId(); got != syntheticID {
			t.Fatalf("attempt %d revision = %q, want existing %q", attempt, got, syntheticID)
		}
		if _, err := store.GetWorldEntry(ctx, winnerEntryID); err != nil {
			t.Fatalf("attempt %d returned an unusable entry: %v", attempt, err)
		}
		if got := sha256Hex(readFileBytes(t, archivePath)); got != winnerSHA {
			t.Fatalf("attempt %d archive = %s, want existing %s", attempt, got, winnerSHA)
		}
	}

	var entries, revisions int64
	store.DB().Model(&storage.WorldEntry{}).Count(&entries)
	store.DB().Model(&storage.WorldRevision{}).Count(&revisions)
	if entries != 1 || revisions != 1 {
		t.Fatalf("race left entries=%d revisions=%d, want 1 and 1", entries, revisions)
	}
}
