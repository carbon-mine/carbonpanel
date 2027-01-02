// SPDX-License-Identifier: MPL-2.0
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.

package services

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"connectrpc.com/connect"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	v1 "carbonmine.dev/panel/gen/go/carbonpanel/v1"
	"carbonmine.dev/panel/internal/config"
	storage "carbonmine.dev/panel/internal/db"
	"carbonmine.dev/panel/internal/docker"
	"carbonmine.dev/panel/internal/platform/logger"
	"carbonmine.dev/panel/internal/serverruntime"
)

// newProxyRoutingDockerFixture points ProxyService at a loopback Docker API
// that reports one fixed container state. Inspections and lifecycle mutations
// are counted separately so a refusal can prove it never touched Docker.
func newProxyRoutingDockerFixture(t *testing.T, containerID, containerState string) (*ProxyService, *storage.Store, *configDockerCalls) {
	t.Helper()

	store := setupTestStore(t)
	t.Cleanup(func() { _ = store.Close() })

	calls := &configDockerCalls{}
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/containers/"+containerID+"/json") {
			atomic.AddInt32(&calls.inspections, 1)
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"Id": containerID,
				"State": map[string]any{
					"Status":  containerState,
					"Running": containerState == "running",
				},
			})
			return
		}
		if strings.HasSuffix(r.URL.Path, "/stop") || strings.HasSuffix(r.URL.Path, "/start") ||
			strings.HasSuffix(r.URL.Path, "/restart") || strings.HasSuffix(r.URL.Path, "/kill") ||
			strings.Contains(r.URL.Path, "/containers/create") {
			atomic.AddInt32(&calls.mutations, 1)
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(api.Close)

	cli, err := docker.NewClient("tcp://"+strings.TrimPrefix(api.URL, "http://"), logger.New())
	require.NoError(t, err)
	t.Cleanup(func() { _ = cli.Close() })

	pool := docker.NewClientPool(store, cli, logger.New())
	svc := NewProxyService(store, cli, pool, nil, &config.Config{}, nil, logger.New(), serverruntime.NewAdmissionCoordinator())
	// Client construction and version negotiation are fixture setup.
	atomic.StoreInt32(&calls.inspections, 0)
	atomic.StoreInt32(&calls.mutations, 0)
	return svc, store, calls
}

func createRoutingGuardServer(t *testing.T, store *storage.Store, server *storage.Server) {
	t.Helper()
	require.NoError(t, store.CreateServer(context.Background(), server))
}

// TestUpdateServerRoutingRequireStoppedAllowsLiveRename proves a valid
// hostname-only rename with the existing listener stays immediately eligible:
// the effective update does not recreate, so the browser guard does not require
// a stop even while the server runs.
func TestUpdateServerRoutingRequireStoppedAllowsLiveRename(t *testing.T) {
	ctx := context.Background()
	svc, store, calls := newProxyRoutingDockerFixture(t, "live", "running")
	server := &storage.Server{
		ID: "routing-live-rename", Name: "routing-live-rename", NodeID: "local",
		ModLoader: storage.ModLoaderVanilla, MCVersion: "1.21.1", Status: storage.StatusRunning,
		Port: 25565, Memory: 1024, DataPath: t.TempDir(), ContainerID: "live",
		ProxyHostname: "old.example.com", ProxyListenerID: "primary",
	}
	createRoutingGuardServer(t, store, server)

	resp, err := svc.UpdateServerRouting(ctx, connect.NewRequest(&v1.UpdateServerRoutingRequest{
		ServerId:       server.ID,
		ProxyHostname:  "new.example.com",
		RequireStopped: true,
	}))
	require.NoError(t, err)
	assert.Equal(t, "new.example.com", resp.Msg.GetHostname())
	assert.Equal(t, "primary", resp.Msg.GetProxyListenerId())
	assert.Zero(t, atomic.LoadInt32(&calls.inspections), "a rename never observes or replaces the container")
	assert.Zero(t, atomic.LoadInt32(&calls.mutations))

	got, err := store.GetServer(ctx, server.ID)
	require.NoError(t, err)
	assert.Equal(t, "new.example.com", got.ProxyHostname)
	assert.Equal(t, storage.StatusRunning, got.Status)
}

