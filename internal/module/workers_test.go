// SPDX-License-Identifier: MPL-2.0
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.

package module

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	v1 "carbonmine.dev/panel/gen/go/carbonpanel/v1"
	storage "carbonmine.dev/panel/internal/db"
	"carbonmine.dev/panel/internal/events"
	"gorm.io/gorm"
)

func TestHealthCheckDuration(t *testing.T) {
	for seconds, want := range map[int]time.Duration{-1: 5 * time.Second, 0: 5 * time.Second, 30: 30 * time.Second} {
		if got := healthCheckDuration(seconds); got != want {
			t.Errorf("healthCheckDuration(%d) = %v, want %v", seconds, got, want)
		}
	}
}

func TestDependencyHealthCancelsStalledRequest(t *testing.T) {
	f := newStartSetupFixture(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	stalled := make(chan struct{})
	health := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/health" {
			http.NotFound(w, r)
			return
		}
		close(stalled)
		cancel()
		select {
		case <-r.Context().Done():
		case <-time.After(5 * time.Second):
			t.Error("provisioning cancellation did not interrupt the health request")
		}
	}))
	defer health.Close()
	if err := f.store.DB().Model(&storage.ModuleTemplate{}).Where("id = ?", f.module.TemplateID).Updates(map[string]any{
		"health_check_port": health.Listener.Addr().(*net.TCPAddr).Port, "health_check_path": "/health",
	}).Error; err != nil {
		t.Fatal(err)
	}
	f.setState(`"NetworkSettings":{`, `"NetworkSettings":{"Networks":{"test":{"IPAddress":"127.0.0.1"}},`)
	f.set(t, "health_check_interval", 1)
	f.set(t, "health_check_timeout", -1)
	err := f.manager.waitForHealthy(ctx, f.module.ID, 10)
	select {
	case <-stalled:
	default:
		t.Fatal("health endpoint was never reached")
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("health result = %v, want provisioning cancellation", err)
	}
}

func TestCanceledModulePullSettlesBeforeRelease(t *testing.T) {
	f := newStartSetupFixture(t)
	f.set(t, "container_id", "")
	f.daemon.imagePresent = false
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	f.onRequest = func(path string) {
		if strings.HasSuffix(path, "/images/create") {
			if row := f.row(t); row.Status != storage.ModuleStatusCreating {
				t.Errorf("status during pull = %s, want creating", row.Status)
			}
			cancel()
		}
	}
	settled := false
	if err := f.store.DB().Callback().Update().Before("gorm:update").Register("fixture:failure_budget", func(tx *gorm.DB) {
		if ctx.Err() == nil {
			return
		}
		deadline, ok := tx.Statement.Context.Deadline()
		settled = ok && time.Until(deadline) <= 5*time.Second && tx.Statement.Context.Err() == nil
		if gate, err := TryServerModuleMutation(f.module.ServerID); err == nil {
			gate.Release()
			t.Error("lifecycle gate released before failure was recorded")
		}
	}); err != nil {
		t.Fatal(err)
	}
	if err := f.manager.CreateAndStartModule(ctx, f.module.ID, true); err == nil || ctx.Err() == nil {
		t.Fatalf("pull was not interrupted: result %v, context %v", err, ctx.Err())
	}
	if row := f.row(t); !settled || row.Status != storage.ModuleStatusError || row.ContainerID != "" {
		t.Fatalf("bounded settlement = %t, status = %s, container = %q; want error without a container", settled, row.Status, row.ContainerID)
	}
}

