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

	v1 "carbonmine.dev/panel/gen/go/carbonpanel/v1"
	storage "carbonmine.dev/panel/internal/db"
	"carbonmine.dev/panel/internal/docker"
	"carbonmine.dev/panel/internal/operation"
	"carbonmine.dev/panel/internal/rbac"
	"connectrpc.com/connect"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

// newStopClaimDockerAPI serves the stop path and lets a test claim the server's
// routing while Docker holds the request. stopFound=false makes the container
// already gone so the completion must clear only the identity it lost.
func newStopClaimDockerAPI(t *testing.T, claim func(context.Context), stopFound bool) *httptest.Server {
	t.Helper()
	var claimOnce sync.Once
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/_ping":
			w.Header().Set("Api-Version", "1.45")
			w.Header().Set("Ostype", "linux")
		case strings.HasSuffix(r.URL.Path, "/info"):
			_, _ = w.Write([]byte(`{"MemTotal":17179869184}`))
		case strings.HasSuffix(r.URL.Path, "/containers/json"):
			_, _ = w.Write([]byte(`[]`))
		case strings.HasSuffix(r.URL.Path, "/stop"):
			claimOnce.Do(func() { claim(r.Context()) })
			if !stopFound {
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"message":"no such container"}`))
				return
			}
			w.WriteHeader(http.StatusNoContent)
		case strings.Contains(r.URL.Path, "/containers/") && strings.HasSuffix(r.URL.Path, "/json"):
			_, _ = w.Write([]byte(`{"Id":"original","Name":"/original","State":{"Running":false,"Status":"exited"}}`))
		case r.Method == http.MethodPost || r.Method == http.MethodDelete:
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(api.Close)
	return api
}

func attachClaimDocker(t *testing.T, svc *ServerService, api *httptest.Server) {
	t.Helper()
	_ = svc.docker.Close()
	client, err := docker.NewClient("tcp://"+strings.TrimPrefix(api.URL, "http://"), svc.log)
	require.NoError(t, err)
	t.Cleanup(func() { _ = client.Close() })
	svc.docker, svc.pool = client, nil
	ensureLocalTestNode(t, svc.store, "test-node")
}

// TestStopServerMissingContainerPreservesRoutingClaim covers the StopServer
// completion that discovers Docker no longer has the container: it owns the
// stopped status and the container identity it lost, nothing else.
func TestStopServerMissingContainerPreservesRoutingClaim(t *testing.T) {
	svc, _ := newDockerPrivilegeTestService(t)
	server := createRoutingClaimServer(t, svc.store, "stop-missing-claim")

	var claimed *storage.Server
	var claimErr error
	api := newStopClaimDockerAPI(t, func(ctx context.Context) {
		claimed, claimErr = svc.store.ClaimServerRouting(ctx, server.ID, "later.example.com", "secondary", "old.example.com", "primary")
	}, false)
	attachClaimDocker(t, svc, api)

	_, err := svc.StopServer(ctxWithRole("docker-admin"), connect.NewRequest(&v1.StopServerRequest{Id: server.ID}))
	require.NoError(t, err)
	require.NoError(t, claimErr)

	requireRoutingClaimSurvived(t, svc.store, server.ID, storage.StatusStopped, "")
	require.NotNil(t, claimed)
}

// TestWorldStartPreservesRoutingClaim covers the world-bind adapter's start
// success: under the journaled owner context it may save only status and the
// start time it established.
func TestWorldStartPreservesRoutingClaim(t *testing.T) {
	svc, enforcer := newDockerPrivilegeTestService(t)
	require.NoError(t, enforcer.SeedDefaultPolicies(false))
	server := createRoutingClaimServer(t, svc.store, "world-start-claim")

	started := false
	var claimed *storage.Server
	var claimErr error
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/_ping":
			w.Header().Set("Api-Version", "1.45")
			w.Header().Set("Ostype", "linux")
		case strings.HasSuffix(r.URL.Path, "/info"):
			_, _ = w.Write([]byte(`{"MemTotal":17179869184}`))
		case strings.HasSuffix(r.URL.Path, "/containers/json"):
			_, _ = w.Write([]byte(`[]`))
		case strings.HasSuffix(r.URL.Path, "/containers/original/start"):
			claimed, claimErr = svc.store.ClaimServerRouting(r.Context(), server.ID, "later.example.com", "secondary", "old.example.com", "primary")
			started = true
			w.WriteHeader(http.StatusNoContent)
		case strings.Contains(r.URL.Path, "/containers/") && strings.HasSuffix(r.URL.Path, "/json"):
			status, running := "exited", false
			if started {
				status, running = "running", true
			}
			_, _ = w.Write([]byte(`{"Id":"original","Name":"/original","State":{"Running":` + boolText(running) + `,"Status":"` + status + `"}}`))
		case r.Method == http.MethodPost || r.Method == http.MethodDelete:
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(api.Close)
	attachClaimDocker(t, svc, api)

	adapter := newWorldLifecycleAdapter(svc, svc.store, enforcer)
	ctx := ctxWithRole("admin")
	key := "world-start-claim"
	_, err := operation.RunJournaledOutcome(ctx, svc.store, svc.log, server, "world-bind", key, key,
		func(ctx context.Context) (bool, error) {
			err := adapter.StartServer(ctx, server.ID)
			return err == nil, err
		})
	require.NoError(t, err)
	require.NoError(t, claimErr)

	requireRoutingClaimSurvived(t, svc.store, server.ID, storage.StatusStarting, "original")
	require.NotNil(t, claimed)
}

func boolText(v bool) string {
	if v {
		return "true"
	}
	return "false"
}

var _ = atomic.Bool{}
var _ = rbac.ResourceServers

// claimBeforeStatusUpdate makes a routing claim immediately before the next
// server update whose Dest sets the given status. It runs inside a GORM hook,
// on a separate connection from the update transaction.
func claimBeforeStatusUpdate(t *testing.T, store *storage.Store, status storage.ServerStatus, claim func(context.Context) (*storage.Server, error), claimed **storage.Server, claimErr *error) {
	t.Helper()
	var once sync.Once
	require.NoError(t, store.DB().Callback().Update().Before("gorm:update").Register(
		"fixture:claim-before-"+string(status),
		func(tx *gorm.DB) {
			if tx.Statement.Schema == nil || tx.Statement.Schema.Table != "servers" {
				return
			}
			var next any
			switch dest := tx.Statement.Dest.(type) {
			case map[string]any:
				next = dest["status"]
			case *storage.Server:
				next = dest.Status
			}
			if next != status {
				return
			}
			once.Do(func() { *claimed, *claimErr = claim(context.Background()) })
		},
	))
}

// TestWorldStopPreservesRoutingClaim covers the world-bind adapter's stop
// writes: the stopping status is saved before Docker stops the container and
// the stopped status after it, while the routing claim lands between them.
func TestWorldStopPreservesRoutingClaim(t *testing.T) {
	svc, enforcer := newDockerPrivilegeTestService(t)
	require.NoError(t, enforcer.SeedDefaultPolicies(false))
	server := createRoutingClaimServer(t, svc.store, "world-stop-claim")
	require.NoError(t, svc.store.UpdateServerFields(context.Background(), server.ID, map[string]interface{}{
		"status": storage.StatusRunning,
	}))
	server.Status = storage.StatusRunning

	running := true
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/_ping":
			w.Header().Set("Api-Version", "1.45")
			w.Header().Set("Ostype", "linux")
		case strings.HasSuffix(r.URL.Path, "/info"):
			_, _ = w.Write([]byte(`{"MemTotal":17179869184}`))
		case strings.HasSuffix(r.URL.Path, "/containers/json"):
			_, _ = w.Write([]byte(`[]`))
		case strings.HasSuffix(r.URL.Path, "/containers/original/stop"):
			running = false
			w.WriteHeader(http.StatusNoContent)
		case strings.Contains(r.URL.Path, "/containers/") && strings.HasSuffix(r.URL.Path, "/json"):
			status := "exited"
			if running {
				status = "running"
			}
			_, _ = w.Write([]byte(`{"Id":"original","Name":"/original","State":{"Running":` + boolText(running) + `,"Status":"` + status + `"}}`))
		case r.Method == http.MethodPost || r.Method == http.MethodDelete:
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(api.Close)
	attachClaimDocker(t, svc, api)

	adapter := newWorldLifecycleAdapter(svc, svc.store, enforcer)
	ctx := ctxWithRole("admin")
	var claimed *storage.Server
	var claimErr error
	claimBeforeStatusUpdate(t, svc.store, storage.StatusStopping, func(ctx context.Context) (*storage.Server, error) {
		return svc.store.ClaimServerRouting(ctx, server.ID, "later.example.com", "secondary", "old.example.com", "primary")
	}, &claimed, &claimErr)

	key := "world-stop-claim"
	_, err := operation.RunJournaledOutcome(ctx, svc.store, svc.log, server, "world-bind", key, key,
		func(ctx context.Context) (bool, error) {
			err := adapter.StopServer(ctx, server.ID)
			return err == nil, err
		})
	require.NoError(t, err)
	require.NoError(t, claimErr)
	require.NotNil(t, claimed)

	requireRoutingClaimSurvived(t, svc.store, server.ID, storage.StatusStopped, "original")
}

// TestStopServerPreStopPreservesRoutingClaim covers the StopServer write that
// records the stopping status: it owns status only, so a claim made before it
// executes is not rolled back.
func TestStopServerPreStopPreservesRoutingClaim(t *testing.T) {
	svc, _ := newDockerPrivilegeTestService(t)
	server := createRoutingClaimServer(t, svc.store, "stop-pre-claim")
	require.NoError(t, svc.store.UpdateServerFields(context.Background(), server.ID, map[string]interface{}{
		"status": storage.StatusRunning,
	}))
	server.Status = storage.StatusRunning

	api := newStopClaimDockerAPI(t, func(context.Context) {}, true)
	attachClaimDocker(t, svc, api)

	var claimed *storage.Server
	var claimErr error
	claimBeforeStatusUpdate(t, svc.store, storage.StatusStopping, func(ctx context.Context) (*storage.Server, error) {
		return svc.store.ClaimServerRouting(ctx, server.ID, "later.example.com", "secondary", "old.example.com", "primary")
	}, &claimed, &claimErr)

	_, err := svc.StopServer(ctxWithRole("docker-admin"), connect.NewRequest(&v1.StopServerRequest{Id: server.ID}))
	require.NoError(t, err)
	require.NoError(t, claimErr)
	require.NotNil(t, claimed)

	requireRoutingClaimSurvived(t, svc.store, server.ID, storage.StatusStopped, "original")
}