// TestUpdateServerRoutingRequireStoppedRefusesActiveModeSwitch covers both
// proxy-mode directions: an active instance keeps its draft and never reaches
// the claim, route removal or Docker.
func TestUpdateServerRoutingRequireStoppedRefusesActiveModeSwitch(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name        string
		oldHostname string
		newHostname string
	}{
		{name: "disable", oldHostname: "old.example.com", newHostname: ""},
		{name: "enable", oldHostname: "", newHostname: "new.example.com"},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			svc, store, calls := newProxyRoutingDockerFixture(t, "live", "running")
			server := &storage.Server{
				ID: "routing-active-" + tt.name, Name: "routing-active-" + tt.name, NodeID: "local",
				ModLoader: storage.ModLoaderVanilla, MCVersion: "1.21.1", Status: storage.StatusRunning,
				Port: 25565, Memory: 1024, DataPath: t.TempDir(), ContainerID: "live",
				ProxyHostname: tt.oldHostname, ProxyListenerID: "primary",
			}
			createRoutingGuardServer(t, store, server)

			_, err := svc.UpdateServerRouting(ctx, connect.NewRequest(&v1.UpdateServerRoutingRequest{
				ServerId:       server.ID,
				ProxyHostname:  tt.newHostname,
				RequireStopped: true,
			}))
			require.Error(t, err)
			var connectErr *connect.Error
			require.ErrorAs(t, err, &connectErr)
			assert.Equal(t, connect.CodeFailedPrecondition, connectErr.Code())
			assert.Contains(t, connectErr.Message(), "confirmed stop")
			assert.Zero(t, atomic.LoadInt32(&calls.inspections), "the stored active state is refused before Docker")
			assert.Zero(t, atomic.LoadInt32(&calls.mutations))

			got, err := store.GetServer(ctx, server.ID)
			require.NoError(t, err)
			assert.Equal(t, tt.oldHostname, got.ProxyHostname, "the refused draft is not applied")
			assert.Equal(t, "primary", got.ProxyListenerID)
		})
	}
}

// TestUpdateServerRoutingRequireStoppedRefusesStaleStoppedRow is the stale
// client case: the browser saw a stopped row, but the owning node still runs
// the container. The observation is authoritative and the draft stays.
func TestUpdateServerRoutingRequireStoppedRefusesStaleStoppedRow(t *testing.T) {
	ctx := context.Background()
	svc, store, calls := newProxyRoutingDockerFixture(t, "live", "running")
	server := &storage.Server{
		ID: "routing-stale-stop", Name: "routing-stale-stop", NodeID: "local",
		ModLoader: storage.ModLoaderVanilla, MCVersion: "1.21.1", Status: storage.StatusStopped,
		Port: 25565, Memory: 1024, DataPath: t.TempDir(), ContainerID: "live",
		ProxyHostname: "old.example.com", ProxyListenerID: "primary",
	}
	createRoutingGuardServer(t, store, server)

	_, err := svc.UpdateServerRouting(ctx, connect.NewRequest(&v1.UpdateServerRoutingRequest{
		ServerId:       server.ID,
		ProxyHostname:  "",
		RequireStopped: true,
	}))
	require.Error(t, err)
	var connectErr *connect.Error
	require.ErrorAs(t, err, &connectErr)
	assert.Equal(t, connect.CodeFailedPrecondition, connectErr.Code())
	assert.Contains(t, connectErr.Message(), "not confirmed stopped")
	assert.EqualValues(t, 1, atomic.LoadInt32(&calls.inspections), "the owning node is observed")
	assert.Zero(t, atomic.LoadInt32(&calls.mutations))

	got, err := store.GetServer(ctx, server.ID)
	require.NoError(t, err)
	assert.Equal(t, "old.example.com", got.ProxyHostname)
	assert.Equal(t, "primary", got.ProxyListenerID)
}

