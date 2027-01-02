// SPDX-License-Identifier: MPL-2.0
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.

package services

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	v1 "carbonmine.dev/panel/gen/go/carbonpanel/v1"
	"carbonmine.dev/panel/internal/config"
	storage "carbonmine.dev/panel/internal/db"
	"carbonmine.dev/panel/internal/platform/logger"
	"carbonmine.dev/panel/internal/platform/upload"
	"connectrpc.com/connect"
	"github.com/stretchr/testify/require"
)

// serverModJar builds a valid server-side Fabric jar with padding so a test can
// pick a cap that the payload crosses partway through the stream.
func serverModJar(t *testing.T, padding int) []byte {
	t.Helper()
	return zipArchiveBytes(t, map[string]string{
		"fabric.mod.json": `{"environment":"server"}`,
		"padding.bin":     strings.Repeat("A", padding),
	})
}

// uploadSessionChunked exercises the multi-request chunk path rather than the
// single-write shortcut used by uploadSession in datapack_test.go.
func uploadSessionChunked(t *testing.T, um *upload.Manager, filename string, data []byte, chunkSize int32) string {
	t.Helper()
	require.Positive(t, chunkSize)
	sess, err := um.InitSession(filename, int64(len(data)), chunkSize)
	require.NoError(t, err)
	for i := int32(0); i < sess.TotalChunks; i++ {
		start := int(i) * int(chunkSize)
		end := start + int(chunkSize)
		if end > len(data) {
			end = len(data)
		}
		_, err := um.WriteChunk(sess.ID, i, data[start:end])
		require.NoError(t, err)
	}
	_, _, err = um.GetTempPath(sess.ID)
	require.NoError(t, err, "chunked upload must complete")
	return sess.ID
}

func requireNoStagedArtifacts(t *testing.T, store *storage.Store, server *storage.Server) {
	t.Helper()
	require.Empty(t, stagedFiles(t, server.DataPath))
	partials, err := filepath.Glob(filepath.Join(server.DataPath, ".carbon-panel", "staged", "*", ".carbon-write-*.partial"))
	require.NoError(t, err)
	require.Empty(t, partials, "a failed stream must not leave a write temporary")
	rows, err := store.ListStagedContent(context.Background(), server.ID)
	require.NoError(t, err)
	require.Empty(t, rows, "a failed stream must not record a staged row")
}

// A payload larger than the injected staging cap is refused while the bytes are
// streaming, and the upload temp, session and staged area are all cleaned up.
func TestUploadedModStagingRefusesOversizePayload(t *testing.T) {
	ctx := context.Background()
	store, server, um := newContentStageFixture(t, "stage-oversize", storage.StatusRunning)

	payload := serverModJar(t, 8<<10)
	oldCap := maxStagedContentBytes
	maxStagedContentBytes = int64(len(payload) / 2)
	t.Cleanup(func() { maxStagedContentBytes = oldCap })

	session := uploadSession(t, um, "big.jar", payload)
	tempPath, _, err := um.GetTempPath(session)
	require.NoError(t, err)

	_, err = NewModService(store, nil, um, logger.New()).ImportUploadedMod(ctx, connect.NewRequest(&v1.ImportUploadedModRequest{
		ServerId:        server.ID,
		UploadSessionId: session,
		Stage:           true,
	}))
	require.Error(t, err, "a payload over the staging cap must be refused")

	require.NoFileExists(t, tempPath, "the upload temp must be removed")
	_, _, err = um.GetTempPath(session)
	require.Error(t, err, "the upload session must be cleaned up")
	requireNoStagedArtifacts(t, store, server)

	mods, err := filepath.Glob(filepath.Join(server.DataPath, "mods", "*"))
	require.NoError(t, err)
	require.Empty(t, mods, "a refused upload must not touch the live mods directory")
}

// A validation refusal still owns the upload temp and session.
func TestUploadedModStagingCleansUpOnValidationRefusal(t *testing.T) {
	ctx := context.Background()
	store, server, um := newContentStageFixture(t, "stage-refusal", storage.StatusRunning)

	session := uploadSession(t, um, "notes.txt", []byte("not a mod"))
	tempPath, _, err := um.GetTempPath(session)
	require.NoError(t, err)

	_, err = NewModService(store, nil, um, logger.New()).ImportUploadedMod(ctx, connect.NewRequest(&v1.ImportUploadedModRequest{
		ServerId:        server.ID,
		UploadSessionId: session,
		Stage:           true,
	}))
	require.Error(t, err)
	require.Equal(t, connect.CodeInvalidArgument, connect.CodeOf(err))

	require.NoFileExists(t, tempPath, "the upload temp must be removed on refusal")
	_, _, err = um.GetTempPath(session)
	require.Error(t, err, "the upload session must be cleaned up on refusal")
	requireNoStagedArtifacts(t, store, server)
}

