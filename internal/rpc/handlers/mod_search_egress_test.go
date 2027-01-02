// SPDX-License-Identifier: MPL-2.0
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.

package handlers

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"carbonmine.dev/panel/internal/platform/egress"
	"carbonmine.dev/panel/internal/platform/logger"
)

// egressProxyRecorder captures what an httptest proxy actually received.
type egressProxyRecorder struct {
	mu      sync.Mutex
	targets []string
}

func (r *egressProxyRecorder) record(req *http.Request) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.targets = append(r.targets, req.URL.String())
}

func (r *egressProxyRecorder) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.targets)
}

// egressProxyListener counts accepted connections, so a refused destination can
// prove the proxy was never contacted rather than only that it sent no response.
type egressProxyListener struct {
	net.Listener
	accepted atomic.Int32
}

func (l *egressProxyListener) Accept() (net.Conn, error) {
	conn, err := l.Listener.Accept()
	if err == nil {
		l.accepted.Add(1)
	}
	return conn, err
}

func newEgressProxyFixture(t *testing.T, handler http.Handler) (*httptest.Server, *egressProxyListener) {
	t.Helper()
	server := httptest.NewUnstartedServer(handler)
	listener := &egressProxyListener{Listener: server.Listener}
	server.Listener = listener
	server.Start()
	t.Cleanup(server.Close)
	return server, listener
}

func modrinthProxyFixture(t *testing.T, recorder *egressProxyRecorder) (*httptest.Server, *egressProxyListener) {
	t.Helper()
	return newEgressProxyFixture(t, http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		recorder.record(req)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"hits":[{"project_id":"AANobbMI","slug":"sodium","title":"Sodium","description":"fast","client_side":"required","server_side":"optional"}],"total_hits":1,"limit":25,"offset":0}`)
	}))
}

// TestProviderRequestsUseConfiguredEgressProxy proves the production manager
// constructs its provider client from the opt-in setting: the proxy receives the
// Modrinth request and the provider response is returned to the caller.
func TestProviderRequestsUseConfiguredEgressProxy(t *testing.T) {
	t.Setenv("DISCO_ALLOW_LOOPBACK_TEST", "")

	var recorder egressProxyRecorder
	proxy, _ := modrinthProxyFixture(t, &recorder)

	manager := NewModOnlineManager(nil, logger.New(), nil, nil, ModOnlineOptions{
		ModrinthBaseURL:        "http://1.1.1.1/v2",
		ProviderEgressProxyURL: proxy.URL,
	})

	results, err := manager.searchModrinthType(context.Background(), "", "CarbonTest/1.0", "mod", "sodium", "", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 1 || results[0].Slug != "sodium" {
		t.Fatalf("provider response was not returned through the proxy: %+v", results)
	}
	if got := recorder.count(); got != 1 {
		t.Fatalf("proxy saw %d requests, want exactly 1", got)
	}
}

// TestHangarRequestsUseConfiguredEgressProxy proves the plugin-native Hangar
// client is built on the same provider client, so proxy-only deployments can
// browse and resolve plugin downloads.
func TestHangarRequestsUseConfiguredEgressProxy(t *testing.T) {
	t.Setenv("DISCO_ALLOW_LOOPBACK_TEST", "")

	var recorder egressProxyRecorder
	proxy, _ := newEgressProxyFixture(t, http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		recorder.record(req)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"pagination":{"count":1,"limit":25,"offset":0},"result":[{"id":31,"name":"ViaVersion","namespace":{"owner":"ViaVersion","slug":"ViaVersion"},"stats":{"downloads":1},"supportedPlatforms":{"PAPER":["1.21.1"]}}]}`)
	}))

	manager := NewModOnlineManager(nil, logger.New(), nil, nil, ModOnlineOptions{
		HangarBaseURL:          "http://1.1.1.1/api/v1",
		ProviderEgressProxyURL: proxy.URL,
	})

	results, err := manager.searchHangar(context.Background(), "CarbonTest/1.0", "via", "paper", "1.21.1", nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 1 || results[0].Slug != "ViaVersion" {
		t.Fatalf("Hangar response was not returned through the proxy: %+v", results)
	}
	if got := recorder.count(); got != 1 {
		t.Fatalf("proxy saw %d Hangar requests, want exactly 1", got)
	}
}

