// SPDX-License-Identifier: MPL-2.0
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.

package docker

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	models "carbonmine.dev/panel/internal/db"
	"github.com/moby/moby/client"
)

// fakeDockerHost converts an httptest server URL into the tcp:// docker host
// form the SDK accepts.
func fakeDockerHost(t *testing.T, srv *httptest.Server) string {
	t.Helper()
	host := strings.TrimPrefix(srv.URL, "http://")
	if host == "" || host == srv.URL {
		t.Fatalf("unexpected httptest URL %q", srv.URL)
	}
	return "tcp://" + host
}

// TestNewAPIClientNegotiatesVersionEagerly pins the behaviour the panel relies
// on: API-version negotiation happens before the client is handed out (so the
// SDK's non-cancellable negotiate lock is never held across a network call),
// and the negotiated version is what subsequent requests use.
//
// If negotiation ever goes back to the SDK's lazy path, ClientVersion is still
// the SDK default right after NewAPIClient returns and this fails.
func TestNewAPIClientNegotiatesVersionEagerly(t *testing.T) {
	var mu sync.Mutex
	var paths []string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		paths = append(paths, r.URL.Path)
		mu.Unlock()

		switch r.URL.Path {
		case "/_ping":
			w.Header().Set("Api-Version", "1.45")
			w.Header().Set("Ostype", "linux")
			w.WriteHeader(http.StatusOK)
		case "/v1.45/containers/abc/json":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"Id":"abc","State":{"Status":"running","Running":true,"ExitCode":0}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	sdk, err := NewAPIClient(client.WithHost(fakeDockerHost(t, srv)))
	if err != nil {
		t.Fatalf("NewAPIClient: %v", err)
	}
	defer func() { _ = sdk.Close() }()

	if got := sdk.ClientVersion(); got != "1.45" {
		t.Fatalf("ClientVersion() = %q immediately after NewAPIClient, want 1.45 (negotiation is lazy again)", got)
	}

	c := &Client{docker: sdk}
	status, err := c.GetContainerStatus(context.Background(), "abc")
	if err != nil {
		t.Fatalf("GetContainerStatus: %v", err)
	}
	if status != models.StatusRunning {
		t.Fatalf("status = %v, want running", status)
	}

	mu.Lock()
	defer mu.Unlock()
	found := false
	for _, p := range paths {
		if p == "/v1.45/containers/abc/json" {
			found = true
		}
	}
	if !found {
		t.Fatalf("inspect did not use the negotiated version; paths: %v", paths)
	}
}

func TestDaemonEnforcementReadsDockerInfo(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/_ping":
			w.Header().Set("Api-Version", "1.45")
			w.Header().Set("Ostype", "linux")
			w.WriteHeader(http.StatusOK)
		case strings.HasSuffix(r.URL.Path, "/info"):
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{
				"MemoryLimit":true,
				"SwapLimit":true,
				"PidsLimit":true,
				"CgroupVersion":"2",
				"Driver":"overlay2",
				"DriverStatus":[["Backing Filesystem","xfs"]],
				"SecurityOptions":["name=rootless"]
			}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	sdk, err := NewAPIClient(client.WithHost(fakeDockerHost(t, srv)))
	if err != nil {
		t.Fatalf("NewAPIClient: %v", err)
	}
	defer func() { _ = sdk.Close() }()

	got, err := (&Client{docker: sdk}).DaemonEnforcement(context.Background())
	if err != nil {
		t.Fatalf("DaemonEnforcement: %v", err)
	}
	if !got.Rootless {
		t.Fatal("Rootless = false, want true")
	}
	// Rootless is detected, so xfs project quotas are not a qualified
	// writable-layer enforcement path even though the driver reports overlay2.
	if got.WritableLayerQuotaSupported {
		t.Fatal("WritableLayerQuotaSupported = true, want false for rootless daemon")
	}
}

func TestHostMemoryMBReadsDockerInfoWithBoundedCall(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/_ping":
			w.Header().Set("Api-Version", "1.45")
			w.Header().Set("Ostype", "linux")
			w.WriteHeader(http.StatusOK)
		case strings.HasSuffix(r.URL.Path, "/info"):
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"MemTotal":8589934592}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	sdk, err := NewAPIClient(client.WithHost(fakeDockerHost(t, srv)))
	if err != nil {
		t.Fatalf("NewAPIClient: %v", err)
	}
	defer func() { _ = sdk.Close() }()

	got, err := (&Client{docker: sdk}).HostMemoryMB(context.Background())
	if err != nil {
		t.Fatalf("HostMemoryMB: %v", err)
	}
	if got != 8192 {
		t.Fatalf("HostMemoryMB() = %d, want 8192", got)
	}
}

// TestConcurrentCallersUseTheirOwnBudgets is the regression test for the
// "socket hang up" failure mode: the SDK's lazy negotiation pings while holding
// a non-cancellable mutex, so one unresponsive daemon used to block every other
// caller of that client regardless of its deadline. Each call must instead only
// wait for its own budget.
func TestConcurrentCallersUseTheirOwnBudgets(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/_ping" {
			w.Header().Set("Api-Version", "1.51")
			w.Header().Set("Ostype", "linux")
			w.WriteHeader(http.StatusOK)
			return
		}
		// API calls hang until the caller gives up.
		<-r.Context().Done()
	}))
	defer srv.Close()

	sdk, err := NewAPIClient(client.WithHost(fakeDockerHost(t, srv)))
	if err != nil {
		t.Fatalf("NewAPIClient: %v", err)
	}
	defer func() { _ = sdk.Close() }()

	c := &Client{docker: sdk}

	// First caller occupies the (unresponsive) daemon.
	firstDone := make(chan struct{})
	go func() {
		defer close(firstDone)
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_, _ = c.GetContainerStatus(ctx, "first")
	}()
	time.Sleep(150 * time.Millisecond)

	ctx, cancel := context.WithTimeout(context.Background(), 1*time.Second)
	defer cancel()

	start := time.Now()
	if _, err := c.GetContainerStatus(ctx, "second"); err == nil {
		t.Fatal("expected an error from the unresponsive daemon")
	}
	if elapsed := time.Since(start); elapsed > 1800*time.Millisecond {
		t.Fatalf("second caller blocked %v behind the first (want its own ~1s budget)", elapsed)
	}

	<-firstDone
}