func TestUploadedModStagingStreamsChunkedUpload(t *testing.T) {
	ctx := context.Background()
	store, server, um := newContentStageFixture(t, "stage-chunked", storage.StatusRunning)

	payload := serverModJar(t, 32<<10)
	session := uploadSessionChunked(t, um, "servermod.jar", payload, 1000)

	res, err := NewModService(store, nil, um, logger.New()).ImportUploadedMod(ctx, connect.NewRequest(&v1.ImportUploadedModRequest{
		ServerId:        server.ID,
		UploadSessionId: session,
		Stage:           true,
	}))
	require.NoError(t, err)
	require.True(t, res.Msg.GetStaged())

	staged := stagedFiles(t, server.DataPath)
	require.Len(t, staged, 1)
	got, err := os.ReadFile(staged[0])
	require.NoError(t, err)
	require.Equal(t, payload, got, "staged bytes must match the uploaded payload")

	info, err := os.Stat(staged[0])
	require.NoError(t, err)
	require.Equal(t, int64(len(payload)), info.Size())
}

func TestUploadedDatapackStagingStreamsChunkedUpload(t *testing.T) {
	ctx := context.Background()
	store, server, um := newContentStageFixture(t, "stage-datapack", storage.StatusRunning)

	payload := zipArchiveBytes(t, map[string]string{
		"pack.mcmeta":      `{"pack":{"pack_format":34}}`,
		"data/minecraft/x": strings.Repeat("B", 16<<10),
	})
	session := uploadSessionChunked(t, um, "my-pack.zip", payload, 997)

	res, err := NewDatapackService(store, &config.Config{}, um, logger.New()).UploadDatapack(ctx, connect.NewRequest(&v1.UploadDatapackRequest{
		ServerId:        server.ID,
		UploadSessionId: session,
		Stage:           true,
	}))
	require.NoError(t, err)
	require.True(t, res.Msg.GetStaged())
	require.Equal(t, int64(len(payload)), res.Msg.GetDatapack().GetSize())

	staged := stagedFiles(t, server.DataPath)
	require.Len(t, staged, 1)
	got, err := os.ReadFile(staged[0])
	require.NoError(t, err)
	require.Equal(t, payload, got, "staged bytes must match the uploaded payload")

	packs, err := filepath.Glob(filepath.Join(server.DataPath, "world", "datapacks", "*"))
	require.NoError(t, err)
	require.Empty(t, packs, "staging must not write the live world")
}

var errStagingAborted = errors.New("staging source aborted")

type abortingReader struct {
	remaining int
}

func (r *abortingReader) Read(p []byte) (int, error) {
	if r.remaining <= 0 {
		return 0, errStagingAborted
	}
	n := len(p)
	if n > r.remaining {
		n = r.remaining
	}
	for i := 0; i < n; i++ {
		p[i] = 'x'
	}
	r.remaining -= n
	return n, nil
}

type cancelingReader struct {
	reader *bytes.Reader
	cancel context.CancelFunc
	after  int
	sent   int
}

func (r *cancelingReader) Read(p []byte) (int, error) {
	n, err := r.reader.Read(p)
	r.sent += n
	if r.sent >= r.after && r.cancel != nil {
		r.cancel()
		r.cancel = nil
	}
	return n, err
}

// A source error after the staged write has started removes the partial staged
// file and never records a row.
func TestStageContentReaderErrorRemovesPartial(t *testing.T) {
	store, server, _ := newContentStageFixture(t, "stage-abort", storage.StatusRunning)

	_, err := stageContentReader(context.Background(), store, server, nil, storage.StagedKindMod, storage.StagedActionInstall, "mods/aborted.jar", "aborted.jar", &abortingReader{remaining: 128 << 10}, maxStagedContentBytes)
	require.ErrorIs(t, err, errStagingAborted)
	requireNoStagedArtifacts(t, store, server)
}

// Cancellation observed after bytes have been written also removes the partial
// staged file instead of leaving a truncated artifact.
func TestStageContentReaderCancellationRemovesPartial(t *testing.T) {
	store, server, _ := newContentStageFixture(t, "stage-cancel", storage.StatusRunning)

	ctx, cancel := context.WithCancel(context.Background())
	source := &cancelingReader{reader: bytes.NewReader(bytes.Repeat([]byte("c"), 512<<10)), cancel: cancel, after: 96 << 10}

	_, err := stageContentReader(ctx, store, server, nil, storage.StagedKindDatapack, storage.StagedActionInstall, "world/datapacks/partial.zip", "partial.zip", source, maxStagedContentBytes)
	require.ErrorIs(t, err, context.Canceled)
	requireNoStagedArtifacts(t, store, server)
}
