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
	for _, tc := range []string{"stop", "world-bind during inspection", "scan expires before dispatch"} {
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
					ops[0].LastError != operation.UncertainOutcomeMarker ||
					ops[0].ServerID != server.ID || ops[0].NodeID != server.NodeID || ops[0].ContainerID != server.ContainerID {
					t.Errorf("%s without executing stop: %+v, %v", r.URL.Path, ops, err)
				}
				switch {
				case tc == "stop" && r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/containers/managed/exec"):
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
			scan, expire := context.WithCancel(ctx)
			defer expire()
			if tc == "scan expires before dispatch" {
				// Cancel after the journal has committed executing but before
				// the callback can issue even the RCON command.
				if err := boot.store.DB().Callback().Update().After("gorm:commit_or_rollback_transaction").Register("test:expire_scan", func(tx *gorm.DB) {
					fields, ok := tx.Statement.Dest.(map[string]any)
					if ok && fields["phase"] == storage.ServerOperationExecuting {
						expire()
					}
				}); err != nil {
					t.Fatal(err)
				}
			}
			stopErr := stopManagedContainer(scan, boot.log, boot.store, pool, server)
			ops, err := boot.store.ListServerOperations(ctx)
			if err != nil || len(ops) != 1 {
				t.Fatalf("journal after shutdown = %+v, %v", ops, err)
			}
			if tc == "world-bind during inspection" {
				if !errors.Is(stopErr, operation.ErrInProgress) || stopped.Load() || ops[0].Kind != "world-bind" || ops[0].ActiveServer == nil {
					t.Fatalf("lost competing claim: stopped=%t, operation=%+v, err=%v", stopped.Load(), ops[0], stopErr)
				}
			} else if tc == "scan expires before dispatch" {
				if !errors.Is(stopErr, context.Canceled) || stopped.Load() || ops[0].Phase != storage.ServerOperationFailed || ops[0].ActiveServer != nil {
					t.Fatalf("undispatched stop: stopped=%t, operation=%+v, err=%v", stopped.Load(), ops[0], stopErr)
				}
			} else if stopErr != nil || !stopped.Load() || ops[0].Phase != storage.ServerOperationComplete || ops[0].ActiveServer != nil {
				t.Fatalf("stop not finalized: stopped=%t, operation=%+v, err=%v", stopped.Load(), ops[0], stopErr)
			}
		})
	}
}

