// SPDX-License-Identifier: MPL-2.0
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.

package scheduler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"carbonmine.dev/panel/internal/db"
	"carbonmine.dev/panel/internal/docker"
	"carbonmine.dev/panel/internal/platform/logger"
	"carbonmine.dev/panel/internal/serverruntime"
	"github.com/stretchr/testify/require"
)

// The daemon accepts one mutation of the original container. Only a lost
// response permits a second inspect, and it must target that same container.
func newStartDispatchScheduler(t *testing.T, paused bool, respond, observe func(http.ResponseWriter)) (*Scheduler, *db.Server) {
	t.Helper()
	store := setupTestStore(t)
	t.Cleanup(func() { _ = store.Close() })
	require.NoError(t, store.CreateNode(t.Context(), &db.Node{ID: "node", Name: "Node", IsLocal: true, Enabled: true}))
	server := newLifecycleClaimServer(t, store, "dispatch")
	action := "/start"
	if paused {
		action = "/unpause"
		server.Status = db.StatusPaused
		require.NoError(t, store.UpdateServerStatus(t.Context(), server.ID, server.Status))
	}
	var dispatched, inspected atomic.Bool
	daemon := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/_ping":
			w.Header().Set("Api-Version", "1.45")
			w.Header().Set("Ostype", "linux")
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/info"):
			_, _ = w.Write([]byte(`{"MemTotal":4294967296}`))
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/containers/original"+action) && dispatched.CompareAndSwap(false, true):
			respond(w)
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/containers/original/json"):
			switch {
			case dispatched.Load():
				if observe == nil || !inspected.CompareAndSwap(false, true) {
					t.Error("unexpected post-dispatch inspection")
					http.NotFound(w, r)
					return
				}
				observe(w)
			case paused:
				_, _ = w.Write([]byte(`{"Id":"original","State":{"Status":"paused","Paused":true,"Running":true}}`))
			default:
				_, _ = w.Write([]byte(`{"Id":"original","State":{"Status":"exited"}}`))
			}
		default:
			t.Errorf("unexpected Docker request %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(func() {
		daemon.Close()
		if !dispatched.Load() || inspected.Load() != (observe != nil) {
			t.Errorf("dispatched=%t observed=%t, want dispatch and observed=%t", dispatched.Load(), inspected.Load(), observe != nil)
		}
	})
	client, err := docker.NewClient("tcp://"+strings.TrimPrefix(daemon.URL, "http://"), logger.New())
	require.NoError(t, err)
	t.Cleanup(func() { _ = client.Close() })
	return NewScheduler(store, client, nil, nil, nil, logger.New()), server
}

func TestStartDispatchCancellationBeforeReply(t *testing.T) {
	for _, tc := range []struct {
		name              string
		paused, scheduled bool
	}{
		{name: "boot"},
		{name: "unpause", paused: true},
		{name: "scheduled", scheduled: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			gate := serverruntime.NewAdmissionCoordinator()
			s, server := newStartDispatchScheduler(t, tc.paused, func(w http.ResponseWriter) {
				// Hold the accepted reply until a same-node waiter has tried to
				// enter. Canceling the caller must not release admission.
				cancel()
				probe, stop := context.WithTimeout(t.Context(), 50*time.Millisecond)
				defer stop()
				if release, err := gate.Acquire(probe, "node"); err == nil {
					release()
					t.Error("start released admission before the daemon replied")
				}
				w.WriteHeader(http.StatusNoContent)
			}, nil)
			s.admission = gate
			var err error
			if tc.scheduled {
				_, err = s.executeStartTask(ctx, server, nil)
			} else {
				err = s.StartServerForBoot(ctx, server)
			}
			require.ErrorIs(t, err, context.Canceled, "follow-up must remain cancelable")
			got, err := s.store.GetServer(t.Context(), server.ID)
			require.NoError(t, err)
			require.Equal(t, db.StatusStarting, got.Status)
			require.Equal(t, tc.paused, got.LastStarted == nil)
		})
	}
}

func TestStartDispatchLostReply(t *testing.T) {
	for _, tc := range []struct {
		name, observation string
		status            db.ServerStatus
		started           bool
	}{
		{"active", `{"Id":"original","State":{"Status":"running","Running":true,"Health":{"Status":"starting"}}}`, db.StatusStarting, true},
		{"inactive", `{"Id":"original","State":{"Status":"exited"}}`, db.StatusError, false},
		{"missing identity", `{"State":{"Status":"running","Running":true}}`, db.StatusStarting, false},
		{"different identity", `{"Id":"other","State":{"Status":"running","Running":true}}`, db.StatusStarting, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			s, server := newStartDispatchScheduler(t, false, func(http.ResponseWriter) {
				cancel()
				panic(http.ErrAbortHandler)
			}, func(w http.ResponseWriter) { _, _ = w.Write([]byte(tc.observation)) })
			err := s.StartServerForBoot(ctx, server)
			if tc.started {
				require.ErrorIs(t, err, context.Canceled)
			} else {
				require.ErrorContains(t, err, "failed to start server container")
			}
			got, err := s.store.GetServer(t.Context(), server.ID)
			require.NoError(t, err)
			require.Equal(t, tc.status, got.Status)
			require.Equal(t, tc.started, got.LastStarted != nil)
		})
	}
}

