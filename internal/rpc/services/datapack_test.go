// SPDX-License-Identifier: MPL-2.0
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.

package services

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	v1 "carbonmine.dev/panel/gen/go/carbonpanel/v1"
	"carbonmine.dev/panel/internal/config"
	storage "carbonmine.dev/panel/internal/db"
	"carbonmine.dev/panel/internal/indexers"
	"carbonmine.dev/panel/internal/platform/logger"
	"carbonmine.dev/panel/internal/platform/upload"
	"carbonmine.dev/panel/internal/staging"
	"connectrpc.com/connect"
	"github.com/stretchr/testify/require"
)

func TestDisplayNameFromFilename(t *testing.T) {
	if got := displayNameFromFilename("my-pack.zip"); got != "my-pack" {
		t.Errorf("displayNameFromFilename = %q, want %q", got, "my-pack")
	}
	if got := displayNameFromFilename("noext"); got != "noext" {
		t.Errorf("displayNameFromFilename = %q, want %q", got, "noext")
	}
}

type fakeDatapackIndexer struct {
	name      string
	datapacks []indexers.Datapack
	total     int
	err       error
	file      *indexers.DatapackFile
	origin    string
}

func (f *fakeDatapackIndexer) SearchDatapacks(_ context.Context, _, _ string, _, _ int) (*indexers.DatapackSearchResult, error) {
	if f.err != nil {
		return nil, f.err
	}
	return &indexers.DatapackSearchResult{Datapacks: f.datapacks, TotalCount: f.total}, nil
}

func (f *fakeDatapackIndexer) GetDatapackLatestFile(context.Context, string, string) (*indexers.DatapackFile, error) {
	if f.file == nil {
		return nil, errors.New("not implemented")
	}
	return f.file, nil
}

func (f *fakeDatapackIndexer) Origin() string { return f.origin }

func (f *fakeDatapackIndexer) GetIndexerName() string { return f.name }

// TestSearchDatapacksMergesProviders covers multi-provider search: results are
// merged by popularity and one provider's outage degrades coverage instead of
// failing the whole search.
func TestSearchDatapacksMergesProviders(t *testing.T) {
	a := &fakeDatapackIndexer{name: "a", total: 10, datapacks: []indexers.Datapack{
		{ID: "a1", Name: "A1", DownloadCount: 5},
		{ID: "a2", Name: "A2", DownloadCount: 50},
	}}
	b := &fakeDatapackIndexer{name: "b", total: 20, datapacks: []indexers.Datapack{
		{ID: "b1", Name: "B1", DownloadCount: 100},
	}}
	broken := &fakeDatapackIndexer{name: "broken", err: errors.New("boom")}

	s := &DatapackService{
		config:        &config.Config{},
		log:           logger.New(),
		searchIndexes: []indexers.DatapackIndexer{a, b, broken},
	}

	res, err := s.SearchDatapacks(context.Background(), connect.NewRequest(&v1.SearchDatapacksRequest{Limit: 10}))
	require.NoError(t, err)
	require.Equal(t, int32(30), res.Msg.TotalCount)

	var ids []string
	for _, d := range res.Msg.Datapacks {
		ids = append(ids, d.Id)
	}
	require.Equal(t, []string{"b1", "a2", "a1"}, ids, "merged by popularity across providers")
	require.Len(t, res.Msg.Warnings, 1, "the failed provider must be surfaced")
	require.Contains(t, res.Msg.Warnings[0], "broken")
	require.NotContains(t, res.Msg.Warnings[0], "boom", "raw provider errors are not UI-safe")
}

// TestSearchDatapacksEmptySuccess: every provider answered with zero matches;
// that is an empty success, not an outage and not a warning.
func TestSearchDatapacksEmptySuccess(t *testing.T) {
	s := &DatapackService{
		config: &config.Config{},
		log:    logger.New(),
		searchIndexes: []indexers.DatapackIndexer{
			&fakeDatapackIndexer{name: "a"},
			&fakeDatapackIndexer{name: "b"},
		},
	}

	res, err := s.SearchDatapacks(context.Background(), connect.NewRequest(&v1.SearchDatapacksRequest{}))
	require.NoError(t, err)
	require.Empty(t, res.Msg.Datapacks)
	require.Empty(t, res.Msg.Warnings)
}

