// SPDX-License-Identifier: MPL-2.0
package services

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	v1 "carbonmine.dev/panel/gen/go/carbonpanel/v1"
	storage "carbonmine.dev/panel/internal/db"
	"carbonmine.dev/panel/internal/docker"
	"connectrpc.com/connect"
	"github.com/stretchr/testify/require"
)

// newRoutingClaimDockerAPI serves enough of the Docker API for a container
// replacement. The claim hook runs inside the start (or create) callback so a
// routing claim is made while the lifecycle operation is mid-flight, exactly
// where a concurrent panel request would land.
func newRoutingClaimDockerAPI(t *testing.T, claim func(context.Context) (*storage.Server, error), claimOnCreate, failOriginalStart bool) *httptest.Server {
	t.Helper()
	var claimOnce sync.Once
	var originalStartFailed atomic.Bool

	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/_ping":
			w.Header().Set("Api-Version", "1.45")
			w.Header().Set("Ostype", "linux")
		case strings.HasSuffix(r.URL.Path, "/info"):
			_, _ = w.Write([]byte(`{"MemTotal":17179869184}`))
		case strings.Contains(r.URL.Path, "/images/") && strings.HasSuffix(r.URL.Path, "/json"):
			_, _ = w.Write([]byte(`{"Id":"sha256:fixture"}`))
		case strings.HasSuffix(r.URL.Path, "/containers/json"):
			_, _ = w.Write([]byte(`[]`))
		case strings.HasSuffix(r.URL.Path, "/containers/create"):
			if claimOnCreate {
				claimOnce.Do(func() { _, _ = claim(r.Context()) })
			}
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"Id":"replacement"}`))
		case strings.HasSuffix(r.URL.Path, "/start"):
			if failOriginalStart && strings.Contains(r.URL.Path, "/containers/original/start") && !originalStartFailed.Swap(true) {
				http.Error(w, `{"message":"injected start failure"}`, http.StatusInternalServerError)
				return
			}
			if !claimOnCreate {
				claimOnce.Do(func() { _, _ = claim(r.Context()) })
			}
			w.WriteHeader(http.StatusNoContent)
		case strings.Contains(r.URL.Path, "/containers/") && strings.HasSuffix(r.URL.Path, "/json"):
			// Name-based recovery lookups must miss so the first-create tests
			// reach /containers/create instead of adopting the stale container.
			if strings.Contains(r.URL.Path, "carbon-panel-server-") {
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"message":"no such container"}`))
				return
			}
			_, _ = w.Write([]byte(`{"Id":"original","Name":"/original","State":{"Running":false,"Status":"exited"}}`))
		case strings.HasSuffix(r.URL.Path, "/wait"):
			_, _ = w.Write([]byte(`{"StatusCode":0}`))
		case r.Method == http.MethodPost || r.Method == http.MethodDelete:
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(api.Close)

	return api
}

// attachRoutingClaimDocker points the service at the fake Docker API and seeds
// the local node used by the lifecycle paths.
func attachRoutingClaimDocker(t *testing.T, svc *ServerService, api *httptest.Server) {
	t.Helper()
	_ = svc.docker.Close()
	client, err := docker.NewClient("tcp://"+strings.TrimPrefix(api.URL, "http://"), svc.log)
	require.NoError(t, err)
	t.Cleanup(func() { _ = client.Close() })
	svc.docker, svc.pool = client, nil
	ensureLocalTestNode(t, svc.store, "test-node")
}

func createRoutingClaimServer(t *testing.T, store *storage.Store, id string) *storage.Server {
	t.Helper()
	started := time.Now().Add(-time.Hour).Truncate(time.Second)
	server := &storage.Server{
		ID: id, Name: id, NodeID: "test-node", ContainerID: "original",
		Status: storage.StatusStopped, DataPath: t.TempDir(), Port: 25760, Memory: 1024,
		MCVersion: "1.21.1", ModLoader: storage.ModLoaderFabric, LoaderVersion: "0.16.10",
		DockerImage: "java21", ProxyHostname: "old.example.com", ProxyListenerID: "primary",
		LastStarted: &started,
	}
	require.NoError(t, store.CreateServer(context.Background(), server))
	require.NoError(t, store.SaveServerConfig(context.Background(), store.CreateDefaultServerConfig(server.ID)))
	return server
}

