// SPDX-License-Identifier: MPL-2.0
package services

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	v1 "carbonmine.dev/panel/gen/go/carbonpanel/v1"
	storage "carbonmine.dev/panel/internal/db"
	"connectrpc.com/connect"
	"github.com/stretchr/testify/require"
)

// TestUnpauseStartPreservesRoutingClaim proves the paused-container resume path
// persists only the running status it established. A routing claim made while
// Docker was unpausing the container must survive; the pre-unpause snapshot the
// handler read must not be saved back over it.
func TestUnpauseStartPreservesRoutingClaim(t *testing.T) {
	svc, _ := newDockerPrivilegeTestService(t)
	server := createRoutingClaimServer(t, svc.store, "unpause-claim")
	require.NoError(t, svc.store.UpdateServerFields(context.Background(), server.ID, map[string]interface{}{
		"status": storage.StatusPaused,
	}))

	var claimOnce sync.Once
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
		case strings.HasSuffix(r.URL.Path, "/containers/original/unpause"):
			claimOnce.Do(func() {
				claimed, claimErr = svc.store.ClaimServerRouting(context.Background(), server.ID, "later.example.com", "secondary", "old.example.com", "primary")
			})
			w.WriteHeader(http.StatusNoContent)
		case strings.HasSuffix(r.URL.Path, "/json"):
			_, _ = w.Write([]byte(`{"Id":"original","Name":"/original","State":{"Running":false,"Status":"paused"}}`))
		case r.Method == http.MethodPost || r.Method == http.MethodDelete:
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(api.Close)
	attachRoutingClaimDocker(t, svc, api)

	_, err := svc.StartServer(ctxWithRole("operator"), connect.NewRequest(&v1.StartServerRequest{Id: server.ID}))
	require.NoError(t, err)
	require.NoError(t, claimErr)
	require.NotNil(t, claimed)

	got, err := svc.store.GetServer(context.Background(), server.ID)
	require.NoError(t, err)
	require.Equal(t, claimed.ProxyHostname, got.ProxyHostname, "unpause success save clobbered the routing hostname")
	require.Equal(t, claimed.ProxyListenerID, got.ProxyListenerID, "unpause success save clobbered the routing listener")
	require.Equal(t, storage.StatusRunning, got.Status)
	require.Equal(t, "original", got.ContainerID)
}