func TestStopManagedContainerSaveWindowAndRecovery(t *testing.T) {
	const active = `{"Id":"managed","Config":{"Labels":{"carbon-panel.managed":"true","carbon-panel.server.id":"world","carbon-panel.installation":"ours"}},"State":{"Running":true,"Status":"running"}}`
	for _, tc := range []struct {
		name        string
		cancelScan  bool
		inspection  string
		wantUnknown bool
	}{
		{name: "scan expires during game stop", cancelScan: true},
		{name: "reply lost and inspection unavailable", wantUnknown: true},
		{name: "reply lost while still saving", inspection: active, wantUnknown: true},
		{name: "reply lost and wrong container exited", inspection: `{"Id":"other","State":{"Status":"exited"}}`, wantUnknown: true},
		{name: "contradictory Paused", inspection: `{"Id":"managed","State":{"Status":"exited","Paused":true}}`, wantUnknown: true},
		{name: "contradictory Restarting", inspection: `{"Id":"managed","State":{"Status":"exited","Restarting":true}}`, wantUnknown: true},
		{name: "contradictory Dead", inspection: `{"Id":"managed","State":{"Status":"exited","Dead":true}}`, wantUnknown: true},
		{name: "reply lost but exit confirmed", inspection: `{"Id":"managed","State":{"Status":"exited"}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			boot, _ := runtimeFixture(t, nil)
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			scan, expire := context.WithCancel(ctx)
			defer expire()
			var dispatched, inspected atomic.Bool
			// Recovery first loses contact, then sees a save still in progress and
			// an unrelated exit. Only a confirmed exit of the recorded ID is final.
			var recovery atomic.Int32
			remote := shutdownDockerHost(t, func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/containers/managed/json"):
					if phase := recovery.Load(); phase != 0 {
						switch phase {
						case 1:
							http.Error(w, "unavailable", http.StatusServiceUnavailable)
						case 2:
							_, _ = io.WriteString(w, active)
						case 3:
							_, _ = io.WriteString(w, `{"Id":"other","State":{"Status":"exited"}}`)
						case 4:
							_, _ = io.WriteString(w, `{"Id":"managed","State":{"Status":"exited"}}`)
						}
					} else if !dispatched.Load() {
						_, _ = io.WriteString(w, active)
					} else if inspected.Swap(true) {
						t.Error("repeated final inspection")
						http.Error(w, "unavailable", http.StatusServiceUnavailable)
					} else if tc.inspection == "" {
						http.Error(w, "unavailable", http.StatusServiceUnavailable)
					} else {
						_, _ = io.WriteString(w, tc.inspection)
					}
				case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/containers/managed/exec"):
					if tc.cancelScan {
						expire()
					}
					http.Error(w, "RCON disabled", http.StatusConflict)
				case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/containers/managed/stop") && dispatched.CompareAndSwap(false, true):
					if r.URL.Query().Get("t") != "60" {
						t.Errorf("wrong Docker save window: %s", r.URL.RawQuery)
					}
					if !tc.cancelScan {
						if tc.inspection == "" {
							expire() // The uncertainty note must survive scan expiry.
						}
						panic(http.ErrAbortHandler) // Docker accepted the stop; lose the reply.
					}
					w.WriteHeader(http.StatusNoContent)
				case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/containers/json"):
					if recovery.Load() == 1 {
						http.Error(w, "unavailable", http.StatusServiceUnavailable)
						return
					}
					_, _ = io.WriteString(w, `[{"Id":"managed","State":"running"}]`)
				default:
					t.Errorf("unexpected Docker request: %s %s", r.Method, r.URL.Path)
					panic(http.ErrAbortHandler)
				}
			})
			pool := docker.NewClientPool(boot.store, nil, boot.log, docker.ClientConfig{InstallationID: "ours"})
			defer func() { _ = pool.Close() }()
			if err := boot.store.CreateNode(ctx, &storage.Node{ID: "remote", Name: "Remote", Host: remote, Enabled: true}); err != nil {
				t.Fatal(err)
			}
			server := &storage.Server{ID: "world", NodeID: "remote", ContainerID: "managed", Status: storage.StatusStarting}
			if err := boot.store.CreateServer(ctx, server); err != nil {
				t.Fatal(err)
			}

			stopErr := stopManagedContainer(scan, boot.log, boot.store, pool, server)
			ops, err := boot.store.ListServerOperations(ctx)
			if err != nil || len(ops) != 1 || !dispatched.Load() || docker.ServerTransitionInFlight(server.ID) {
				t.Fatalf("stop = %v, dispatched = %t, journal = %+v, %v", stopErr, dispatched.Load(), ops, err)
			}
			if tc.cancelScan && scan.Err() == nil || !tc.cancelScan && !inspected.Load() {
				t.Fatal("did not exercise scan expiry or final inspection")
			}
			view := operation.Describe(&ops[0])
			if !tc.wantUnknown {
				if stopErr != nil || view.Outcome != operation.OutcomeSuccess || view.HoldsLock {
					t.Fatalf("confirmed stop = %+v, %v", view, stopErr)
				}
				return
			}
			if tc.inspection == "" && (stopErr == nil || !strings.Contains(ops[0].LastError, stopErr.Error())) {
				t.Fatalf("scan expiry lost the post-dispatch error: %q, want %v", ops[0].LastError, stopErr)
			}
			if stopErr == nil || view.Kind != "stop" || !view.HoldsLock || view.Phase != storage.ServerOperationExecuting ||
				view.Outcome != operation.OutcomeUnknown || view.ReasonCode != operation.ReasonUncertainEffect || view.NextAction != operation.ActionResolve {
				t.Fatalf("unconfirmed stop = %+v, %v", view, stopErr)
			}
			locator := docker.NewLocator(pool, nil, boot.store)
			var observer operation.Observer
			var review []string
			for phase := int32(1); phase <= 3; phase++ {
				recovery.Store(phase)
				observer, review, err = recoverOperations(ctx, boot, locator)
				if err != nil {
					t.Fatal(err)
				}
				if len(review) != 1 || review[0] != view.ID || !errors.Is(boot.store.AssertNoServerOperation(ctx, server.ID), storage.ErrServerOperationActive) {
					t.Fatalf("recovery phase %d did not retain stop for review: %v", phase, review)
				}
			}
			recovery.Store(4)
			operation.RetryReview(ctx, boot.store, observer, boot.log, review, time.Millisecond)
			recovered, err := boot.store.GetServerOperation(ctx, view.ID)
			if err != nil || recovered.Phase != storage.ServerOperationRecovered || recovered.ActiveServer != nil {
				t.Fatalf("after observation = %+v, %v", recovered, err)
			}
		})
	}
}