// TestSearchDatapacksProviderFailuresAreRedacted: a total outage carries only
// provider names and classified kinds, never the query or response body.
func TestSearchDatapacksProviderFailuresAreRedacted(t *testing.T) {
	query := "needle-query"
	body := "SECRET_PROVIDER_BODY"
	s := &DatapackService{
		config: &config.Config{},
		log:    logger.New(),
		searchIndexes: []indexers.DatapackIndexer{
			&fakeDatapackIndexer{name: "x", err: indexers.NewAPIError("x", http.StatusServiceUnavailable, "https://provider.invalid/search?q="+query, body)},
			&fakeDatapackIndexer{name: "y", err: errors.New(body)},
		},
	}

	_, err := s.SearchDatapacks(context.Background(), connect.NewRequest(&v1.SearchDatapacksRequest{Query: query}))
	require.Error(t, err)
	require.Equal(t, connect.CodeUnavailable, connect.CodeOf(err))
	require.Contains(t, err.Error(), indexers.ProviderSearchUnavailablePrefix)
	require.Contains(t, err.Error(), "x: API error, status 503")
	require.NotContains(t, err.Error(), query)
	require.NotContains(t, err.Error(), body)
	require.NotContains(t, err.Error(), "provider.invalid")
}

// TestSearchDatapacksAllProvidersFail: a total outage is still an error.
func TestSearchDatapacksAllProvidersFail(t *testing.T) {
	s := &DatapackService{
		config: &config.Config{},
		log:    logger.New(),
		searchIndexes: []indexers.DatapackIndexer{
			&fakeDatapackIndexer{name: "x", err: errors.New("down")},
			&fakeDatapackIndexer{name: "y", err: errors.New("also down")},
		},
	}
	_, err := s.SearchDatapacks(context.Background(), connect.NewRequest(&v1.SearchDatapacksRequest{}))
	require.Error(t, err)
	require.Equal(t, connect.CodeUnavailable, connect.CodeOf(err),
		"a total outage is unavailable, not an empty catalog")
	require.Contains(t, err.Error(), indexers.ProviderSearchUnavailablePrefix)
}

func zipArchiveBytes(t *testing.T, entries map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, content := range entries {
		w, err := zw.Create(name)
		require.NoError(t, err)
		_, err = w.Write([]byte(content))
		require.NoError(t, err)
	}
	require.NoError(t, zw.Close())
	return buf.Bytes()
}

func newUploadTestService(t *testing.T) (*DatapackService, *upload.Manager, *storage.Server) {
	t.Helper()
	store, err := storage.NewSQLiteStore(&config.Config{
		Database: config.DatabaseConfig{Path: filepath.Join(t.TempDir(), "panel.sqlite")},
	})
	require.NoError(t, err)
	require.NoError(t, store.Migrate())
	t.Cleanup(func() { _ = store.Close() })

	server := &storage.Server{ID: "srv-up", Name: "up", DataPath: t.TempDir(), MCVersion: "1.21.1"}
	require.NoError(t, store.CreateServer(context.Background(), server))

	um := upload.NewManager(t.TempDir(), time.Minute, 10<<20, logger.New())
	t.Cleanup(um.Stop)
	return NewDatapackService(store, &config.Config{}, um, logger.New()), um, server
}

func uploadSession(t *testing.T, um *upload.Manager, filename string, data []byte) string {
	t.Helper()
	sess, err := um.InitSession(filename, int64(len(data)), int32(len(data)))
	require.NoError(t, err)
	_, done, err := um.WriteStream(sess.ID, bytes.NewReader(data), 0)
	require.NoError(t, err)
	require.True(t, done)
	return sess.ID
}