func applyRuntimeMarkerForClaimTest(t *testing.T, svc *ServerService, id string) {
	t.Helper()
	ctx := context.Background()
	row, err := svc.store.StageServerRuntimeUpdateExpectingRevision(ctx, id, map[string]any{
		storage.RuntimeFieldMCVersion: "1.20.6",
	}, storage.UpdateWindowNextRestart, nil, 0, "", 0)
	require.NoError(t, err)
	_, _, err = svc.store.ApplyStagedRuntimeChange(ctx, row.ID)
	require.NoError(t, err)
}

func claimRouting(t *testing.T, svc *ServerService, id string) func(context.Context) (*storage.Server, error) {
	t.Helper()
	return func(ctx context.Context) (*storage.Server, error) {
		return svc.store.ClaimServerRouting(ctx, id, "later.example.com", "secondary", "old.example.com", "primary")
	}
}

func requireRoutingClaimSurvived(t *testing.T, store *storage.Store, id string, wantStatus storage.ServerStatus, wantContainer ...string) {
	t.Helper()
	container := "replacement"
	if len(wantContainer) > 0 {
		container = wantContainer[0]
	}
	got, err := store.GetServer(context.Background(), id)
	require.NoError(t, err)
	require.Equal(t, "later.example.com", got.ProxyHostname, "success path clobbered the routing hostname")
	require.Equal(t, "secondary", got.ProxyListenerID, "success path clobbered the routing listener")
	require.Equal(t, wantStatus, got.Status)
	require.Equal(t, container, got.ContainerID)
}

func TestStartServerStagedReplacementPreservesRoutingClaim(t *testing.T) {
	svc, _ := newDockerPrivilegeTestService(t)
	server := createRoutingClaimServer(t, svc.store, "start-staged-claim")
	applyRuntimeMarkerForClaimTest(t, svc, server.ID)
	api := newRoutingClaimDockerAPI(t, claimRouting(t, svc, server.ID), false, false)
	attachRoutingClaimDocker(t, svc, api)

	_, err := svc.StartServer(ctxWithRole("operator"), connect.NewRequest(&v1.StartServerRequest{Id: server.ID}))
	require.NoError(t, err)
	requireRoutingClaimSurvived(t, svc.store, server.ID, storage.StatusStarting)
}

func TestRestartServerStagedReplacementPreservesRoutingClaim(t *testing.T) {
	svc, _ := newDockerPrivilegeTestService(t)
	server := createRoutingClaimServer(t, svc.store, "restart-staged-claim")
	applyRuntimeMarkerForClaimTest(t, svc, server.ID)
	api := newRoutingClaimDockerAPI(t, claimRouting(t, svc, server.ID), false, false)
	attachRoutingClaimDocker(t, svc, api)

	_, err := svc.RestartServer(ctxWithRole("operator"), connect.NewRequest(&v1.RestartServerRequest{Id: server.ID}))
	require.NoError(t, err)
	requireRoutingClaimSurvived(t, svc.store, server.ID, storage.StatusStarting)
}

func TestRestartServerDirectStartPreservesRoutingClaim(t *testing.T) {
	svc, _ := newDockerPrivilegeTestService(t)
	server := createRoutingClaimServer(t, svc.store, "restart-direct-claim")
	api := newRoutingClaimDockerAPI(t, claimRouting(t, svc, server.ID), false, false)
	attachRoutingClaimDocker(t, svc, api)

	_, err := svc.RestartServer(ctxWithRole("operator"), connect.NewRequest(&v1.RestartServerRequest{Id: server.ID}))
	require.NoError(t, err)
	requireRoutingClaimSurvived(t, svc.store, server.ID, storage.StatusStarting, "original")
}

func TestRestartServerFallbackRecreatePreservesRoutingClaim(t *testing.T) {
	svc, _ := newDockerPrivilegeTestService(t)
	server := createRoutingClaimServer(t, svc.store, "restart-fallback-claim")
	api := newRoutingClaimDockerAPI(t, claimRouting(t, svc, server.ID), false, true)
	attachRoutingClaimDocker(t, svc, api)

	_, err := svc.RestartServer(ctxWithRole("operator"), connect.NewRequest(&v1.RestartServerRequest{Id: server.ID}))
	require.NoError(t, err)
	requireRoutingClaimSurvived(t, svc.store, server.ID, storage.StatusStarting)
}

