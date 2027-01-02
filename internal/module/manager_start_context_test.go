// SPDX-License-Identifier: MPL-2.0
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.

package module

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	storage "carbonmine.dev/panel/internal/db"
	"carbonmine.dev/panel/internal/platform/logger"
	"carbonmine.dev/panel/internal/proxy"
	"github.com/moby/moby/api/types/container"
	"gorm.io/gorm"
)

// Interrupt the caller inside the first matching query. The query must be
// able to leave on its own context, without waiting for a database reply.
func cancelModuleQuery[T any](t *testing.T, store *storage.Store) context.Context {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	if err := store.DB().Callback().Query().Before("gorm:query").Register("fixture:cancel_module_query", func(tx *gorm.DB) {
		if _, ok := tx.Statement.Dest.(*T); !ok {
			return
		}
		if ctx.Err() != nil {
			t.Error("lookup retried after interruption")
			return
		}
		cancel()
		select {
		case <-tx.Statement.Context.Done():
		case <-time.After(2 * time.Second):
			t.Error("lookup did not receive cancellation")
		}
	}); err != nil {
		t.Fatal(err)
	}
	return ctx
}

func TestDeleteModuleCancelsRemoteLookup(t *testing.T) {
	f := newStartSetupFixture(t)
	f.set(t, "node_id", "remote")
	ctx := cancelModuleQuery[storage.Node](t, f.store)
	if err := f.manager.DeleteModule(ctx, f.module.ID); !errors.Is(err, context.Canceled) {
		t.Fatalf("DeleteModule = %v, want cancellation during node resolution", err)
	}
	if row := f.row(t); row.NodeID != "remote" || row.ContainerID != startSetupContainer {
		t.Fatalf("interrupted deletion changed the recorded sidecar: %+v", row)
	}
}

func TestManagerStartContextCancellation(t *testing.T) {
	t.Run("builtin templates", func(t *testing.T) {
		f := newStartSetupFixture(t)
		requireInterruptedModuleStart(t, f.manager, cancelModuleQuery[storage.ModuleTemplate](t, f.store))
	})
	t.Run("remote node", func(t *testing.T) {
		f := newStartSetupFixture(t)
		f.set(t, "node_id", "remote")
		requireInterruptedModuleStart(t, f.manager, cancelModuleQuery[storage.Node](t, f.store))
	})
	t.Run("container status", func(t *testing.T) {
		f := newStartSetupFixture(t)
		other := *f.module
		other.ID, other.Name, other.ContainerID = "second", "second", "second-sidecar"
		if err := f.store.CreateModule(t.Context(), &other); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		var inspections atomic.Int32
		returned := make(chan struct{})
		defer close(returned)
		f.onRequest = func(path string) {
			if !strings.HasSuffix(path, "/json") || inspections.Add(1) != 1 {
				return
			}
			cancel()
			select {
			case <-returned:
			case <-time.After(2 * time.Second):
				t.Error("startup waited for a reply to the interrupted inspect")
			}
		}
		requireInterruptedModuleStart(t, f.manager, ctx)
		if got := inspections.Load(); got != 1 {
			t.Fatalf("container inspections = %d, want only the interrupted one", got)
		}
	})
	t.Run("route IP", func(t *testing.T) {
		f := newStartSetupFixture(t)
		f.daemon.setRunning(startSetupContainer, "/carbon-panel-module-setup", 19132)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		f.manager.proxyManager = proxy.NewManager(f.store, f.cfg, logger.New(), &mockDockerClient{
			inspectFunc: func(inspectCtx context.Context, id string) (container.InspectResponse, error) {
				cancel()
				if id != startSetupContainer || !errors.Is(inspectCtx.Err(), context.Canceled) {
					t.Errorf("route inspect %q: %v, want startup cancellation", id, inspectCtx.Err())
				}
				return container.InspectResponse{}, inspectCtx.Err()
			},
		})
		t.Cleanup(func() { _ = f.manager.proxyManager.Stop() })
		requireInterruptedModuleStart(t, f.manager, ctx)
	})
}

func requireInterruptedModuleStart(t *testing.T, m *Manager, ctx context.Context) {
	t.Helper()
	if err := m.StartContext(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("StartContext = %v, want cancellation", err)
	}
	if m.IsRunning() || len(m.proxyManager.GetRoutes()) != 0 {
		t.Fatal("interrupted startup published a running manager or a route")
	}
}