// TestProviderProxyRefusesLoopbackDestinationBeforeConnecting proves the
// configured proxy never becomes an SSRF escape hatch: a loopback destination is
// rejected by the local egress policy before the proxy is contacted.
func TestProviderProxyRefusesLoopbackDestinationBeforeConnecting(t *testing.T) {
	t.Setenv("DISCO_ALLOW_LOOPBACK_TEST", "")

	var recorder egressProxyRecorder
	proxy, listener := modrinthProxyFixture(t, &recorder)

	manager := NewModOnlineManager(nil, logger.New(), nil, nil, ModOnlineOptions{
		ModrinthBaseURL:        "http://127.0.0.1:9/v2",
		ProviderEgressProxyURL: proxy.URL,
	})

	results, err := manager.searchModrinthType(context.Background(), "", "CarbonTest/1.0", "mod", "sodium", "", "", nil)
	if err == nil {
		t.Fatal("loopback destination was not rejected")
	}
	if len(results) != 0 {
		t.Fatalf("loopback destination returned provider results: %+v", results)
	}
	if got := recorder.count(); got != 0 {
		t.Fatalf("loopback destination reached the proxy: %d requests", got)
	}
	if got := listener.accepted.Load(); got != 0 {
		t.Fatalf("loopback destination opened %d proxy connections", got)
	}
}

// TestProviderClientWithoutOptInKeepsEnvironmentProxyAndFallback pins the
// compatibility contract: with no provider_egress_proxy_url the manager keeps
// the historical timeout and HTTP_PROXY/HTTPS_PROXY support, while its direct
// transport now resolves targets with address-family fallback so an
// unreachable IPv6 address cannot hide a working IPv4 one. The environment
// proxy behaviour itself is exercised in internal/platform/egress.
func TestProviderClientWithoutOptInKeepsEnvironmentProxyAndFallback(t *testing.T) {
	manager := NewModOnlineManager(nil, logger.New(), nil, nil, ModOnlineOptions{
		ModrinthBaseURL: "https://api.modrinth.com/v2",
	})
	if manager.httpClient.Timeout != providerHTTPTimeout {
		t.Fatalf("provider timeout = %v, want %v", manager.httpClient.Timeout, providerHTTPTimeout)
	}
	transport, ok := manager.httpClient.Transport.(*http.Transport)
	if !ok || transport == nil {
		t.Fatalf("default provider transport = %T, want *http.Transport with fallback dialing", manager.httpClient.Transport)
	}
	if transport.Proxy == nil {
		t.Fatal("default provider transport lost HTTP_PROXY/HTTPS_PROXY environment support")
	}
	if transport.DialContext == nil {
		t.Fatal("default provider transport has no family-fallback dialer")
	}
}

// TestInvalidProviderProxyFailsClosed proves a proxy endpoint rejected at
// construction does not silently fall back to direct provider egress: the
// request returns the sentinel error and neither the destination nor a proxy
// receives a connection.
func TestInvalidProviderProxyFailsClosed(t *testing.T) {
	t.Setenv("DISCO_ALLOW_LOOPBACK_TEST", "")

	var directHits atomic.Int32
	destination := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		directHits.Add(1)
		_, _ = io.WriteString(w, `{}`)
	}))
	t.Cleanup(destination.Close)

	var recorder egressProxyRecorder
	proxy, listener := modrinthProxyFixture(t, &recorder)
	// A reachable local endpoint with an unsupported scheme: construction must
	// reject it before any proxy connection is attempted.
	invalidProxy := "socks5://" + strings.TrimPrefix(proxy.URL, "http://")

	manager := NewModOnlineManager(nil, logger.New(), nil, nil, ModOnlineOptions{
		ModrinthBaseURL:        destination.URL + "/v2",
		ProviderEgressProxyURL: invalidProxy,
	})

	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, destination.URL+"/v2/search", nil)
	if err != nil {
		t.Fatalf("build request: %v", err)
	}
	if _, err := manager.httpClient.Do(req); err == nil {
		t.Fatal("invalid proxy did not fail the provider request")
	} else if !errors.Is(err, egress.ErrInvalidProxyURL) {
		t.Fatalf("provider request error = %v, want %v", err, egress.ErrInvalidProxyURL)
	}
	if got := directHits.Load(); got != 0 {
		t.Fatalf("invalid proxy fell back to direct egress: %d destination hits", got)
	}
	if got := recorder.count(); got != 0 {
		t.Fatalf("invalid proxy reached the proxy fixture: %d requests", got)
	}
	if got := listener.accepted.Load(); got != 0 {
		t.Fatalf("invalid proxy opened %d proxy connections", got)
	}

	results, err := manager.searchModrinthType(context.Background(), "", "CarbonTest/1.0", "mod", "sodium", "", "", nil)
	if err == nil {
		t.Fatal("invalid proxy did not fail closed")
	}
	if len(results) != 0 {
		t.Fatalf("invalid proxy produced provider results: %+v", results)
	}
}

