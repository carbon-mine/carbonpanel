// SPDX-License-Identifier: MPL-2.0
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.

package module

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	v1 "carbonmine.dev/panel/gen/go/carbonpanel/v1"
	storage "carbonmine.dev/panel/internal/db"
	"carbonmine.dev/panel/internal/events"
	"gorm.io/gorm"
)

func (f *startSetupFixture) dispatchAction(t *testing.T, action v1.ModuleEventAction) {
	t.Helper()
	event := events.Event{ServerID: f.module.ServerID, Type: v1.TriggeredEventType_TRIGGERED_EVENT_TYPE_PLAYER_JOIN}
	row := f.row(t)
	row.EventHooks = []*v1.ModuleEventHook{{Event: event.Type, Action: action}}
	if err := f.store.UpdateModule(t.Context(), row); err != nil {
		t.Fatal(err)
	}
	f.manager.HandleServerEvent(t.Context(), event)
}

// Close the manager at the side effect, and hold the daemon reply or database
// write until the actual worker (not just the manager parent) sees cancellation.
func (f *startSetupFixture) interruptWorker(t *testing.T) (interrupt, wait func()) {
	t.Helper()
	worker := make(chan context.Context, 1)
	if err := f.store.DB().Callback().Query().Before("gorm:query").Register("fixture:worker_context", func(tx *gorm.DB) {
		if _, ok := tx.Statement.Dest.(*storage.Module); ok && tx.Statement.Context.Done() != nil {
			select {
			case worker <- tx.Statement.Context:
			default:
			}
		}
	}); err != nil {
		t.Fatal(err)
	}
	joined := make(chan struct{})
	interrupt = func() {
		go func() {
			f.manager.CloseWorkers()
			close(joined)
		}()
		select {
		case ctx := <-worker:
			select {
			case <-ctx.Done():
			case <-time.After(5 * time.Second):
				t.Error("worker was not canceled")
			}
		default:
			t.Error("no worker read the module")
		}
		if gate, err := TryServerModuleMutation(f.module.ServerID); err == nil {
			gate.Release()
			t.Error("worker released the gate before settling")
		}
	}
	wait = func() {
		select {
		case <-joined:
		case <-time.After(10 * time.Second):
			t.Fatal("worker never reached interruption or was not joined")
		}
	}
	return interrupt, wait
}

func TestCloseWorkersPreservesGracefulStop(t *testing.T) {
	for _, path := range []string{"stop hook", "restart hook", "server stop", "init restart"} {
		t.Run(path, func(t *testing.T) {
			f := newStartSetupFixture(t)
			if path == "init restart" {
				f.set(t, "restart_after_init", true)
			} else {
				f.set(t, "status", storage.ModuleStatusRunning)
				f.daemon.setRunning(startSetupContainer, "/carbon-panel-module-setup", 19132)
			}
			interrupt, wait := f.interruptWorker(t)
			var kills atomic.Int32
			f.onRequest = func(p string) {
				if strings.HasSuffix(p, "/containers/"+startSetupContainer+"/stop") {
					interrupt()
				}
				if strings.HasSuffix(p, "/kill") {
					kills.Add(1)
				}
			}
			switch path {
			case "stop hook":
				f.dispatchAction(t, v1.ModuleEventAction_MODULE_EVENT_ACTION_STOP)
			case "restart hook":
				f.dispatchAction(t, v1.ModuleEventAction_MODULE_EVENT_ACTION_RESTART)
			case "server stop":
				f.manager.HandleServerEvent(t.Context(), events.Event{ServerID: f.module.ServerID, Type: v1.TriggeredEventType_TRIGGERED_EVENT_TYPE_SERVER_STOP})
			case "init restart":
				if err := f.manager.StartModule(context.Background(), f.module.ID); err != nil {
					t.Fatal(err)
				}
			}
			wait()
			if kills.Load() != 0 || f.daemon.stopCount() != 1 {
				t.Fatalf("kills = %d, stops = %d; want one graceful stop", kills.Load(), f.daemon.stopCount())
			}
			row := f.row(t)
			if path == "init restart" {
				f.requireStarts(t, 1)
				if !f.manager.moduleStartInterrupted(row) || row.Status != storage.ModuleStatusStopped {
					t.Fatalf("interrupted init restart: status = %s, pending = %q", row.Status, row.PendingStartContainerID)
				}
			} else {
				f.requireStarts(t, 0)
				if row.Status != storage.ModuleStatusStopped {
					t.Fatalf("confirmed stop recorded as %s", row.Status)
				}
			}
		})
	}
}

