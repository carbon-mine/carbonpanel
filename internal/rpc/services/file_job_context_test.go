// SPDX-License-Identifier: MPL-2.0
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.

package services

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	v1 "carbonmine.dev/panel/gen/go/carbonpanel/v1"
	storage "carbonmine.dev/panel/internal/db"
	"carbonmine.dev/panel/internal/module"
	"carbonmine.dev/panel/internal/nodestorage"
	"carbonmine.dev/panel/internal/platform/logger"
	"carbonmine.dev/panel/internal/storageworker"
	"connectrpc.com/connect"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

func TestFileServiceStopWaitsForWriteRelease(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		svc := NewFileService(nil, nil, nil, nil, nil)
		// Module gate channels must not be reused across synctest bubbles.
		release, err := svc.beginServerDataWrite(uuid.NewString())
		require.NoError(t, err)
		svc.BeginShutdown()
		require.NoError(t, svc.jobCtx.Err(), "HTTP drain canceled an admitted write")
		stopped := false
		go func() {
			svc.Stop()
			stopped = true
		}()
		synctest.Wait()
		require.ErrorIs(t, svc.jobCtx.Err(), context.Canceled)
		require.False(t, stopped, "Stop returned before write cleanup")
		release()
		synctest.Wait()
		require.True(t, stopped)
	})
}

func TestFileServiceCancelJobsDoesNotWaitForWrites(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		svc := NewFileService(nil, nil, nil, nil, nil)
		defer svc.Stop()
		release, err := svc.beginServerDataWrite(uuid.NewString())
		require.NoError(t, err)
		defer release()
		svc.BeginShutdown()
		returned := false
		go func() {
			svc.CancelJobs()
			svc.CancelJobs()
			returned = true
		}()
		synctest.Wait()
		require.True(t, returned, "CancelJobs waited for the admitted write")
		require.ErrorIs(t, svc.jobCtx.Err(), context.Canceled)
	})
}

func TestFileServiceCancelJobsInterruptsSynchronousOpen(t *testing.T) {
	t.Setenv("DISCO_ALLOW_LOOPBACK_TEST", "1")
	for _, tc := range []struct {
		name string
		call func(context.Context, *FileService, string) error
	}{
		{"UpdateFile", func(ctx context.Context, svc *FileService, id string) error {
			_, err := svc.UpdateFile(ctx, connect.NewRequest(&v1.UpdateFileRequest{ServerId: id, Path: "server.properties", Content: []byte("replacement")}))
			return err
		}},
		{"ExtractArchive", func(ctx context.Context, svc *FileService, id string) error {
			_, err := svc.ExtractArchive(ctx, connect.NewRequest(&v1.ExtractArchiveRequest{ServerId: id, Path: "archive.zip"}))
			return err
		}},
		{"DownloadRemoteArchive", func(ctx context.Context, svc *FileService, id string) error {
			_, err := svc.DownloadRemoteArchive(ctx, connect.NewRequest(&v1.DownloadRemoteArchiveRequest{ServerId: id, Url: "http://127.0.0.1:1/archive.zip"}))
			return err
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, server, svc, _, _, phantomRoot, cleanup := transportOnlyFixture(t)
			defer cleanup()
			started := make(chan struct{})
			svc.SetStorageResolver(nodestorage.NewResolver(&cancelledFileTransport{started: started}))
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			done := make(chan error, 1)
			go func() { done <- tc.call(ctx, svc, server.ID) }()
			select {
			case <-started:
			case err := <-done:
				t.Fatalf("RPC returned before transport open: %v", err)
			case <-time.After(5 * time.Second):
				t.Fatal("transport open did not start")
			}
			svc.BeginShutdown()
			require.NoError(t, svc.jobCtx.Err(), "graceful drain canceled the open")
			svc.CancelJobs()
			select {
			case err := <-done:
				require.ErrorIs(t, err, context.Canceled)
				require.Equal(t, connect.CodeCanceled, connect.CodeOf(err))
			case <-time.After(5 * time.Second):
				t.Fatal("RPC did not return before Stop")
			}
			fence, err := module.TryBeginServerModuleArchive(server.ID)
			require.NoError(t, err, "canceled RPC left the write lease held")
			fence.Release()
			assertNoControllerLocalTree(t, phantomRoot, server.DataPath)
		})
	}
}

// Pause a real staged write before the first byte. The previous version of
// the file must survive shutdown, and a client disconnect must not abort it.
type pausedArchiveWrite struct {
	nodestorage.Accessor
	entered chan context.Context
	unblock chan struct{}
}

func (a *pausedArchiveWrite) Open(context.Context, nodestorage.NodeInfo, string) (nodestorage.Accessor, error) {
	return a, nil
}

func (a *pausedArchiveWrite) BeginWrite(ctx context.Context, path string, limit int64) (storageworker.AtomicWriter, error) {
	writer, err := a.Accessor.BeginWrite(ctx, path, limit)
	if err != nil {
		return nil, err
	}
	a.entered <- ctx
	select {
	case <-ctx.Done():
	case <-a.unblock:
	}
	return writer, nil
}