func TestUploadDatapack(t *testing.T) {
	t.Run("installs a valid upload", func(t *testing.T) {
		s, um, server := newUploadTestService(t)
		data := zipArchiveBytes(t, map[string]string{
			"pack.mcmeta":      `{"pack":{"pack_format":34}}`,
			"data/minecraft/x": "",
		})
		session := uploadSession(t, um, "my-pack.zip", data)

		res, err := s.UploadDatapack(context.Background(), connect.NewRequest(&v1.UploadDatapackRequest{
			ServerId:        server.ID,
			UploadSessionId: session,
		}))
		require.NoError(t, err)
		require.Equal(t, "my-pack.zip", res.Msg.Datapack.FileName)
		require.Equal(t, "my-pack", res.Msg.Datapack.DisplayName)
		require.Equal(t, "34", res.Msg.Datapack.PackFormat, "declared pack format must surface")
		require.Empty(t, res.Msg.Datapack.FormatWarning, "an older pack format must not warn")

		installed := filepath.Join(server.DataPath, "world", "datapacks", "my-pack.zip")
		require.FileExists(t, installed)
	})

	t.Run("repairs wrapper archives", func(t *testing.T) {
		s, um, server := newUploadTestService(t)
		data := zipArchiveBytes(t, map[string]string{
			"my-pack/pack.mcmeta":      `{"pack":{"pack_format":34}}`,
			"my-pack/data/minecraft/x": "",
		})
		session := uploadSession(t, um, "wrapped.zip", data)

		_, err := s.UploadDatapack(context.Background(), connect.NewRequest(&v1.UploadDatapackRequest{
			ServerId:        server.ID,
			UploadSessionId: session,
		}))
		require.NoError(t, err)
		require.FileExists(t, filepath.Join(server.DataPath, "world", "datapacks", "wrapped.zip"))
	})

	t.Run("warns on future pack formats", func(t *testing.T) {
		s, um, server := newUploadTestService(t)
		data := zipArchiveBytes(t, map[string]string{"pack.mcmeta": `{"pack":{"pack_format":57}}`})
		session := uploadSession(t, um, "future.zip", data)

		res, err := s.UploadDatapack(context.Background(), connect.NewRequest(&v1.UploadDatapackRequest{
			ServerId:        server.ID,
			UploadSessionId: session,
		}))
		require.NoError(t, err)
		require.Equal(t, "57", res.Msg.Datapack.PackFormat)
		require.NotEmpty(t, res.Msg.Datapack.FormatWarning, "a pack built for a newer Minecraft must warn")
	})

	t.Run("rejects non-datapack uploads and cleans the session", func(t *testing.T) {
		s, um, server := newUploadTestService(t)
		data := zipArchiveBytes(t, map[string]string{"readme.txt": "not a pack"})
		session := uploadSession(t, um, "junk.zip", data)

		_, err := s.UploadDatapack(context.Background(), connect.NewRequest(&v1.UploadDatapackRequest{
			ServerId:        server.ID,
			UploadSessionId: session,
		}))
		require.Error(t, err)
		require.Equal(t, connect.CodeInvalidArgument, connect.CodeOf(err))

		_, _, getErr := um.GetTempPath(session)
		require.Error(t, getErr, "failed upload must clean up its session")

		entries, readErr := filepath.Glob(filepath.Join(server.DataPath, "world", "datapacks", "*"))
		require.NoError(t, readErr)
		require.Empty(t, entries, "nothing may land in the world")
	})

	t.Run("rejects unsafe names and missing sessions", func(t *testing.T) {
		s, um, server := newUploadTestService(t)
		data := zipArchiveBytes(t, map[string]string{"pack.mcmeta": `{}`})
		session := uploadSession(t, um, "pack.zip", data)

		_, err := s.UploadDatapack(context.Background(), connect.NewRequest(&v1.UploadDatapackRequest{
			ServerId:        server.ID,
			UploadSessionId: session,
			FileName:        "../evil.zip",
		}))
		require.Error(t, err)
		require.Equal(t, connect.CodeInvalidArgument, connect.CodeOf(err))

		_, err = s.UploadDatapack(context.Background(), connect.NewRequest(&v1.UploadDatapackRequest{
			ServerId: server.ID,
		}))
		require.Error(t, err)
		require.Equal(t, connect.CodeInvalidArgument, connect.CodeOf(err))
	})
}

