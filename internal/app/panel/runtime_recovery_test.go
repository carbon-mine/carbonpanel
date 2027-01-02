// SPDX-License-Identifier: MPL-2.0
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.

package panel

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"carbonmine.dev/panel/internal/db"
	"carbonmine.dev/panel/internal/serverruntime"
	"gorm.io/gorm"
)

func TestBuildRuntimeRefusesClosedStore(t *testing.T) {
	boot, life := runtimeFixture(t, nil)
	if err := boot.store.Close(); err != nil {
		t.Fatal(err)
	}
	rt, err := buildRuntime(t.Context(), life, boot, serverruntime.NewAdmissionCoordinator())
	if rt != nil || err == nil || !strings.Contains(err.Error(), "list interrupted server operations") {
		t.Fatalf("closed store: runtime returned=%t, err=%v", rt != nil, err)
	}
	if !boot.poolOwnsClient {
		t.Fatal("startup failed without transferring Docker cleanup to the pool")
	}
	life.close()
}

func TestBuildRuntimeRecoveryScans(t *testing.T) {
	// The active journal is read separately for generic recovery, adoption,
	// staged discards and save-on. Fail just one scan, not the database.
	for _, scan := range []struct {
		name, table string
		occurrence  int
	}{
		{"operations", "server_operations", 1},
		{"servers", "servers", 1},
		{"modules", "modules", 1},
		{"staged publications", "server_operations", 2},
		{"discards", "server_operations", 3},
		{"discarded bytes", "staged_content_changes", 1},
		{"backups", "server_operations", 4},
	} {
		for _, failure := range []struct {
			name  string
			cause error
		}{
			{"read error", errors.New("interrupted scan")},
			{"cancel after empty scan", context.Canceled},
		} {
			t.Run(scan.name+"/"+failure.name, func(t *testing.T) {
				boot, life := runtimeFixture(t, nil)
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				want := failure.cause
				if want != context.Canceled && scan.table == "server_operations" {
					// A populated result with a terminal error is not a complete scan.
					if _, _, err := boot.store.BeginServerOperation(ctx, "world", "", "", "key", "apply-batch", "digest"); err != nil {
						t.Fatal(err)
					}
				}
				var reads int
				if err := boot.store.DB().Callback().Query().After("gorm:query").Register("test:runtime_scan", func(tx *gorm.DB) {
					if reads == scan.occurrence {
						t.Errorf("queried %s after failed %s scan", tx.Statement.Table, scan.name)
						return
					}
					if tx.Statement.Table != scan.table {
						return
					}
					reads++
					if reads != scan.occurrence {
						return
					}
					if tx.Error != nil {
						t.Fatalf("scan before injection: %v", tx.Error)
					}
					if want == context.Canceled {
						if tx.RowsAffected != 0 {
							t.Fatalf("expected empty scan, got %d rows", tx.RowsAffected)
						}
						cancel()
						return
					}
					if scan.table == "server_operations" && tx.RowsAffected != 1 {
						t.Fatalf("expected one retained lock, got %d", tx.RowsAffected)
					}
					_ = tx.AddError(want)
				}); err != nil {
					t.Fatal(err)
				}
				rt, err := buildRuntime(ctx, life, boot, serverruntime.NewAdmissionCoordinator())
				if reads != scan.occurrence || rt != nil || !errors.Is(err, want) {
					t.Fatalf("reads=%d, runtime returned=%t, err=%v, want %v", reads, rt != nil, err, want)
				}
			})
		}
	}
}

func TestBuildRuntimeOfflineDockerKeepsReview(t *testing.T) {
	boot, life := runtimeFixture(t, nil)
	if err := boot.dockerClient.Close(); err != nil {
		t.Fatal(err)
	}
	var network, observation, inventory atomic.Bool
	boot.dockerClient = shutdownDocker(t, func(w http.ResponseWriter, r *http.Request) {
		filters := r.URL.Query().Get("filters")
		switch {
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/networks"):
			network.Store(true)
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/containers/json") && strings.Contains(filters, "carbon-panel.server.id=world"):
			observation.Store(true)
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/containers/json") && strings.Contains(filters, "carbon-panel.managed=true"):
			inventory.Store(true)
		default:
			t.Errorf("unexpected Docker request: %s %s", r.Method, r.URL.Path)
		}
		http.Error(w, "offline", http.StatusServiceUnavailable)
	})
	ctx := t.Context()
	if err := boot.store.CreateServer(ctx, &db.Server{ID: "world", ContainerID: "managed"}); err != nil {
		t.Fatal(err)
	}
	op, _, err := boot.store.BeginServerOperation(ctx, "world", "", "managed", "key", "start", "digest")
	if err != nil {
		t.Fatal(err)
	}
	rt, err := buildRuntime(ctx, life, boot, serverruntime.NewAdmissionCoordinator())
	if err != nil {
		t.Fatal(err)
	}
	if !network.Load() || !observation.Load() || !inventory.Load() {
		t.Fatal("expected network setup, operation observation and reconciliation")
	}
	if len(rt.reviewIDs) != 1 || rt.reviewIDs[0] != op.ID || !errors.Is(boot.store.AssertNoServerOperation(ctx, "world"), db.ErrServerOperationActive) {
		t.Fatalf("offline operation lost review or lock: %v", rt.reviewIDs)
	}
}
