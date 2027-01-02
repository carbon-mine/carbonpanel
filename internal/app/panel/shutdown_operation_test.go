// SPDX-License-Identifier: MPL-2.0
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.

package panel

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	storage "carbonmine.dev/panel/internal/db"
	"carbonmine.dev/panel/internal/docker"
	"carbonmine.dev/panel/internal/operation"
	"gorm.io/gorm"
)

func TestStopManagedContainerRefusesLockedOrUnreadableJournal(t *testing.T) {
	unreadable := errors.New("journal read failed")
	for _, tc := range []struct {
		name string
		want error
	}{
		{"interrupted restore", storage.ErrServerOperationActive},
		{"read failure", unreadable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			boot, _ := runtimeFixture(t, nil)
			ctx := t.Context()
			server := &storage.Server{ID: "world", NodeID: "remote", ContainerID: "managed", Status: storage.StatusStarting}
			if err := boot.store.CreateServer(ctx, server); err != nil {
				t.Fatal(err)
			}
			pool := docker.NewClientPool(boot.store, nil, boot.log)
			defer func() { _ = pool.Close() }()
			pool.RegisterClient(server.NodeID, shutdownDocker(t, func(w http.ResponseWriter, r *http.Request) {
				t.Errorf("unexpected Docker request: %s %s", r.Method, r.URL.Path)
				http.NotFound(w, r)
			}))
			if tc.want == unreadable {
				if err := boot.store.DB().Callback().Query().Before("gorm:query").Register("test:journal_read", func(tx *gorm.DB) {
					if tx.Statement.Table == "server_operations" {
						_ = tx.AddError(unreadable)
					}
				}); err != nil {
					t.Fatal(err)
				}
			} else {
				op, _, err := boot.store.BeginServerOperation(ctx, server.ID, server.NodeID, server.ContainerID, "restore-key", "restore", operation.Digest("restore", server))
				if err != nil {
					t.Fatal(err)
				}
				if err := boot.store.NoteActiveServerOperation(ctx, op.ID, storage.RestoreInterruptedNote); err != nil {
					t.Fatal(err)
				}
			}

			err := stopManagedContainer(ctx, boot.log, boot.store, pool, server)
			if !errors.Is(err, tc.want) || pool.Stats().TotalRequests != 0 || docker.ServerTransitionInFlight(server.ID) {
				t.Fatalf("shutdown error = %v, want %v before Docker lookup and no leaked transition; pool = %+v", err, tc.want, pool.Stats())
			}
			if tc.want == storage.ErrServerOperationActive {
				ops, err := boot.store.ListServerOperations(ctx)
				if err != nil || len(ops) != 1 || !ops[0].IsInterruptedRestore() {
					t.Fatalf("interrupted restore not retained: %+v, %v", ops, err)
				}
			}
		})
	}
}

func TestStopManagedContainerJournalsStop(t *testing.T) {
	for _, tc := range []string{"stop", "world-bind during inspection"} {
		t.Run(tc, func(t *testing.T) {
			boot, _ := runtimeFixture(t, nil)
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			server := &storage.Server{ID: "world", ContainerID: "managed", Status: storage.StatusRunning}
			if err := boot.store.CreateServer(ctx, server); err != nil {
				t.Fatal(err)
			}
			var stopped atomic.Bool
			cli := shutdownDocker(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/containers/managed/json") {
					if tc == "world-bind during inspection" {
						_, _, err := boot.store.BeginServerOperation(ctx, server.ID, server.NodeID, server.ContainerID, "bind-key", "world-bind", operation.Digest("world-bind", server))
						if err != nil {
							t.Errorf("claim world-bind: %v", err)
						}
					}
					_, _ = io.WriteString(w, `{"Id":"managed","Config":{"Labels":{"carbon-panel.managed":"true","carbon-panel.server.id":"world","carbon-panel.installation":"ours"}},"State":{"Running":true,"Status":"running"}}`)
					return
				}
				ops, err := boot.store.ListActiveServerOperations(ctx)
				if err != nil || len(ops) != 1 || ops[0].Kind != "stop" || ops[0].Phase != storage.ServerOperationExecuting ||
					ops[0].ServerID != server.ID || ops[0].NodeID != server.NodeID || ops[0].ContainerID != server.ContainerID {
					t.Errorf("%s without executing stop: %+v, %v", r.URL.Path, ops, err)
				}
				switch {
				case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/containers/managed/exec"):
					http.Error(w, "RCON disabled", http.StatusConflict)
				case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/containers/managed/stop") && stopped.CompareAndSwap(false, true):
					w.WriteHeader(http.StatusNoContent)
				default:
					t.Errorf("unexpected Docker request: %s %s", r.Method, r.URL.Path)
					http.NotFound(w, r)
				}
			})
			pool := docker.NewClientPool(boot.store, cli, boot.log)
			defer func() { _ = pool.Close() }()
			stopErr := stopManagedContainer(ctx, boot.log, boot.store, pool, server)
			ops, err := boot.store.ListServerOperations(ctx)
			if err != nil || len(ops) != 1 {
				t.Fatalf("journal after shutdown = %+v, %v", ops, err)
			}
			if tc == "world-bind during inspection" {
				if !errors.Is(stopErr, operation.ErrInProgress) || stopped.Load() || ops[0].Kind != "world-bind" || ops[0].ActiveServer == nil {
					t.Fatalf("lost competing claim: stopped=%t, operation=%+v, err=%v", stopped.Load(), ops[0], stopErr)
				}
			} else if stopErr != nil || !stopped.Load() || ops[0].Phase != storage.ServerOperationComplete || ops[0].ActiveServer != nil {
				t.Fatalf("stop not finalized: stopped=%t, operation=%+v, err=%v", stopped.Load(), ops[0], stopErr)
			}
		})
	}
}
