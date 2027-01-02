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
	"testing"
	"time"

	"carbonmine.dev/panel/internal/db"
	"carbonmine.dev/panel/internal/docker"
	"carbonmine.dev/panel/internal/platform/logger"
	"carbonmine.dev/panel/internal/serverruntime"
	"github.com/stretchr/testify/require"
)

// lifecycleClaimAPI is a Docker API stub that can run a hook while the
// scheduler believes Docker is stopping or starting the container, which is
// exactly the window in which another actor can claim the server's routing.
type lifecycleClaimAPI struct {
	inspectRunning bool
	inspectPaused  bool
	stopNotFound   bool
	onStart        func()
	onStop         func()
	onUnpause      func()
}

func (api *lifecycleClaimAPI) handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/_ping":
			w.Header().Set("Api-Version", "1.45")
			w.Header().Set("Ostype", "linux")
		case strings.HasSuffix(r.URL.Path, "/info"):
			_, _ = w.Write([]byte(`{"MemTotal":4294967296}`))
		case strings.HasSuffix(r.URL.Path, "/json"):
			switch {
			case api.inspectRunning:
				_, _ = w.Write([]byte(`{"Id":"container","State":{"Running":true,"Status":"running"}}`))
			case api.inspectPaused:
				_, _ = w.Write([]byte(`{"Id":"container","State":{"Running":false,"Status":"paused"}}`))
			default:
				_, _ = w.Write([]byte(`{"Id":"container","State":{"Running":false,"Status":"exited"}}`))
			}
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/stop"):
			if api.onStop != nil {
				api.onStop()
			}
			if api.stopNotFound {
				http.NotFound(w, r)
				return
			}
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/start"):
			if api.onStart != nil {
				api.onStart()
			}
			api.inspectRunning = true
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/unpause"):
			if api.onUnpause != nil {
				api.onUnpause()
			}
			api.inspectPaused = false
			api.inspectRunning = true
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	})
}

func newLifecycleClaimScheduler(t *testing.T, api *lifecycleClaimAPI) (*Scheduler, *db.Store) {
	t.Helper()
	store := setupTestStore(t)
	t.Cleanup(func() { _ = store.Close() })
	require.NoError(t, store.CreateNode(context.Background(), &db.Node{ID: "node", Name: "Node", IsLocal: true, Enabled: true}))
	srv := httptest.NewServer(api.handler())
	t.Cleanup(srv.Close)
	client, err := docker.NewClient("tcp://"+strings.TrimPrefix(srv.URL, "http://"), logger.New())
	require.NoError(t, err)
	return NewScheduler(store, client, nil, nil, nil, logger.New(), Config{Admission: serverruntime.NewAdmissionCoordinator()}), store
}

func newLifecycleClaimServer(t *testing.T, store *db.Store, id string) *db.Server {
	t.Helper()
	server := &db.Server{
		ID: id, Name: id, NodeID: "node", DataPath: t.TempDir(),
		ContainerID: "original", Status: db.StatusStopped,
		ProxyHostname: "old.example.com", ProxyListenerID: "primary",
	}
	require.NoError(t, store.CreateServer(context.Background(), server))
	require.NoError(t, store.SaveServerConfig(context.Background(), store.CreateDefaultServerConfig(server.ID)))
	return server
}

func requireRoutingPreserved(t *testing.T, store *db.Store, id string, claimed *db.Server, message string) *db.Server {
	t.Helper()
	require.NotNil(t, claimed)
	got, err := store.GetServer(context.Background(), id)
	require.NoError(t, err)
	require.Equal(t, claimed.ProxyHostname, got.ProxyHostname, message)
	require.Equal(t, claimed.ProxyListenerID, got.ProxyListenerID, message)
	return got
}