func TestDatapackStageJoinsExistingBatchWithoutChangingWindow(t *testing.T) {
	s, um, server := newUploadTestService(t)
	ctx := context.Background()
	payload := zipArchiveBytes(t, map[string]string{"pack.mcmeta": `{"pack":{"pack_format":34}}`})

	firstSession := uploadSession(t, um, "first.zip", payload)
	_, err := s.UploadDatapack(ctx, connect.NewRequest(&v1.UploadDatapackRequest{
		ServerId:        server.ID,
		UploadSessionId: firstSession,
		Stage:           true,
	}))
	require.NoError(t, err)
	batch, err := s.store.OpenUpdateBatch(ctx, server.ID)
	require.NoError(t, err)
	require.NotNil(t, batch)

	updated, err := s.store.UpdateOpenBatchWindow(ctx, server.ID, batch.ID, storage.UpdateWindowIdle, nil, 10, batch.Revision)
	require.NoError(t, err)
	require.Equal(t, string(storage.UpdateWindowIdle), updated.Window)

	secondSession := uploadSession(t, um, "second.zip", payload)
	_, err = s.UploadDatapack(ctx, connect.NewRequest(&v1.UploadDatapackRequest{
		ServerId:              server.ID,
		UploadSessionId:       secondSession,
		Stage:                 true,
		ExpectedBatchId:       updated.ID,
		ExpectedBatchRevision: updated.Revision,
	}))
	require.NoError(t, err)
	joined, err := s.store.OpenUpdateBatch(ctx, server.ID)
	require.NoError(t, err)
	require.NotNil(t, joined)
	require.Equal(t, batch.ID, joined.ID)
	require.Equal(t, string(storage.UpdateWindowIdle), joined.Window, "staging must not retarget the reviewed window")
	require.Equal(t, 10, joined.IdleMinutes)
	rows, err := s.store.ListBatchContent(ctx, batch.ID)
	require.NoError(t, err)
	require.Len(t, rows, 2)
}

func TestInstallDatapackStagedUsesBatchNotLiveWorld(t *testing.T) {
	t.Setenv("DISCO_ALLOW_LOOPBACK_TEST", "1")
	s, _, server := newUploadTestService(t)
	ctx := context.Background()
	payload := zipArchiveBytes(t, map[string]string{
		"pack.mcmeta": `{"pack":{"pack_format":34}}`,
		"data/x":      "",
	})
	archive := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/zip")
		_, _ = w.Write(payload)
	}))
	t.Cleanup(archive.Close)
	s.indexer = &fakeDatapackIndexer{
		name:   "test-index",
		origin: archive.URL,
		file: &indexers.DatapackFile{
			Filename:    "indexed.zip",
			DownloadURL: archive.URL + "/indexed.zip",
		},
	}

	res, err := s.InstallDatapack(ctx, connect.NewRequest(&v1.InstallDatapackRequest{
		ServerId:    server.ID,
		DatapackId:  "indexed-pack",
		GameVersion: "1.21.1",
		Stage:       true,
	}))
	require.NoError(t, err)
	require.True(t, res.Msg.GetStaged())
	require.Equal(t, "indexed.zip", res.Msg.Datapack.FileName)
	require.NoFileExists(t, filepath.Join(server.DataPath, "world", "datapacks", "indexed.zip"),
		"an indexed staged install must not write the live world")

	batch, err := s.store.OpenUpdateBatch(ctx, server.ID)
	require.NoError(t, err)
	require.NotNil(t, batch)
	rows, err := s.store.ListBatchContent(ctx, batch.ID)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.Equal(t, storage.StagedKindDatapack, rows[0].Kind)
	require.Equal(t, storage.StagedActionInstall, rows[0].Action)
	require.Equal(t, "world/datapacks/indexed.zip", rows[0].TargetPath)
	require.Equal(t, "indexed.zip", rows[0].FileName)
	require.Equal(t, storage.StagedStatusStaged, rows[0].Status)

	// The public stage path always fences. A caller that sends stage=true with
	// no reviewed identity (such as the MCP install_datapack tool) is refused
	// while an open batch exists, and the refusal adds no row or live file.
	_, err = s.InstallDatapack(ctx, connect.NewRequest(&v1.InstallDatapackRequest{
		ServerId:    server.ID,
		DatapackId:  "indexed-pack",
		GameVersion: "1.21.1",
		Stage:       true,
	}))
	require.Error(t, err)
	require.Equal(t, connect.CodeFailedPrecondition, connect.CodeOf(err))
	require.Contains(t, err.Error(), "an open batch appeared since it was reviewed")
	rows, err = s.store.ListBatchContent(ctx, batch.ID)
	require.NoError(t, err)
	require.Len(t, rows, 1, "the refused no-identity stage added no row")
	require.NoFileExists(t, filepath.Join(server.DataPath, "world", "datapacks", "indexed.zip"))
}

