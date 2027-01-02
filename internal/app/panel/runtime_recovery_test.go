// SPDX-License-Identifier: MPL-2.0
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.

package panel

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"carbonmine.dev/panel/internal/db"
	"carbonmine.dev/panel/internal/docker"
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
	// save-on and staged discards. Fail just one scan, not the database.
	for _, scan := range []struct {
		name, table string
		occurrence  int
	}{
		{"operations", "server_operations", 1},
		{"servers", "servers", 1},
		{"modules", "modules", 1},
		{"staged publications", "server_operations", 2},
		{"backups", "server_operations", 3},
		{"discards", "server_operations", 4},
		{"discarded bytes", "staged_content_changes", 1},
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

func TestBuildRuntimeInterruptedBackupBeforeStaging(t *testing.T) {
	for _, tc := range []struct {
		name, table string
		occurrence  int
		exitCode    int
		wantExecs   int32
	}{
		{"discard journal fails", "server_operations", 4, 0, 1},
		{"discarded bytes fail", "staged_content_changes", 1, 0, 1},
		{"save-on fails", "staged_content_changes", 1, 1, 1},
		{"adoption blocked", "modules", 1, 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			boot, life := runtimeFixture(t, nil)
			if err := boot.dockerClient.Close(); err != nil {
				t.Fatal(err)
			}
			var execs atomic.Int32
			host := shutdownDockerHost(t, backupDocker(t, &execs, tc.exitCode))
			client, err := docker.NewClient(host, boot.log, docker.ClientConfig{InstallationID: "ours", NetworkName: "carbon-panel-network"})
			if err != nil {
				t.Fatal(err)
			}
			boot.dockerClient = client
			// The sender uses the stored ID, which adoption must repair first.
			server := &db.Server{ID: "world", ContainerID: "stale", Status: db.StatusRunning}
			if err := boot.store.CreateServer(ctx, server); err != nil {
				t.Fatal(err)
			}
			if _, err := boot.store.ChangeServerConfig(ctx, server.ID, func(cfg *db.ServerConfig) error {
				cfg.EnableRCON = new(false) // use the loopback Docker exec path
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			op, _, err := boot.store.BeginServerOperation(ctx, server.ID, "", server.ContainerID, "key", "backup", "digest")
			if err != nil {
				t.Fatal(err)
			}
			if err := boot.store.AdvanceServerOperation(ctx, op.ID, op.Phase, db.ServerOperationExecuting, ""); err != nil {
				t.Fatal(err)
			}
			fault := errors.New("scan failed")
			var reads int
			if err := boot.store.DB().Callback().Query().After("gorm:query").Register("test:backup_scan", func(tx *gorm.DB) {
				if tx.Statement.Table != tc.table {
					return
				}
				reads++
				if reads == tc.occurrence {
					if got := execs.Load(); got != tc.wantExecs {
						t.Errorf("save-on executions before %s failure = %d, want %d", tc.table, got, tc.wantExecs)
					}
					_ = tx.AddError(fault)
				}
			}); err != nil {
				t.Fatal(err)
			}
			rt, err := buildRuntime(ctx, life, boot, serverruntime.NewAdmissionCoordinator())
			if rt != nil || !errors.Is(err, fault) || execs.Load() != tc.wantExecs {
				t.Fatalf("runtime returned=%t, err=%v, save-on executions=%d", rt != nil, err, execs.Load())
			}
			row, err := boot.store.GetServerOperation(ctx, op.ID)
			if err != nil {
				t.Fatal(err)
			}
			if tc.wantExecs == 1 && tc.exitCode == 0 {
				if row.ActiveServer != nil || row.Phase != db.ServerOperationRecovered {
					t.Fatalf("successful save-on did not settle backup: %s", row.Phase)
				}
			} else if row.ActiveServer == nil || row.Phase != db.ServerOperationExecuting || !strings.Contains(row.LastError, "save-on") {
				t.Fatalf("missing retained backup lock or next action: %s, %s", row.Phase, row.LastError)
			}
		})
	}
}

func backupDocker(t *testing.T, execs *atomic.Int32, exitCode int) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		path := r.URL.Path
		filters := r.URL.Query().Get("filters")
		switch {
		case r.Method == http.MethodGet && strings.HasSuffix(path, "/networks"):
			_, _ = io.WriteString(w, `[{"Name":"carbon-panel-network"}]`)
		case r.Method == http.MethodGet && strings.HasSuffix(path, "/containers/json") &&
			(strings.Contains(filters, "carbon-panel.server.id=world") || strings.Contains(filters, "carbon-panel.managed=true")):
			_, _ = io.WriteString(w, `[{"Id":"live","State":"running","Labels":{"carbon-panel.server.id":"world","carbon-panel.installation":"ours","carbon-panel.managed":"true"}}]`)
		case r.Method == http.MethodGet && strings.HasSuffix(path, "/containers/live/json"):
			_, _ = io.WriteString(w, `{"Id":"live","State":{"Running":true,"Status":"running"}}`)
		case r.Method == http.MethodPost && strings.HasSuffix(path, "/containers/live/exec"):
			var request struct{ Cmd []string }
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil || !slices.Equal(request.Cmd, []string{"rcon-cli", "save-on"}) {
				t.Errorf("unexpected exec: %q, %v", request.Cmd, err)
				http.Error(w, "invalid command", http.StatusBadRequest)
				return
			}
			_, _ = io.WriteString(w, `{"Id":"resume"}`)
		case r.Method == http.MethodPost && strings.HasSuffix(path, "/exec/resume/start"):
			_, _ = io.Copy(io.Discard, r.Body)
			conn, buf, err := w.(http.Hijacker).Hijack()
			if err != nil {
				t.Errorf("attach exec: %v", err)
				return
			}
			defer func() { _ = conn.Close() }()
			execs.Add(1)
			_, _ = buf.WriteString("HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: tcp\r\n\r\n")
			_ = buf.Flush()
		case r.Method == http.MethodGet && strings.HasSuffix(path, "/exec/resume/json"):
			_, _ = fmt.Fprintf(w, `{"ID":"resume","Running":false,"ExitCode":%d}`, exitCode)
		default:
			t.Errorf("unexpected Docker request: %s %s", r.Method, path)
			http.NotFound(w, r)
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
