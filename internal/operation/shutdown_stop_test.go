// SPDX-License-Identifier: MPL-2.0
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.

package operation

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"carbonmine.dev/panel/internal/db"
	"carbonmine.dev/panel/internal/docker"
	"carbonmine.dev/panel/internal/platform/logger"
	"github.com/stretchr/testify/require"
)

const recordedExit = `{"Id":"recorded","State":{"Status":"exited"}}`

type shutdownStopFixture struct {
	store           *retryStore
	id              string
	observer        Observer
	inspects, lists atomic.Int32
	wrongDaemon     atomic.Bool
}

func newShutdownStop(t *testing.T, replies ...string) *shutdownStopFixture {
	t.Helper()
	for _, key := range []string{"DOCKER_HOST", "DOCKER_API_VERSION", "DOCKER_TLS_VERIFY", "DOCKER_CERT_PATH"} {
		t.Setenv(key, "")
	}
	f := &shutdownStopFixture{store: &retryStore{Store: newRealOperationStore(t)}}
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/_ping":
			w.Header().Set("Api-Version", "1.45")
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/info"):
			if f.wrongDaemon.Load() {
				_, _ = io.WriteString(w, `{"ID":"other"}`)
			} else {
				_, _ = io.WriteString(w, `{"ID":"engine"}`)
			}
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/containers/recorded/json"):
			i := int(f.inspects.Add(1)) - 1
			if i >= len(replies) {
				t.Errorf("unexpected inspection %d", i+1)
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			switch replies[i] {
			case "missing":
				w.WriteHeader(http.StatusNotFound)
			case "unavailable":
				w.WriteHeader(http.StatusServiceUnavailable)
			default:
				_, _ = io.WriteString(w, replies[i])
			}
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/containers/json") && strings.Contains(r.URL.Query().Get("filters"), "carbon-panel.server.id=world"):
			f.lists.Add(1)
			_, _ = io.WriteString(w, `[{"Id":"replacement","State":"running"}]`)
		default:
			t.Errorf("unexpected Docker request: %s %s", r.Method, r.URL)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(api.Close)
	ctx, log := t.Context(), logger.New()
	node := &db.Node{ID: "remote", Name: "remote", Host: "tcp://" + api.Listener.Addr().String(), Enabled: true, DaemonID: "engine"}
	require.NoError(t, f.store.CreateNode(ctx, node))
	server := &db.Server{ID: "world", NodeID: node.ID, ContainerID: "recorded"}
	require.NoError(t, f.store.CreateServer(ctx, server))
	lost := errors.New("stop reply lost")
	outcome, err := RunJournaledOutcome(ctx, f.store, log, server, "stop", "", "", func(context.Context) (bool, error) { return true, lost })
	require.ErrorIs(t, err, lost)
	f.id = outcome.OperationID
	pool := docker.NewClientPool(f.store, nil, log)
	t.Cleanup(func() { _ = pool.Close() })
	cli, err := pool.GetClientForShutdown(ctx, node.ID)
	require.NoError(t, err)
	f.observer = NewNodeDockerObserver(func(_ context.Context, serverID string) (*docker.Client, error) {
		require.Equal(t, server.ID, serverID)
		return cli, nil
	})
	return f
}

func (f *shutdownStopFixture) held(t *testing.T) View {
	t.Helper()
	op, err := f.store.GetServerOperation(t.Context(), f.id)
	require.NoError(t, err)
	view := Describe(op)
	require.True(t, view.HoldsLock)
	require.Equal(t, db.ServerOperationExecuting, view.Phase)
	require.Equal(t, OutcomeUnknown, view.Outcome)
	require.Equal(t, ReasonUncertainEffect, view.ReasonCode)
	require.Equal(t, ActionResolve, view.NextAction)
	return view
}

func TestUncertainStopRequiresRecordedExit(t *testing.T) {
	replies := []string{
		"unavailable", `{"Id":"recorded","State":{"Status":"running","Running":true}}`, "missing",
		`{"State":{"Status":"exited"}}`, `{"Id":"replacement","State":{"Status":"exited"}}`,
		`{"Id":"recorded"}`, `{"Id":"recorded","State":{"Status":"paused"}}`,
		`{"Id":"recorded","State":{"Status":"created"}}`, `{"Id":"recorded","State":{"Status":"dead"}}`,
		`{"Id":"recorded","State":{"Status":"exited","Running":true}}`,
		`{"Id":"recorded","State":{"Status":"exited","Paused":true}}`,
		`{"Id":"recorded","State":{"Status":"exited","Restarting":true}}`,
		`{"Id":"recorded","State":{"Status":"exited","Dead":true}}`, recordedExit,
	}
	for _, path := range []string{"startup", "retry worker"} {
		t.Run(path, func(t *testing.T) {
			f := newShutdownStop(t, replies...)
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			log := logger.New()
			if path == "retry worker" {
				RetryReview(ctx, f.store, f.observer, log, []string{f.id}, time.Millisecond)
			} else {
				for i := range replies {
					summary, err := RecoverInterrupted(ctx, f.store, f.observer, log)
					require.NoError(t, err)
					if i == len(replies)-1 {
						require.Equal(t, 1, summary.Recovered)
					} else {
						require.Equal(t, []string{f.id}, summary.ReviewIDs, "response %s", replies[i])
						f.held(t)
					}
				}
			}
			require.NoError(t, ctx.Err())
			require.Zero(t, f.lists.Load())
			require.Equal(t, len(replies), int(f.inspects.Load()))
			require.Equal(t, 1, f.store.attempts)
			op, err := f.store.GetServerOperation(ctx, f.id)
			require.NoError(t, err)
			require.Nil(t, op.ActiveServer)
			require.Equal(t, db.ServerOperationRecovered, op.Phase)
		})
	}
}

func TestUncertainStopBindingReview(t *testing.T) {
	f := newShutdownStop(t, recordedExit)
	ctx, log := t.Context(), logger.New()
	unreadable := nodeLookupErrorStore{Store: f.store.Store, err: errors.New("database locked")}
	summary, err := RecoverInterrupted(ctx, unreadable, f.observer, log)
	require.NoError(t, err)
	require.Equal(t, []string{f.id}, summary.ReviewIDs)
	require.Contains(t, f.held(t).Reason, "could not be read")
	ids := retryOnce(ctx, unreadable, f.observer, log, summary.ReviewIDs)
	require.Equal(t, summary.ReviewIDs, ids)
	require.Contains(t, f.held(t).Reason, "could not be read")
	f.wrongDaemon.Store(true)
	require.Equal(t, ids, retryOnce(ctx, f.store, f.observer, log, ids))
	f.held(t)
	f.wrongDaemon.Store(false)
	require.Empty(t, retryOnce(ctx, f.store, f.observer, log, ids))
	require.Equal(t, 1, f.store.attempts)
	require.Zero(t, f.lists.Load())
}

func TestUncertainStopLocalObserverCannotSettleRemoteStop(t *testing.T) {
	f := newShutdownStop(t, recordedExit)
	ctx, log := t.Context(), logger.New()
	node, err := f.store.GetNode(ctx, "remote")
	require.NoError(t, err)
	// Same daemon and container ID, but this client cannot attest to a
	// remote endpoint. It can only settle the controller's own operation.
	local, err := docker.NewClient(node.Host, log)
	require.NoError(t, err)
	defer func() { _ = local.Close() }()
	observer := NewDockerObserver(local)
	server := &db.Server{ID: "home", NodeID: "local", ContainerID: "recorded"}
	require.NoError(t, f.store.CreateServer(ctx, server))
	lost := errors.New("lost local stop reply")
	_, err = RunJournaledOutcome(ctx, f.store, log, server, "stop", "", "", func(context.Context) (bool, error) { return true, lost })
	require.ErrorIs(t, err, lost)
	summary, err := RecoverInterrupted(ctx, f.store, observer, log)
	require.NoError(t, err)
	require.Equal(t, 1, summary.Recovered)
	require.Equal(t, []string{f.id}, summary.ReviewIDs)
	require.Equal(t, summary.ReviewIDs, retryOnce(ctx, f.store, observer, log, summary.ReviewIDs))
	f.held(t)
	require.Equal(t, int32(1), f.inspects.Load())
	require.Zero(t, f.lists.Load())
}

func TestUncertainStopChecksBindingAtRelease(t *testing.T) {
	for _, path := range []string{"startup", "retry"} {
		t.Run(path, func(t *testing.T) {
			f := newShutdownStop(t, recordedExit)
			ctx, log := t.Context(), logger.New()
			f.store.beforeRelease = func() {
				require.NoError(t, f.store.UpdateServerFields(ctx, "world", map[string]any{"node_id": "other"}))
			}
			pass := func() []string {
				if path == "retry" {
					return retryOnce(ctx, f.store, f.observer, log, []string{f.id})
				}
				summary, err := RecoverInterrupted(ctx, f.store, f.observer, log)
				require.NoError(t, err)
				return summary.ReviewIDs
			}
			require.Equal(t, []string{f.id}, pass())
			require.Equal(t, 1, f.store.refused)
			f.held(t)
			require.Empty(t, pass())
			require.Contains(t, f.held(t).Reason, "different node")
			require.Equal(t, int32(1), f.inspects.Load())
		})
	}
}

func TestUncertainStopWithoutRecordedIdentity(t *testing.T) {
	f := newShutdownStop(t)
	ctx, log := t.Context(), logger.New()
	require.NoError(t, f.store.DB().Model(&db.ServerOperation{}).Where("id = ?", f.id).Update("container_id", "").Error)
	summary, err := RecoverInterrupted(ctx, f.store, f.observer, log)
	require.NoError(t, err)
	require.Equal(t, []string{f.id}, summary.ReviewIDs)
	require.Equal(t, summary.ReviewIDs, retryOnce(ctx, f.store, f.observer, log, summary.ReviewIDs))
	f.held(t)
	require.Zero(t, f.lists.Load())
}

func TestOrdinaryStopAndOtherOperationsStillResolveByServer(t *testing.T) {
	for _, kind := range []string{"stop", "start"} {
		t.Run(kind, func(t *testing.T) {
			f := newShutdownStop(t)
			change := map[string]any{"kind": kind}
			if kind == "stop" {
				change["last_error"] = ""
			}
			require.NoError(t, f.store.DB().Model(&db.ServerOperation{}).Where("id = ?", f.id).Updates(change).Error)
			summary, err := RecoverInterrupted(t.Context(), f.store, f.observer, logger.New())
			require.NoError(t, err)
			require.Equal(t, 1, summary.Recovered)
			require.Equal(t, int32(1), f.lists.Load())
		})
	}
}