func TestStagedDatapackUndoRemovesNewlyCreatedFile(t *testing.T) {
	s, um, server := newUploadTestService(t)
	ctx := context.Background()
	payload := zipArchiveBytes(t, map[string]string{"pack.mcmeta": `{"pack":{"pack_format":34}}`})
	session := uploadSession(t, um, "fresh-pack.zip", payload)
	_, err := s.UploadDatapack(ctx, connect.NewRequest(&v1.UploadDatapackRequest{
		ServerId:        server.ID,
		UploadSessionId: session,
		Stage:           true,
	}))
	require.NoError(t, err)
	live := filepath.Join(server.DataPath, "world", "datapacks", "fresh-pack.zip")
	require.NoFileExists(t, live)

	undo, err := staging.CommitNextRestartFiles(ctx, s.store, server, nil, nil)
	require.NoError(t, err)
	require.NotNil(t, undo)
	require.FileExists(t, live, "the commit writes the new datapack")
	require.NoError(t, undo.Undo())
	require.NoFileExists(t, live, "undo removes the file the batch created")
}

func TestUploadDatapackStagedPreservesLiveUntilCommitAndRollsBack(t *testing.T) {
	s, um, server := newUploadTestService(t)
	ctx := context.Background()
	livePath := filepath.Join(server.DataPath, "world", "datapacks", "existing.zip")
	require.NoError(t, os.MkdirAll(filepath.Dir(livePath), 0o755))
	require.NoError(t, os.WriteFile(livePath, []byte("live-before"), 0o644))

	payload := zipArchiveBytes(t, map[string]string{
		"pack.mcmeta":      `{"pack":{"pack_format":34}}`,
		"data/minecraft/x": "",
	})
	firstSession := uploadSession(t, um, "existing.zip", payload)
	res, err := s.UploadDatapack(ctx, connect.NewRequest(&v1.UploadDatapackRequest{
		ServerId:        server.ID,
		UploadSessionId: firstSession,
		Stage:           true,
	}))
	require.NoError(t, err)
	require.True(t, res.Msg.GetStaged())
	require.Equal(t, "existing.zip", res.Msg.Datapack.FileName)
	live, err := os.ReadFile(livePath)
	require.NoError(t, err)
	require.Equal(t, "live-before", string(live), "staging must not replace the live datapack")

	batch, err := s.store.OpenUpdateBatch(ctx, server.ID)
	require.NoError(t, err)
	require.NotNil(t, batch)
	require.Equal(t, string(storage.UpdateWindowNextRestart), batch.Window)
	rows, err := s.store.ListBatchContent(ctx, batch.ID)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.Equal(t, storage.StagedKindDatapack, rows[0].Kind)
	require.Equal(t, storage.StagedActionInstall, rows[0].Action)
	require.Equal(t, "world/datapacks/existing.zip", rows[0].TargetPath)
	require.Equal(t, "existing.zip", rows[0].FileName)
	require.Equal(t, storage.StagedStatusStaged, rows[0].Status)
	require.Equal(t, ".carbon-panel/staged/"+rows[0].ID+"/existing.zip", rows[0].StagePath)

	secondPayload := zipArchiveBytes(t, map[string]string{
		"pack.mcmeta": `{"pack":{"pack_format":34}}`,
	})
	secondSession := uploadSession(t, um, "extra.zip", secondPayload)
	_, err = s.UploadDatapack(ctx, connect.NewRequest(&v1.UploadDatapackRequest{
		ServerId:              server.ID,
		UploadSessionId:       secondSession,
		Stage:                 true,
		ExpectedBatchId:       batch.ID,
		ExpectedBatchRevision: batch.Revision,
	}))
	require.NoError(t, err)
	joined, err := s.store.OpenUpdateBatch(ctx, server.ID)
	require.NoError(t, err)
	require.NotNil(t, joined)
	require.Equal(t, batch.ID, joined.ID, "a second staged datapack joins the one open batch")
	rows, err = s.store.ListBatchContent(ctx, batch.ID)
	require.NoError(t, err)
	require.Len(t, rows, 2)

	undo, err := staging.CommitNextRestartFiles(ctx, s.store, server, nil, nil)
	require.NoError(t, err)
	require.NotNil(t, undo)
	live, err = os.ReadFile(livePath)
	require.NoError(t, err)
	require.Equal(t, payload, live, "the next-restart commit writes the staged archive")
	for _, row := range rows {
		applied, getErr := s.store.GetStagedContent(ctx, row.ID)
		require.NoError(t, getErr)
		require.Equal(t, storage.StagedStatusApplied, applied.Status)
	}

	require.NoError(t, undo.Undo())
	live, err = os.ReadFile(livePath)
	require.NoError(t, err)
	require.Equal(t, "live-before", string(live), "rollback restores the previous live archive")
	restaged, err := s.store.GetStagedContent(ctx, rows[0].ID)
	require.NoError(t, err)
	require.Equal(t, storage.StagedStatusStaged, restaged.Status)
}