func TestRecreateServerPreservesRoutingClaim(t *testing.T) {
	svc, _ := newDockerPrivilegeTestService(t)
	server := createRoutingClaimServer(t, svc.store, "recreate-claim")
	api := newRoutingClaimDockerAPI(t, claimRouting(t, svc, server.ID), false, false)
	attachRoutingClaimDocker(t, svc, api)

	_, err := svc.RecreateServer(ctxWithRole("operator"), connect.NewRequest(&v1.RecreateServerRequest{Id: server.ID}))
	require.NoError(t, err)
	requireRoutingClaimSurvived(t, svc.store, server.ID, storage.StatusStarting)
}

func withoutContainer(t *testing.T, store *storage.Store, server *storage.Server) *storage.Server {
	t.Helper()
	require.NoError(t, store.UpdateServerFields(context.Background(), server.ID, map[string]interface{}{"container_id": ""}))
	server.ContainerID = ""
	return server
}

func TestStartServerCreatePreservesRoutingClaim(t *testing.T) {
	svc, _ := newDockerPrivilegeTestService(t)
	server := withoutContainer(t, svc.store, createRoutingClaimServer(t, svc.store, "start-create-claim"))
	api := newRoutingClaimDockerAPI(t, claimRouting(t, svc, server.ID), true, false)
	attachRoutingClaimDocker(t, svc, api)

	_, err := svc.StartServer(ctxWithRole("operator"), connect.NewRequest(&v1.StartServerRequest{Id: server.ID}))
	require.NoError(t, err)
	requireRoutingClaimSurvived(t, svc.store, server.ID, storage.StatusStarting)
}

func TestRestartServerCreatePreservesRoutingClaim(t *testing.T) {
	svc, _ := newDockerPrivilegeTestService(t)
	server := withoutContainer(t, svc.store, createRoutingClaimServer(t, svc.store, "restart-create-claim"))
	api := newRoutingClaimDockerAPI(t, claimRouting(t, svc, server.ID), true, false)
	attachRoutingClaimDocker(t, svc, api)

	_, err := svc.RestartServer(ctxWithRole("operator"), connect.NewRequest(&v1.RestartServerRequest{Id: server.ID}))
	require.NoError(t, err)
	requireRoutingClaimSurvived(t, svc.store, server.ID, storage.StatusStarting)
}

func TestUpdateServerRecreatePreservesRoutingClaim(t *testing.T) {
	svc, _ := newDockerPrivilegeTestService(t)
	server := createRoutingClaimServer(t, svc.store, "update-claim")
	api := newRoutingClaimDockerAPI(t, claimRouting(t, svc, server.ID), true, false)
	attachRoutingClaimDocker(t, svc, api)

	_, err := svc.UpdateServer(ctxWithRole("operator"), connect.NewRequest(&v1.UpdateServerRequest{
		Id:          server.ID,
		DockerImage: "java17",
	}))
	require.NoError(t, err)
	requireRoutingClaimSurvived(t, svc.store, server.ID, storage.StatusStopped)
}

func TestConfigRecreatePreservesRoutingClaim(t *testing.T) {
	ctx := context.Background()
	svc, store := setupConfigTestService(t)
	server := createRoutingClaimServer(t, store, "config-claim")

	var claimed *storage.Server
	var claimErr error
	recreator := configRecreatorFunc(func(ctx context.Context) (*docker.RecreateContainerResult, error) {
		claimed, claimErr = store.ClaimServerRouting(ctx, server.ID, "later.example.com", "secondary", "old.example.com", "primary")
		return &docker.RecreateContainerResult{NewContainerID: "replacement", WasRunning: true}, nil
	})

	server.ContainerID, server.Status = "original", storage.StatusRunning
	server.ProxyHostname, server.ProxyListenerID = "old.example.com", "primary"
	require.NoError(t, recreateServerContainerWithClient(ctx, store, recreator, svc.log, server, &storage.ServerConfig{ServerID: server.ID}))
	require.NoError(t, claimErr)
	require.NotNil(t, claimed)
	requireRoutingClaimSurvived(t, store, server.ID, storage.StatusStarting)
}

type configRecreatorFunc func(context.Context) (*docker.RecreateContainerResult, error)

func (f configRecreatorFunc) RecreateContainer(ctx context.Context, _ string, _ *storage.Server, _ *storage.ServerConfig) (*docker.RecreateContainerResult, error) {
	return f(ctx)
}