func TestCloseWorkersAccountsForAcceptedStart(t *testing.T) {
	for _, path := range []string{"start hook", "auto start", "lost reply"} {
		t.Run(path, func(t *testing.T) {
			f := newStartSetupFixture(t)
			if err := f.manager.Start(); err != nil {
				t.Fatal(err)
			}
			interrupt, wait := f.interruptWorker(t)
			f.failStartReply.Store(path == "lost reply")
			var interrupted, bounded bool
			if err := f.store.DB().Callback().Update().Before("gorm:begin_transaction").Register("fixture:interrupt_start_result", func(tx *gorm.DB) {
				fields, _ := tx.Statement.Dest.(map[string]any)
				if fields["status"] != storage.ModuleStatusRunning && fields["status"] != storage.ModuleStatusError {
					return
				}
				if !interrupted {
					interrupted = true
					interrupt()
				}
				deadline, ok := tx.Statement.Context.Deadline()
				bounded = ok && time.Until(deadline) <= 5*time.Second && tx.Statement.Context.Err() == nil
			}); err != nil {
				t.Fatal(err)
			}
			if path == "auto start" {
				f.set(t, "auto_start", true)
				f.manager.HandleServerEvent(t.Context(), events.Event{ServerID: f.module.ServerID, Type: v1.TriggeredEventType_TRIGGERED_EVENT_TYPE_SERVER_START})
			} else {
				f.dispatchAction(t, v1.ModuleEventAction_MODULE_EVENT_ACTION_START)
			}
			wait()
			f.requireStarts(t, 1)
			row := f.row(t)
			want := storage.ModuleStatusRunning
			if path == "lost reply" {
				want = storage.ModuleStatusError
			}
			if !bounded || !f.manager.moduleStartInterrupted(row) || len(f.execs) != 0 || row.Status != want {
				t.Errorf("bounded = %t, status = %s, pending = %q, execs = %d", bounded, row.Status, row.PendingStartContainerID, len(f.execs))
			}
			if err := f.manager.Stop(); err != nil {
				t.Fatal(err)
			}
			if row := f.row(t); f.daemon.stopCount() != 1 || row.Status != storage.ModuleStatusStopped || row.PendingStartContainerID != "" {
				t.Fatalf("orderly stops = %d, status = %s, pending = %q", f.daemon.stopCount(), row.Status, row.PendingStartContainerID)
			}
		})
	}
}

func TestStopObservesOnlyMatchingPendingStart(t *testing.T) {
	for _, state := range []string{"running", "mismatched ID", "missing ID", "unavailable", "exited", "detached", "stale marker", "unknown node"} {
		t.Run(state, func(t *testing.T) {
			f := newStartSetupFixture(t)
			if err := f.manager.Start(); err != nil {
				t.Fatal(err)
			}
			f.manager.CloseWorkers()
			f.set(t, "status", storage.ModuleStatusStarting)
			f.set(t, "pending_start_container_id", startSetupContainer)
			if state != "exited" {
				f.daemon.setRunning(startSetupContainer, "/carbon-panel-module-setup", 19132)
			}
			wantInspects := int32(1)
			switch state {
			case "mismatched ID":
				f.setState(`"Id":"setup-sidecar"`, `"Id":"other"`)
			case "missing ID":
				f.setState(`"Id":"setup-sidecar"`, `"Id":""`)
			case "unavailable":
				f.failNextInspect.Store(true)
			case "detached":
				f.set(t, "detached", true)
				wantInspects = 0
			case "stale marker":
				f.set(t, "pending_start_container_id", "other")
				wantInspects = 0
			case "unknown node":
				f.set(t, "node_id", "elsewhere")
				wantInspects = 0
			}
			var inspects atomic.Int32
			f.onRequest = func(p string) {
				if strings.HasSuffix(p, "/containers/"+startSetupContainer+"/json") {
					inspects.Add(1)
					if gate, err := TryServerModuleMutation(f.module.ServerID); err == nil {
						gate.Release()
						t.Error("shutdown observed a pending start outside the gate")
					}
				}
			}
			before := f.row(t)
			if err := f.manager.Stop(); err != nil {
				t.Fatal(err)
			}
			if inspects.Load() != wantInspects {
				t.Errorf("recorded container inspections = %d, want %d", inspects.Load(), wantInspects)
			}
			row := f.row(t)
			if state == "running" {
				if f.daemon.stopCount() != 1 || row.Status != storage.ModuleStatusStopped {
					t.Fatal("shutdown missed the live sidecar")
				}
			} else if f.daemon.stopCount() != 0 || row.Status != before.Status || row.PendingStartContainerID != before.PendingStartContainerID {
				t.Fatal("shutdown changed an unconfirmed or unrelated sidecar")
			}
		})
	}
}