// TestUpdateServerRoutingRequireStoppedAllowsConfirmedStoppedModeSwitch keeps
// the historical immediate path when the stop is confirmed. A stopped server
// without a container is a database-only change.
func TestUpdateServerRoutingRequireStoppedAllowsConfirmedStoppedModeSwitch(t *testing.T) {
	ctx := context.Background()
	store := setupTestStore(t)
	t.Cleanup(func() { _ = store.Close() })
	server := &storage.Server{
		ID: "routing-confirmed-stop", Name: "routing-confirmed-stop", NodeID: "local",
		ModLoader: storage.ModLoaderVanilla, MCVersion: "1.21.1", Status: storage.StatusStopped,
		Port: 25565, Memory: 1024, DataPath: t.TempDir(),
		ProxyHostname: "old.example.com", ProxyListenerID: "primary",
	}
	createRoutingGuardServer(t, store, server)
	svc := NewProxyService(store, nil, nil, nil, &config.Config{}, nil, logger.New(), serverruntime.NewAdmissionCoordinator())

	resp, err := svc.UpdateServerRouting(ctx, connect.NewRequest(&v1.UpdateServerRoutingRequest{
		ServerId:       server.ID,
		ProxyHostname:  "",
		RequireStopped: true,
	}))
	require.NoError(t, err)
	assert.Empty(t, resp.Msg.GetHostname())
	assert.Empty(t, resp.Msg.GetProxyListenerId())

	got, err := store.GetServer(ctx, server.ID)
	require.NoError(t, err)
	assert.Empty(t, got.ProxyHostname)
	assert.Empty(t, got.ProxyListenerID)
	assert.Equal(t, storage.StatusStopped, got.Status)
}

// TestConfirmStoppedForRoutingRecreationObservesOwningNode exercises the
// helper directly: a stopped stored row still needs the node to report the
// container stopped, and the observation is read-only.
func TestConfirmStoppedForRoutingRecreationObservesOwningNode(t *testing.T) {
	ctx := context.Background()
	svc, _, calls := newProxyRoutingDockerFixture(t, "stopped-container", "exited")
	server := &storage.Server{
		ID: "routing-observe", NodeID: "local", ContainerID: "stopped-container",
		Status: storage.StatusStopped,
	}
	require.NoError(t, svc.confirmStoppedForRoutingRecreation(ctx, server))
	assert.EqualValues(t, 1, atomic.LoadInt32(&calls.inspections))
	assert.Zero(t, atomic.LoadInt32(&calls.mutations))
}

// TestUpdateServerRoutingUnchangedValueSkipsStopGuard proves a no-op request
// neither recreates nor asks the node for a stop, even when the browser guard
// is set.
func TestUpdateServerRoutingUnchangedValueSkipsStopGuard(t *testing.T) {
	ctx := context.Background()
	svc, store, calls := newProxyRoutingDockerFixture(t, "live", "running")
	server := &storage.Server{
		ID: "routing-unchanged", Name: "routing-unchanged", NodeID: "local",
		ModLoader: storage.ModLoaderVanilla, MCVersion: "1.21.1", Status: storage.StatusRunning,
		Port: 25565, Memory: 1024, DataPath: t.TempDir(), ContainerID: "live",
		ProxyHostname: "same.example.com", ProxyListenerID: "primary",
	}
	createRoutingGuardServer(t, store, server)

	_, err := svc.UpdateServerRouting(ctx, connect.NewRequest(&v1.UpdateServerRoutingRequest{
		ServerId:       server.ID,
		ProxyHostname:  "same.example.com",
		RequireStopped: true,
	}))
	require.NoError(t, err)
	assert.Zero(t, atomic.LoadInt32(&calls.inspections))
	assert.Zero(t, atomic.LoadInt32(&calls.mutations))

	got, err := store.GetServer(ctx, server.ID)
	require.NoError(t, err)
	assert.Equal(t, "same.example.com", got.ProxyHostname)
	assert.Equal(t, "primary", got.ProxyListenerID)
}