// TestProviderDownloadUsesConfiguredEgressProxy covers the install download
// seam (m.httpClient.Do in Install): an allowed destination goes through the
// explicit proxy, and an allowlist denial is refused before the proxy is
// contacted. The full Install handler needs server storage, so this exercises
// the same client the download path uses rather than the whole handler.
func TestProviderDownloadUsesConfiguredEgressProxy(t *testing.T) {
	// The download destination is a loopback httptest fixture, which is allowed
	// only in this test binary with the explicit switch.
	t.Setenv("DISCO_ALLOW_LOOPBACK_TEST", "1")

	var recorder egressProxyRecorder
	proxy, _ := newEgressProxyFixture(t, http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		recorder.record(req)
		_, _ = io.WriteString(w, "jar-bytes")
	}))

	var directHits atomic.Int32
	destination := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		directHits.Add(1)
		_, _ = io.WriteString(w, "direct")
	}))
	t.Cleanup(destination.Close)
	origin := "http://" + destination.Listener.Addr().String()

	manager := NewModOnlineManager(nil, logger.New(), nil, nil, ModOnlineOptions{
		ModrinthBaseURL:        origin + "/v2",
		ProviderEgressProxyURL: proxy.URL,
	})

	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, origin+"/data/sodium/versions/1/sodium.jar", nil)
	if err != nil {
		t.Fatalf("build download request: %v", err)
	}
	res, err := manager.httpClient.Do(req)
	if err != nil {
		t.Fatalf("download through proxy: %v", err)
	}
	body, readErr := io.ReadAll(res.Body)
	_ = res.Body.Close()
	if readErr != nil {
		t.Fatalf("read download response: %v", readErr)
	}
	if string(body) != "jar-bytes" {
		t.Fatalf("download body = %q, want the proxy response", body)
	}
	if got := recorder.count(); got != 1 {
		t.Fatalf("proxy saw %d download requests, want exactly 1", got)
	}
	if got := directHits.Load(); got != 0 {
		t.Fatalf("download bypassed the proxy: %d direct destination hits", got)
	}

	var deniedRecorder egressProxyRecorder
	deniedProxy, deniedListener := newEgressProxyFixture(t, http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		deniedRecorder.record(req)
		_, _ = io.WriteString(w, "should-not-happen")
	}))
	deniedManager := NewModOnlineManager(nil, logger.New(), nil, nil, ModOnlineOptions{
		ModrinthBaseURL:        origin + "/v2",
		ProviderEgressProxyURL: deniedProxy.URL,
	})

	// Loopback dials are allowed because the configured origin is loopback, but
	// 127.0.0.2 is not in the fixed host allowlist, so the policy must refuse it
	// before any proxy connection.
	req, err = http.NewRequestWithContext(context.Background(), http.MethodGet, "http://127.0.0.2:9/evil.jar", nil)
	if err != nil {
		t.Fatalf("build denied download request: %v", err)
	}
	if _, err := deniedManager.httpClient.Do(req); err == nil {
		t.Fatal("non-allowlisted download destination was not refused")
	}
	if got := deniedRecorder.count(); got != 0 {
		t.Fatalf("denied destination reached the proxy: %d requests", got)
	}
	if got := deniedListener.accepted.Load(); got != 0 {
		t.Fatalf("denied destination opened %d proxy connections", got)
	}
}