func TestUploadDatapackStageRefusesLegacyCronBatch(t *testing.T) {
	s, um, server := newUploadTestService(t)
	ctx := context.Background()
	staged, err := s.store.StageConfigChange(ctx, server.ID, map[string]any{"motd": "cron"}, storage.StagedApplyScheduled, "0 3 * * *")
	require.NoError(t, err)
	batch, err := s.store.OpenUpdateBatch(ctx, server.ID)
	require.NoError(t, err)
	require.NotNil(t, batch)

	payload := zipArchiveBytes(t, map[string]string{"pack.mcmeta": `{"pack":{"pack_format":34}}`})
	session := uploadSession(t, um, "cron-pack.zip", payload)
	_, err = s.UploadDatapack(ctx, connect.NewRequest(&v1.UploadDatapackRequest{
		ServerId:              server.ID,
		UploadSessionId:       session,
		Stage:                 true,
		ExpectedBatchId:       batch.ID,
		ExpectedBatchRevision: batch.Revision,
	}))
	require.Error(t, err)
	require.Equal(t, connect.CodeFailedPrecondition, connect.CodeOf(err))
	require.Equal(t, staged.BatchID, batch.ID)

	require.NoFileExists(t, filepath.Join(server.DataPath, "world", "datapacks", "cron-pack.zip"))
	require.Empty(t, stagedFiles(t, server.DataPath), "the refused stage removed its bytes")
	rows, err := s.store.ListStagedContent(ctx, server.ID)
	require.NoError(t, err)
	require.Empty(t, rows, "no content row joined the cron batch")
	_, _, err = um.GetTempPath(session)
	require.Error(t, err, "the refused upload session was cleaned up")
}

// The datapack entry point enforces the same stream cap as other staged
// uploads and leaves no staged bytes, row, or session behind.