// TestUpdateServerRoutingLegacyCallerSkipsBrowserGuard preserves the historical
// direct-update semantics: a caller that omits require_stopped does not take the
// per-server lifecycle transition, while the browser path does.
func TestUpdateServerRoutingLegacyCallerSkipsBrowserGuard(t *testing.T) {
	ctx := context.Background()
	store := setupTestStore(t)
	t.Cleanup(func() { _ = store.Close() })
	server := &storage.Server{
		ID: "routing-legacy", Name: "routing-legacy", NodeID: "local",
		ModLoader: storage.ModLoaderVanilla, MCVersion: "1.21.1", Status: storage.StatusRunning,
		Port: 25565, Memory: 1024, DataPath: t.TempDir(),
		ProxyHostname: "old.example.com", ProxyListenerID: "primary",
	}
	createRoutingGuardServer(t, store, server)
	svc := NewProxyService(store, nil, nil, nil, &config.Config{}, nil, logger.New(), serverruntime.NewAdmissionCoordinator())

	transition, err := beginServerLifecycleTransition(server.ID)
	require.NoError(t, err)
	defer transition.Release()

	// The legacy call succeeds while the lifecycle transition is held because
	// it keeps the historical path. The browser guard refuses instead.
	_, err = svc.UpdateServerRouting(ctx, connect.NewRequest(&v1.UpdateServerRoutingRequest{
		ServerId:      server.ID,
		ProxyHostname: "new.example.com",
	}))
	require.NoError(t, err)

	_, err = svc.UpdateServerRouting(ctx, connect.NewRequest(&v1.UpdateServerRoutingRequest{
		ServerId:       server.ID,
		ProxyHostname:  "newer.example.com",
		RequireStopped: true,
	}))
	require.Error(t, err)
	var connectErr *connect.Error
	require.ErrorAs(t, err, &connectErr)
	assert.Equal(t, connect.CodeAborted, connectErr.Code())
}

// TestUpdateServerRoutingRejectsInvalidHostnameBeforeMutation keeps malformed
// names a validation failure, not a lifecycle refusal or a Docker observation.
func TestUpdateServerRoutingRejectsInvalidHostnameBeforeMutation(t *testing.T) {
	ctx := context.Background()
	svc, store, calls := newProxyRoutingDockerFixture(t, "live", "running")
	server := &storage.Server{
		ID: "routing-invalid", Name: "routing-invalid", NodeID: "local",
		ModLoader: storage.ModLoaderVanilla, MCVersion: "1.21.1", Status: storage.StatusRunning,
		Port: 25565, Memory: 1024, DataPath: t.TempDir(), ContainerID: "live",
		ProxyHostname: "old.example.com", ProxyListenerID: "primary",
	}
	createRoutingGuardServer(t, store, server)

	_, err := svc.UpdateServerRouting(ctx, connect.NewRequest(&v1.UpdateServerRoutingRequest{
		ServerId:       server.ID,
		ProxyHostname:  "bad host!",
		RequireStopped: true,
	}))
	require.Error(t, err)
	var connectErr *connect.Error
	require.ErrorAs(t, err, &connectErr)
	assert.Equal(t, connect.CodeInvalidArgument, connectErr.Code())
	assert.Zero(t, atomic.LoadInt32(&calls.inspections))
	assert.Zero(t, atomic.LoadInt32(&calls.mutations))

	got, err := store.GetServer(ctx, server.ID)
	require.NoError(t, err)
	assert.Equal(t, "old.example.com", got.ProxyHostname)
}