func TestCloseWorkersLeavesInterruptedInitForNextStartHook(t *testing.T) {
	for _, phase := range []string{"delay", "exec", "already closed"} {
		t.Run(phase, func(t *testing.T) {
			f := newStartSetupFixture(t)
			if phase == "delay" {
				if err := f.manager.Start(); err != nil {
					t.Fatal(err)
				}
			}
			if phase == "already closed" {
				f.manager.CloseWorkers()
			}
			if phase == "exec" {
				entered, release := make(chan struct{}), make(chan struct{})
				f.onRequest = func(path string) {
					if strings.HasSuffix(path, "/exec/setup-exec/json") {
						close(entered)
						<-release
					}
				}
				defer close(release)
				if err := f.manager.StartModule(t.Context(), f.module.ID); err != nil {
					t.Fatal(err)
				}
				select {
				case <-entered:
				case <-time.After(5 * time.Second):
					t.Fatal("init never reached exec inspect")
				}
				<-f.execs
			} else {
				f.startWithInitDue(t)
			}
			closed := make(chan struct{})
			go func() {
				f.manager.CloseWorkers()
				close(closed)
			}()
			select {
			case <-closed:
			case <-time.After(5 * time.Second):
				t.Fatal("worker shutdown blocked on init")
			}
			if row := f.row(t); !f.manager.moduleStartInterrupted(row) || row.Status != storage.ModuleStatusRunning || f.daemon.stopCount() != 0 {
				t.Fatalf("init not left for recovery: status %s, pending %q, stops %d", row.Status, row.PendingStartContainerID, f.daemon.stopCount())
			}
			if phase == "delay" && !f.manager.IsRunning() {
				t.Fatal("closing workers stopped the workload manager")
			}
			gate, err := TryServerModuleMutation(f.module.ServerID)
			if err != nil {
				t.Fatalf("init still holds the gate: %v", err)
			}
			gate.Release()
			f.onRequest = nil
			f.startPanel(t)
			f.hook(t)
			f.requireFinished(t)
			f.requireStarts(t, 1)
		})
	}
}

func TestCloseWorkersJoinsHooksAndFencesDispatch(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m, store := newLogicTestManager(t, nil)
		event := events.Event{ServerID: "server", Type: v1.TriggeredEventType_TRIGGERED_EVENT_TYPE_SERVER_START}
		if err := store.CreateModule(t.Context(), &storage.Module{
			ID: "mod", ServerID: event.ServerID, Name: "sidecar", TemplateID: "tpl", AutoStart: true,
			EventHooks: []*v1.ModuleEventHook{{Event: event.Type, DelaySeconds: 3600}, {Event: event.Type, Condition: "1 == 1"}},
		}); err != nil {
			t.Fatal(err)
		}
		var hookCtx context.Context
		var queries int
		release := make(chan struct{})
		if err := store.DB().Callback().Query().Before("gorm:query").Register("fixture:hook_read", func(tx *gorm.DB) {
			queries++
			if _, ok := tx.Statement.Dest.(*storage.Server); ok {
				hookCtx = tx.Statement.Context
				<-release
			}
		}); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(t.Context())
		m.HandleServerEvent(ctx, event)
		cancel()
		synctest.Wait()
		if hookCtx == nil || hookCtx.Err() != nil || len(m.hookSem) != 3 {
			t.Error("auto-start, delayed hook and active hook must outlive event dispatch")
		}
		joined := false
		go func() {
			m.CloseWorkers()
			joined = true
		}()
		synctest.Wait()
		if joined || hookCtx == nil || hookCtx.Err() == nil || len(m.hookSem) != 1 {
			t.Error("close must cancel delayed and active hooks and wait for the blocked read")
		}
		close(release)
		synctest.Wait()
		if !joined || len(m.hookSem) != 0 {
			t.Error("close did not join hook cleanup")
		}
		before := queries
		m.HandleServerEvent(t.Context(), event)
		if queries != before {
			t.Error("event after close reached the store")
		}
	})
}

func TestCloseWorkersWaitsForActiveDispatch(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m, store := newLogicTestManager(t, nil)
		var dispatchCtx context.Context
		release := make(chan struct{})
		if err := store.DB().Callback().Query().Before("gorm:query").Register("fixture:dispatch", func(tx *gorm.DB) {
			dispatchCtx = tx.Statement.Context
			<-release
		}); err != nil {
			t.Fatal(err)
		}
		go m.HandleServerEvent(t.Context(), events.Event{ServerID: "server", Type: v1.TriggeredEventType_TRIGGERED_EVENT_TYPE_PLAYER_JOIN})
		synctest.Wait()
		joined := make(chan struct{}, 2)
		for range 2 {
			go func() {
				m.CloseWorkers()
				joined <- struct{}{}
			}()
		}
		synctest.Wait()
		if dispatchCtx == nil || dispatchCtx.Err() == nil || len(joined) != 0 {
			t.Error("both closes must wait for the canceled event handler")
		}
		close(release)
		synctest.Wait()
		if len(joined) != 2 {
			t.Error("close did not return after the event handler finished")
		}
	})
}