func TestUploadDatapackStageRefusesOverCap(t *testing.T) {
	s, um, server := newUploadTestService(t)
	ctx := context.Background()
	payload := zipArchiveBytes(t, map[string]string{
		"pack.mcmeta":      `{"pack":{"pack_format":34}}`,
		"data/minecraft/x": strings.Repeat("A", 8<<10),
	})
	oldCap := maxStagedContentBytes
	maxStagedContentBytes = int64(len(payload) / 2)
	t.Cleanup(func() { maxStagedContentBytes = oldCap })

	session := uploadSession(t, um, "too-big.zip", payload)
	_, err := s.UploadDatapack(ctx, connect.NewRequest(&v1.UploadDatapackRequest{
		ServerId:        server.ID,
		UploadSessionId: session,
		Stage:           true,
	}))
	require.Error(t, err)
	require.Empty(t, stagedFiles(t, server.DataPath))
	rows, listErr := s.store.ListStagedContent(ctx, server.ID)
	require.NoError(t, listErr)
	require.Empty(t, rows)
	require.NoFileExists(t, filepath.Join(server.DataPath, "world", "datapacks", "too-big.zip"))
	_, _, err = um.GetTempPath(session)
	require.Error(t, err, "the oversized upload session was cleaned up")
}

// A staged datapack on an unreachable node is refused before bytes are kept.

func TestUploadDatapackStageRefusesReplacedBatch(t *testing.T) {
	s, um, server := newUploadTestService(t)
	ctx := context.Background()

	_, err := s.store.StageConfigChange(ctx, server.ID, map[string]any{"motd": "batch-a"}, storage.StagedApplyOnRestart, "")
	require.NoError(t, err)
	batchA, err := s.store.OpenUpdateBatch(ctx, server.ID)
	require.NoError(t, err)
	require.NotNil(t, batchA)
	require.Zero(t, batchA.Revision)
	require.NoError(t, s.store.DiscardUpdateBatchState(ctx, batchA.ID))

	_, err = s.store.StageConfigChange(ctx, server.ID, map[string]any{"motd": "batch-b"}, storage.StagedApplyOnRestart, "")
	require.NoError(t, err)
	batchB, err := s.store.OpenUpdateBatch(ctx, server.ID)
	require.NoError(t, err)
	require.NotNil(t, batchB)
	require.NotEqual(t, batchA.ID, batchB.ID)
	require.Zero(t, batchB.Revision, "the replacement batch is also at revision zero")

	payload := zipArchiveBytes(t, map[string]string{"pack.mcmeta": `{"pack":{"pack_format":34}}`})
	session := uploadSession(t, um, "replaced.zip", payload)
	_, err = s.UploadDatapack(ctx, connect.NewRequest(&v1.UploadDatapackRequest{
		ServerId:              server.ID,
		UploadSessionId:       session,
		Stage:                 true,
		ExpectedBatchId:       batchA.ID,
		ExpectedBatchRevision: batchA.Revision,
	}))
	require.Error(t, err)
	require.Equal(t, connect.CodeFailedPrecondition, connect.CodeOf(err),
		"a replaced batch must be refused even when both revisions are zero")
	rows, err := s.store.ListBatchContent(ctx, batchB.ID)
	require.NoError(t, err)
	require.Empty(t, rows, "the refused stage added no row to the replacement batch")
	require.Empty(t, stagedFiles(t, server.DataPath), "the refused stage removed its bytes")
	_, _, err = um.GetTempPath(session)
	require.Error(t, err, "the refused upload session was cleaned up")
}

// A legacy cron config owns its own trigger, so content cannot join that batch.

func TestUploadDatapackStageRefusesUnreachableNode(t *testing.T) {
	s, um, server := newUploadTestService(t)
	ctx := context.Background()
	require.NoError(t, s.store.CreateNode(ctx, &storage.Node{
		ID:      "remote-bare",
		Name:    "remote-bare",
		Host:    "tcp://10.0.0.8:2375",
		Enabled: true,
	}))
	server.NodeID = "remote-bare"
	require.NoError(t, s.store.UpdateServer(ctx, server))

	payload := zipArchiveBytes(t, map[string]string{"pack.mcmeta": `{"pack":{"pack_format":34}}`})
	session := uploadSession(t, um, "remote-pack.zip", payload)
	_, err := s.UploadDatapack(ctx, connect.NewRequest(&v1.UploadDatapackRequest{
		ServerId:        server.ID,
		UploadSessionId: session,
		Stage:           true,
	}))
	require.Error(t, err)
	require.Equal(t, connect.CodeUnavailable, connect.CodeOf(err))
	require.Empty(t, stagedFiles(t, server.DataPath))
	rows, listErr := s.store.ListStagedContent(ctx, server.ID)
	require.NoError(t, listErr)
	require.Empty(t, rows)
	require.NoFileExists(t, filepath.Join(server.DataPath, "world", "datapacks", "remote-pack.zip"))
}