func TestFileServiceOwnsDetachedJobContext(t *testing.T) {
	t.Setenv("DISCO_ALLOW_LOOPBACK_TEST", "1")
	_, server, svc, _, root, _, cleanup := transportOnlyFixture(t)
	defer cleanup()
	local, err := nodestorage.NewLocal(root)
	require.NoError(t, err)
	write := &pausedArchiveWrite{Accessor: local, entered: make(chan context.Context, 1), unblock: make(chan struct{})}
	defer close(write.unblock)
	svc.SetStorageResolver(nodestorage.NewResolver(write))
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/archive.zip" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte("replacement"))
	}))
	defer remote.Close()
	target := filepath.Join(root, "archive.zip")
	require.NoError(t, os.WriteFile(target, []byte("original"), 0o600))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	resp, err := svc.DownloadRemoteArchive(ctx, connect.NewRequest(&v1.DownloadRemoteArchiveRequest{
		ServerId: server.ID, Url: remote.URL + "/archive.zip",
	}))
	require.NoError(t, err)
	cancel()
	select {
	case writeCtx := <-write.entered:
		svc.BeginShutdown()
		require.NoError(t, writeCtx.Err(), "write canceled before drain")
	case <-time.After(5 * time.Second):
		t.Fatal("detached download did not reach staging after RPC cancellation")
	}
	stopped := make(chan struct{})
	go func() {
		svc.Stop()
		close(stopped)
	}()
	select {
	case <-stopped:
	case <-time.After(5 * time.Second):
		t.Fatal("Stop did not cancel and join the detached download")
	}
	op, ok := svc.remoteDownloads.Load(resp.Msg.TaskId)
	require.True(t, ok)
	status, _ := op.(*remoteDownloadOp).snapshot()
	require.Equal(t, "failed", status)
	body, err := os.ReadFile(target)
	require.NoError(t, err)
	require.Equal(t, "original", string(body))
	fence, err := module.TryBeginServerModuleArchive(server.ID)
	require.NoError(t, err, "Stop left the detached write lease held")
	fence.Release()
}

func TestFileServiceRefusesWorkOutsideRunningLifetime(t *testing.T) {
	t.Setenv("DISCO_ALLOW_LOOPBACK_TEST", "1")
	store, remote, running, transport, workerRoot, _, cleanup := transportOnlyFixture(t)
	defer cleanup()
	ctx := streamCtx("file-owner")
	local := &storage.Server{ID: "file-cold", Name: "Local", NodeID: "local", DataPath: t.TempDir()}
	require.NoError(t, store.CreateServer(ctx, local))
	svc := NewUnstartedFileService(store, nil, nil, nil, logger.New())
	defer svc.Stop()
	svc.SetStorageResolver(running.storageResolver)
	refuse := func() {
		t.Helper()
		for _, server := range []*storage.Server{local, remote} {
			_, err := svc.ExtractArchive(ctx, connect.NewRequest(&v1.ExtractArchiveRequest{ServerId: server.ID, Path: "archive.zip"}))
			require.Equal(t, connect.CodeUnavailable, connect.CodeOf(err))
			_, err = svc.DownloadRemoteArchive(ctx, connect.NewRequest(&v1.DownloadRemoteArchiveRequest{
				ServerId: server.ID, Url: "http://127.0.0.1:1/archive.zip", DestinationPath: "new",
			}))
			require.Equal(t, connect.CodeUnavailable, connect.CodeOf(err))
			_, err = svc.CreateFolder(ctx, connect.NewRequest(&v1.CreateFolderRequest{ServerId: server.ID, Path: "new"}))
			require.Equal(t, connect.CodeUnavailable, connect.CodeOf(err))
			_, err = svc.OpenStream(ctx, connect.NewRequest(&v1.OpenStreamRequest{ServerId: server.ID, Path: "server.properties"}))
			require.Equal(t, connect.CodeUnavailable, connect.CodeOf(err))
		}
		require.NoDirExists(t, filepath.Join(local.DataPath, "new"))
		require.NoDirExists(t, filepath.Join(workerRoot, "new"))
	}
	refuse()
	require.Zero(t, transport.opened)
	svc.Start()
	opened, err := svc.OpenStream(ctx, connect.NewRequest(&v1.OpenStreamRequest{ServerId: remote.ID, Path: "server.properties"}))
	require.NoError(t, err)
	state := svc.streamState()
	state.mu.Lock()
	sessionCtx := state.sessions[opened.Msg.SessionId].ctx
	state.mu.Unlock()
	svc.BeginShutdown()
	require.ErrorIs(t, sessionCtx.Err(), context.Canceled)
	refuse()
	svc.Stop()
	svc.Start()
	refuse()
	require.Equal(t, 1, transport.opened)
}
