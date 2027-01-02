// SPDX-License-Identifier: MPL-2.0
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.

package services

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	v1 "carbonmine.dev/panel/gen/go/carbonpanel/v1"
	"carbonmine.dev/panel/internal/nodestorage"
	"carbonmine.dev/panel/internal/storageworker"
	"connectrpc.com/connect"
)

type stopOnOpenTransport struct {
	nodestorage.Accessor
	stop   func()
	handle countingHandle
	closes int
}

func (tr *stopOnOpenTransport) Open(context.Context, nodestorage.NodeInfo, string) (nodestorage.Accessor, error) {
	return tr, nil
}

func (tr *stopOnOpenTransport) OpenRead(ctx context.Context, path string) (storageworker.ReadHandle, error) {
	handle, err := tr.Accessor.OpenRead(ctx, path)
	if err != nil {
		return nil, err
	}
	tr.handle.real = handle
	tr.stop()
	return &tr.handle, nil
}

func (tr *stopOnOpenTransport) Close() error {
	tr.closes++
	return tr.Accessor.Close()
}

func TestControllerStreamOpenAcrossStop(t *testing.T) {
	for _, source := range []string{"node", "staged"} {
		t.Run(source, func(t *testing.T) {
			_, srv, svc, _, workerRoot, _, cleanup := transportOnlyFixture(t)
			defer cleanup()
			defer svc.StopStreams() // reclaim any session leaked by a regression
			const owner = "u-stop"
			state := svc.streamState()
			// Finish the shutdown sweep after acquiring the handle but before
			// returning it to the opener. The request itself is still live.
			stop := func() {
				svc.Stop()
				select {
				case <-svc.reaperDone:
				case <-time.After(5 * time.Second):
					t.Fatal("stream reaper did not stop")
				}
				state.mu.Lock()
				defer state.mu.Unlock()
				if state.opening != 1 || state.openingByOwner[owner] != 1 || len(state.sessions) != 0 {
					t.Error("expected one reserved, unpublished open at shutdown")
				}
			}

			var resp *connect.Response[v1.OpenStreamResponse]
			var err error
			if source == "node" {
				local, openErr := nodestorage.NewLocal(workerRoot)
				if openErr != nil {
					t.Fatal(openErr)
				}
				tr := &stopOnOpenTransport{Accessor: local, stop: stop}
				svc.SetStorageResolver(nodestorage.NewResolver(tr))
				resp, err = svc.OpenStream(streamCtx(owner), connect.NewRequest(&v1.OpenStreamRequest{
					ServerId: srv.ID, Path: "server.properties", TotalSize: int64(len("from-worker")),
				}))
				if tr.handle.closed.Load() != 1 || tr.closes != 1 {
					t.Errorf("node closes: handle=%d accessor=%d, want one each", tr.handle.closed.Load(), tr.closes)
				}
			} else {
				root := svc.downloadManager.TempDir()
				seedStreamFile(t, root, "owned.bin", 128)
				path := filepath.Join(root, "owned.bin")
				dl := svc.downloadManager.InitSessionFor(path, "owned.bin", 128, true, srv.ID, owner)
				var file *os.File
				resp, err = svc.openStagedDownloadStream(owner, srv, dl.ID, dl.TotalSize, func(name string) (*os.File, error) {
					f, openErr := os.Open(name)
					if openErr != nil {
						t.Fatal(openErr)
					}
					file = f
					stop()
					return f, nil
				})
				if file == nil {
					t.Fatalf("staged open not reached: %v", err)
				}
				if _, readErr := file.Read(make([]byte, 1)); !errors.Is(readErr, os.ErrClosed) {
					t.Errorf("staged handle Read = %v, want closed", readErr)
				}
				if _, statErr := os.Stat(path); statErr != nil {
					t.Errorf("backing file should remain owned by download manager: %v", statErr)
				}
			}
			if resp != nil || connect.CodeOf(err) != connect.CodeCanceled || !errors.Is(err, context.Canceled) {
				t.Errorf("late open = %v, %v; want no response and cancellation", resp, err)
			}
			state.mu.Lock()
			defer state.mu.Unlock()
			if state.opening != 0 || len(state.openingByOwner) != 0 || len(state.sessions) != 0 {
				t.Errorf("late open leaked: opening=%d byOwner=%v sessions=%d", state.opening, state.openingByOwner, len(state.sessions))
			}
		})
	}
}