// Committing a newly created datapack and undoing it must remove the file the
// batch created, without deleting an earlier live archive.

func TestUploadDatapackStageRefusesUnreviewedOrChangedBatch(t *testing.T) {
	s, um, server := newUploadTestService(t)
	ctx := context.Background()
	payload := zipArchiveBytes(t, map[string]string{"pack.mcmeta": `{"pack":{"pack_format":34}}`})

	first := uploadSession(t, um, "first.zip", payload)
	_, err := s.UploadDatapack(ctx, connect.NewRequest(&v1.UploadDatapackRequest{
		ServerId:        server.ID,
		UploadSessionId: first,
		Stage:           true,
	}))
	require.NoError(t, err)
	batch, err := s.store.OpenUpdateBatch(ctx, server.ID)
	require.NoError(t, err)
	require.NotNil(t, batch)

	// Empty identity means "no open batch was reviewed".
	second := uploadSession(t, um, "second.zip", payload)
	_, err = s.UploadDatapack(ctx, connect.NewRequest(&v1.UploadDatapackRequest{
		ServerId:        server.ID,
		UploadSessionId: second,
		Stage:           true,
	}))
	require.Error(t, err)
	require.Equal(t, connect.CodeFailedPrecondition, connect.CodeOf(err))
	rows, err := s.store.ListBatchContent(ctx, batch.ID)
	require.NoError(t, err)
	require.Len(t, rows, 1, "the refused stage added no row")
	require.Len(t, stagedFiles(t, server.DataPath), 1, "the refused stage removed its bytes")

	// A window edit changes the revision the operator reviewed.
	updated, err := s.store.UpdateOpenBatchWindow(ctx, server.ID, batch.ID, storage.UpdateWindowIdle, nil, 10, batch.Revision)
	require.NoError(t, err)
	stale := uploadSession(t, um, "stale.zip", payload)
	_, err = s.UploadDatapack(ctx, connect.NewRequest(&v1.UploadDatapackRequest{
		ServerId:              server.ID,
		UploadSessionId:       stale,
		Stage:                 true,
		ExpectedBatchId:       batch.ID,
		ExpectedBatchRevision: batch.Revision,
	}))
	require.Error(t, err)
	require.Equal(t, connect.CodeFailedPrecondition, connect.CodeOf(err), "a stale revision must be refused")
	rows, err = s.store.ListBatchContent(ctx, batch.ID)
	require.NoError(t, err)
	require.Len(t, rows, 1)

	// The reviewed identity admits a different target once, but repeating the
	// same target is refused instead of creating a competing row.
	third := uploadSession(t, um, "third.zip", payload)
	_, err = s.UploadDatapack(ctx, connect.NewRequest(&v1.UploadDatapackRequest{
		ServerId:              server.ID,
		UploadSessionId:       third,
		Stage:                 true,
		ExpectedBatchId:       updated.ID,
		ExpectedBatchRevision: updated.Revision,
	}))
	require.NoError(t, err)
	repeat := uploadSession(t, um, "first.zip", payload)
	_, err = s.UploadDatapack(ctx, connect.NewRequest(&v1.UploadDatapackRequest{
		ServerId:              server.ID,
		UploadSessionId:       repeat,
		Stage:                 true,
		ExpectedBatchId:       updated.ID,
		ExpectedBatchRevision: updated.Revision,
	}))
	require.Error(t, err)
	require.Equal(t, connect.CodeFailedPrecondition, connect.CodeOf(err), "a repeated target must be refused")
	rows, err = s.store.ListBatchContent(ctx, updated.ID)
	require.NoError(t, err)
	require.Len(t, rows, 2)
	require.Len(t, stagedFiles(t, server.DataPath), 2, "only the two accepted stages kept bytes")
}

// A replacement batch whose revision is also zero is still a different batch.
// The reviewed identity from the discarded batch must not silently retarget it.