func TestStartDispatchDefiniteRefusal(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	s, server := newStartDispatchScheduler(t, false, func(w http.ResponseWriter) {
		cancel()
		w.WriteHeader(http.StatusConflict)
		_, _ = w.Write([]byte(`{"message":"start refused"}`))
	}, nil)
	require.ErrorContains(t, s.StartServerForBoot(ctx, server), "start refused")
	got, err := s.store.GetServer(t.Context(), server.ID)
	require.NoError(t, err)
	require.Equal(t, db.StatusError, got.Status)
	require.Nil(t, got.LastStarted)
}

func TestStartDispatchUnobservableDoesNotRetry(t *testing.T) {
	s, server := newStartDispatchScheduler(t, false, func(http.ResponseWriter) {
		panic(http.ErrAbortHandler)
	}, func(w http.ResponseWriter) {
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(`{"message":"cannot inspect"}`))
	})
	s.SetRouteRefresher(func(context.Context, string) error {
		t.Error("refreshed route despite unknown start outcome")
		return nil
	})
	previous := time.Now().Add(-time.Hour).Truncate(time.Second)
	require.NoError(t, s.store.UpdateServerFields(t.Context(), server.ID, map[string]any{"last_started": previous}))
	task := mkTask(server.ID, "start", db.TaskTypeStart)
	task.RetryCount, task.RetryDelay = 1, 1
	require.NoError(t, s.store.CreateScheduledTask(t.Context(), task))
	task.RequireOnline = false
	require.NoError(t, s.store.UpdateScheduledTask(t.Context(), task))
	exec, err := s.executeTask(t.Context(), task, "scheduled", 0, nil)
	require.ErrorContains(t, err, "cannot inspect")
	require.Equal(t, db.ExecutionStatusFailed, exec.Status)
	require.Zero(t, exec.RetryNum)
	got, err := s.store.GetServer(t.Context(), server.ID)
	require.NoError(t, err)
	require.Equal(t, db.StatusStarting, got.Status)
	require.NotNil(t, got.LastStarted)
	require.True(t, got.LastStarted.Equal(previous))
}

func (d *fakeLifecycleDocker) ObserveContainer(ctx context.Context, id string) (*docker.ContainerState, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if deadline, ok := ctx.Deadline(); !ok || time.Until(deadline) > 5*time.Second || id != d.resolvedID {
		return nil, docker.ErrContainerNotResolved
	}
	return &docker.ContainerState{ContainerID: id, Status: db.StatusRunning, Running: true}, nil
}

type stagedDispatchDocker struct {
	fakeLifecycleDocker
	cancelAfterRecreate, cancelAfterStart context.CancelFunc
	startContext                          context.Context
}

func (d *stagedDispatchDocker) RecreateContainer(ctx context.Context, id string, server *db.Server, cfg *db.ServerConfig) (*docker.RecreateContainerResult, error) {
	result, err := d.fakeLifecycleDocker.RecreateContainer(ctx, id, server, cfg)
	if d.cancelAfterRecreate != nil {
		d.cancelAfterRecreate()
	}
	return result, err
}

func (d *stagedDispatchDocker) StartContainer(ctx context.Context, id string) error {
	d.startContext = ctx
	if d.cancelAfterStart != nil {
		d.cancelAfterStart()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return d.fakeLifecycleDocker.StartContainer(ctx, id)
}

func TestStartDispatchStagedCancellation(t *testing.T) {
	for _, when := range []string{"before dispatch", "before reply"} {
		t.Run(when, func(t *testing.T) {
			store := setupTestStore(t)
			t.Cleanup(func() { _ = store.Close() })
			server := newLifecycleClaimServer(t, store, "staged")
			_, err := store.StageConfigChange(t.Context(), server.ID, map[string]any{"motd": "staged"}, db.StagedApplyOnRestart, "")
			require.NoError(t, err)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			client := &stagedDispatchDocker{}
			client.result = &docker.RecreateContainerResult{NewContainerID: "replacement"}
			if when == "before dispatch" {
				client.cancelAfterRecreate = cancel
			} else {
				client.cancelAfterStart = cancel
				client.startErr = context.DeadlineExceeded
				client.resolvedID = "replacement"
			}
			handled, err := recreateForPendingStagedConfig(ctx, store, client, nil, server, true, true, nil, nil)
			require.True(t, handled)
			require.ErrorIs(t, err, context.Canceled)
			got, err := store.GetServer(t.Context(), server.ID)
			require.NoError(t, err)
			require.Equal(t, "replacement", got.ContainerID)
			if when == "before dispatch" {
				require.Nil(t, client.startContext)
				require.Equal(t, db.StatusStopped, got.Status)
				require.Nil(t, got.LastStarted)
				return
			}
			require.Equal(t, []string{"replacement"}, client.starts)
			deadline, bounded := client.startContext.Deadline()
			require.True(t, bounded && time.Until(deadline) <= 30*time.Second)
			require.Equal(t, db.StatusStarting, got.Status)
			require.NotNil(t, got.LastStarted)
		})
	}
}