// TestScheduledStartPreservesRoutingClaim proves a scheduled start persists
// only the status and start time it established. A routing claim made while
// Docker was starting the container must survive the scheduler's save.
func TestScheduledStartPreservesRoutingClaim(t *testing.T) {
	ctx := context.Background()
	api := &lifecycleClaimAPI{}
	s, store := newLifecycleClaimScheduler(t, api)
	server := newLifecycleClaimServer(t, store, "scheduled-start")

	var claimed *db.Server
	var claimErr error
	api.onStart = func() {
		claimed, claimErr = store.ClaimServerRouting(ctx, server.ID, "later.example.com", "secondary", "old.example.com", "primary")
	}

	msg, err := s.executeStartTask(ctx, server, nil)
	require.NoError(t, err)
	require.Equal(t, "server started successfully", msg)
	require.NoError(t, claimErr)

	got := requireRoutingPreserved(t, store, server.ID, claimed, "scheduled start clobbered the routing claim")
	require.Equal(t, db.StatusStarting, got.Status)
	require.Equal(t, "original", got.ContainerID)
	require.NotNil(t, got.LastStarted)
}

// TestScheduledRestartPreservesRoutingClaim is the restart counterpart: the
// stop/start cycle must not save its pre-operation snapshot over a routing
// claim made while Docker was starting the container.
func TestScheduledRestartPreservesRoutingClaim(t *testing.T) {
	ctx := context.Background()
	api := &lifecycleClaimAPI{}
	s, store := newLifecycleClaimScheduler(t, api)
	server := newLifecycleClaimServer(t, store, "scheduled-restart")

	var claimed *db.Server
	var claimErr error
	api.onStart = func() {
		claimed, claimErr = store.ClaimServerRouting(ctx, server.ID, "later.example.com", "secondary", "old.example.com", "primary")
	}

	msg, err := s.executeRestartTask(ctx, server, nil)
	require.NoError(t, err)
	require.Equal(t, "server restarted successfully", msg)
	require.NoError(t, claimErr)

	got := requireRoutingPreserved(t, store, server.ID, claimed, "scheduled restart clobbered the routing claim")
	require.Equal(t, db.StatusStarting, got.Status)
	require.Equal(t, "original", got.ContainerID)
	require.NotNil(t, got.LastStarted)
}

// TestScheduledRestartMissingContainerPreservesRoutingClaim covers the restart
// branch that learns Docker no longer has the container: it owns the identity
// it lost and the stopped status, nothing else.
func TestScheduledRestartMissingContainerPreservesRoutingClaim(t *testing.T) {
	ctx := context.Background()
	api := &lifecycleClaimAPI{stopNotFound: true}
	s, store := newLifecycleClaimScheduler(t, api)
	server := newLifecycleClaimServer(t, store, "scheduled-restart-missing")

	var claimed *db.Server
	var claimErr error
	api.onStop = func() {
		claimed, claimErr = store.ClaimServerRouting(ctx, server.ID, "later.example.com", "secondary", "old.example.com", "primary")
	}

	msg, err := s.executeRestartTask(ctx, server, nil)
	require.NoError(t, err)
	require.Equal(t, "container not found, marked as stopped", msg)
	require.NoError(t, claimErr)

	got := requireRoutingPreserved(t, store, server.ID, claimed, "missing-container restart clobbered the routing claim")
	require.Equal(t, db.StatusStopped, got.Status)
	require.Equal(t, "", got.ContainerID)
}

// TestBootStartPreservesRoutingClaim proves StartServerForBoot writes only the
// status and start time it established when it starts a stopped container.
func TestBootStartPreservesRoutingClaim(t *testing.T) {
	ctx := context.Background()
	api := &lifecycleClaimAPI{}
	s, store := newLifecycleClaimScheduler(t, api)
	server := newLifecycleClaimServer(t, store, "boot-start")
	oldStart := time.Now().Add(-time.Hour).Truncate(time.Second)
	require.NoError(t, store.UpdateServerFields(ctx, server.ID, map[string]interface{}{
		"last_started": oldStart,
	}))

	var claimed *db.Server
	var claimErr error
	api.onStart = func() {
		claimed, claimErr = store.ClaimServerRouting(ctx, server.ID, "later.example.com", "secondary", "old.example.com", "primary")
	}

	require.NoError(t, s.StartServerForBoot(ctx, server))
	require.NoError(t, claimErr)

	got := requireRoutingPreserved(t, store, server.ID, claimed, "boot start clobbered the routing claim")
	require.Equal(t, db.StatusStarting, got.Status)
	require.Equal(t, "original", got.ContainerID)
	require.NotNil(t, got.LastStarted)
	require.True(t, got.LastStarted.After(oldStart), "boot start did not record the start time it established")
}
