// SPDX-License-Identifier: MPL-2.0
package services

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	v1 "carbonmine.dev/panel/gen/go/carbonpanel/v1"
	storage "carbonmine.dev/panel/internal/db"
	"carbonmine.dev/panel/internal/docker"
	"connectrpc.com/connect"
)

// TestRecreateServerFailedStartPreservesRoutingClaim proves the RPC recreate
// failure path records only its error status. A routing claim made while the
// replacement container was starting must survive the handler's stale
// pre-claim server snapshot.
func TestRecreateServerFailedStartPreservesRoutingClaim(t *testing.T) {
	svc, _ := newDockerPrivilegeTestService(t)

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
		case strings.Contains(r.URL.Path, "/images/") && strings.HasSuffix(r.URL.Path, "/json"):
			_, _ = w.Write([]byte(`{"Id":"sha256:fixture"}`))
		case strings.HasSuffix(r.URL.Path, "/containers/json"):
			_, _ = w.Write([]byte(`[]`))
		case strings.HasSuffix(r.URL.Path, "/containers/original/json"):
			_, _ = w.Write([]byte(`{"Id":"original","Name":"/original","State":{"Running":false,"Status":"exited"}}`))
		case strings.HasSuffix(r.URL.Path, "/containers/replacement/json"):
			_, _ = w.Write([]byte(`{"Id":"replacement","Name":"/replacement","State":{"Running":false,"Status":"exited"}}`))
		case strings.HasSuffix(r.URL.Path, "/containers/create"):
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"Id":"replacement"}`))
		case strings.HasSuffix(r.URL.Path, "/containers/replacement/start"):
			claimed, claimErr = svc.store.ClaimServerRouting(r.Context(), "server", "later.example.com", "secondary", "old.example.com", "primary")
			http.Error(w, `{"message":"replacement start failed"}`, http.StatusInternalServerError)
		case strings.HasSuffix(r.URL.Path, "/wait"):
			_, _ = w.Write([]byte(`{"StatusCode":0}`))
		case r.Method == http.MethodPost:
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	}))
	defer api.Close()

	_ = svc.docker.Close()
	client, err := docker.NewClient(strings.Replace(api.URL, "http://", "tcp://", 1), svc.log)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = client.Close() }()
	svc.docker, svc.pool = client, nil
	ensureLocalTestNode(t, svc.store, "test-node")

	ctx := ctxWithRole("operator")
	server := &storage.Server{
		ID: "server", Name: "Server", NodeID: "test-node", ContainerID: "original",
		Port: 25751, Memory: 1024, Status: storage.StatusStopped,
		DataPath: t.TempDir(), ProxyHostname: "old.example.com", ProxyListenerID: "primary",
	}
	if err := svc.store.CreateServer(ctx, server); err != nil {
		t.Fatal(err)
	}
	if err := svc.store.SaveServerConfig(ctx, svc.store.CreateDefaultServerConfig(server.ID)); err != nil {
		t.Fatal(err)
	}

	if _, err := svc.RecreateServer(ctx, connect.NewRequest(&v1.RecreateServerRequest{Id: server.ID})); err == nil {
		t.Fatal("expected RecreateServer to fail when the replacement cannot start")
	}
	if claimErr != nil {
		t.Fatalf("routing claim failed: %v", claimErr)
	}
	if claimed == nil {
		t.Fatal("replacement start did not reach the routing claim")
	}

	got, err := svc.store.GetServer(context.Background(), server.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.ProxyHostname != claimed.ProxyHostname || got.ProxyListenerID != claimed.ProxyListenerID {
		t.Fatalf("failed start recovery clobbered routing claim: got %q/%q, want %q/%q",
			got.ProxyHostname, got.ProxyListenerID, claimed.ProxyHostname, claimed.ProxyListenerID)
	}
	if got.Status != storage.StatusError || got.ContainerID != "replacement" {
		t.Fatalf("recovery state = %+v, want replacement/error", got)
	}
}
