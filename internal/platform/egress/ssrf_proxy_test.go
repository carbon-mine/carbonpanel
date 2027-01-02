// SPDX-License-Identifier: MPL-2.0
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.

package egress

import (
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// proxyRequestRecorder captures what an httptest proxy actually received.
type proxyRequestRecorder struct {
	mu      sync.Mutex
	targets []string
	hosts   []string
}

func (r *proxyRequestRecorder) record(req *http.Request) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.targets = append(r.targets, req.URL.String())
	r.hosts = append(r.hosts, req.Host)
}

func (r *proxyRequestRecorder) snapshot() (targets, hosts []string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.targets...), append([]string(nil), r.hosts...)
}

func (r *proxyRequestRecorder) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.targets)
}

// acceptingListener counts accepted connections so a refused destination can
// prove the proxy was never contacted, not merely that it sent no response.
type acceptingListener struct {
	net.Listener
	accepted atomic.Int32
}

func (l *acceptingListener) Accept() (net.Conn, error) {
	conn, err := l.Listener.Accept()
	if err == nil {
		l.accepted.Add(1)
	}
	return conn, err
}

func newProxyFixture(t *testing.T, handler http.Handler) (*httptest.Server, *acceptingListener) {
	t.Helper()
	server := httptest.NewUnstartedServer(handler)
	listener := &acceptingListener{Listener: server.Listener}
	server.Listener = listener
	server.Start()
	t.Cleanup(server.Close)
	return server, listener
}

// TestProxyEgressAllowedDestinationGoesThroughProxyOnce proves the opt-in
// constructor sends an allowed public-shaped destination through the configured
// proxy exactly once and returns the proxy's response.
func TestProxyEgressAllowedDestinationGoesThroughProxyOnce(t *testing.T) {
	t.Setenv("DISCO_ALLOW_LOOPBACK_TEST", "")

	var recorder proxyRequestRecorder
	proxy, _ := newProxyFixture(t, http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		recorder.record(req)
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "proxied")
	}))

	client, err := NewSafeHTTPClientForEgressViaProxy(time.Second,
		ProviderEgressPolicy(false, "1.1.1.1"), proxy.URL)
	if err != nil {
		t.Fatalf("explicit proxy constructor refused a loopback proxy endpoint: %v", err)
	}

	resp, err := client.Get("http://1.1.1.1/a.jar")
	if err != nil {
		t.Fatalf("allowed destination through proxy failed: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read proxied response: %v", err)
	}
	if resp.StatusCode != http.StatusOK || string(body) != "proxied" {
		t.Fatalf("unexpected proxy response: status=%d body=%q", resp.StatusCode, body)
	}

	targets, hosts := recorder.snapshot()
	if len(targets) != 1 {
		t.Fatalf("proxy saw %d requests, want exactly 1: %v", len(targets), targets)
	}
	if targets[0] != "http://1.1.1.1/a.jar" || hosts[0] != "1.1.1.1" {
		t.Fatalf("proxy saw target %q host %q, want http://1.1.1.1/a.jar and 1.1.1.1",
			targets[0], hosts[0])
	}
}

// TestProxyEgressTrustsHostnameResolvedProxyEndpoint proves the exemption is
// keyed on the endpoint addresses resolved at construction, not on the
// configured hostname string. ControlContext receives the resolved IP:port, so a
// literal hostname comparison would reject a loopback-resolved endpoint.
func TestProxyEgressTrustsHostnameResolvedProxyEndpoint(t *testing.T) {
	t.Setenv("DISCO_ALLOW_LOOPBACK_TEST", "")

	var recorder proxyRequestRecorder
	proxy, _ := newProxyFixture(t, http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		recorder.record(req)
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "proxied")
	}))

	endpoint, err := url.Parse(proxy.URL)
	if err != nil {
		t.Fatalf("parse fixture proxy URL: %v", err)
	}
	hostnameProxyURL := "http://localhost:" + endpoint.Port()

	client, err := NewSafeHTTPClientForEgressViaProxy(time.Second,
		ProviderEgressPolicy(false, "1.1.1.1"), hostnameProxyURL)
	if err != nil {
		t.Fatalf("hostname proxy endpoint resolving to loopback was refused: %v", err)
	}

	resp, err := client.Get("http://1.1.1.1/a.jar")
	if err != nil {
		t.Fatalf("allowed destination through hostname proxy endpoint failed: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read proxied response: %v", err)
	}
	if resp.StatusCode != http.StatusOK || string(body) != "proxied" {
		t.Fatalf("unexpected proxy response: status=%d body=%q", resp.StatusCode, body)
	}
	if got := recorder.count(); got != 1 {
		t.Fatalf("hostname proxy endpoint saw %d requests, want exactly 1", got)
	}
}

// TestProxyEgressRefusesUnresolvableProxyEndpoint proves an endpoint hostname
// that cannot be resolved fails closed at construction and the error never
// echoes the raw URL or its proxy credentials.
func TestProxyEgressRefusesUnresolvableProxyEndpoint(t *testing.T) {
	t.Setenv("DISCO_ALLOW_LOOPBACK_TEST", "")

	const (
		credentials = "proxy-user:proxy-secret"
		host        = "proxy-endpoint.invalid"
		raw         = "http://" + credentials + "@" + host + ":3128"
	)

	client, err := NewSafeHTTPClientForEgressViaProxy(time.Second,
		ProviderEgressPolicy(false, "1.1.1.1"), raw)
	if client != nil {
		t.Fatal("unresolvable proxy endpoint produced a client")
	}
	if err == nil {
		t.Fatal("unresolvable proxy endpoint was accepted")
	}
	if !errors.Is(err, ErrUnresolvableProxyEndpoint) {
		t.Fatalf("unexpected construction error: %v", err)
	}
	for _, leaked := range []string{credentials, "proxy-secret", "proxy-user", raw, host, "http://"} {
		if strings.Contains(err.Error(), leaked) {
			t.Fatalf("construction error reflected %q: %v", leaked, err)
		}
	}
}

// TestProxyEgressRefusesDeniedDestinationBeforeProxyConnection proves the
// destination policy is applied locally before the proxy is contacted, even
// though the proxy endpoint itself is trusted.
func TestProxyEgressRefusesDeniedDestinationBeforeProxyConnection(t *testing.T) {
	t.Setenv("DISCO_ALLOW_LOOPBACK_TEST", "")

	for _, tc := range []struct {
		name         string
		raw          string
		host         string
		allowPrivate bool
	}{
		{name: "loopback literal", raw: "http://127.0.0.1/a.jar", host: "127.0.0.1", allowPrivate: true},
		{name: "private literal", raw: "http://10.0.0.5/a.jar", host: "10.0.0.5", allowPrivate: false},
		{name: "hostname resolving to loopback", raw: "http://localhost/a.jar", host: "localhost", allowPrivate: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var recorder proxyRequestRecorder
			proxy, listener := newProxyFixture(t, http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				recorder.record(req)
				w.WriteHeader(http.StatusOK)
			}))

			client, err := NewSafeHTTPClientForEgressViaProxy(time.Second,
				ProviderEgressPolicy(tc.allowPrivate, tc.host), proxy.URL)
			if err != nil {
				t.Fatalf("build proxy client: %v", err)
			}

			resp, err := client.Get(tc.raw)
			if resp != nil {
				_ = resp.Body.Close()
				t.Fatal("denied destination returned a response")
			}
			if err == nil {
				t.Fatal("denied destination was accepted")
			}
			if got := recorder.count(); got != 0 {
				t.Fatalf("denied destination reached the proxy: %d requests", got)
			}
			if got := listener.accepted.Load(); got != 0 {
				t.Fatalf("denied destination opened %d proxy connections", got)
			}

			// The proxy selector itself must validate before returning the
			// trusted endpoint, independently of the policy RoundTripper.
			policyTransport, ok := client.Transport.(*egressPolicyTransport)
			if !ok {
				t.Fatalf("unexpected transport type %T", client.Transport)
			}
			base, ok := policyTransport.base.(*http.Transport)
			if !ok {
				t.Fatalf("unexpected base transport type %T", policyTransport.base)
			}
			req, err := http.NewRequest(http.MethodGet, tc.raw, nil)
			if err != nil {
				t.Fatalf("build request: %v", err)
			}
			if endpoint, err := base.Proxy(req); err == nil {
				t.Fatalf("proxy selector returned endpoint %v for a denied destination", endpoint)
			}
		})
	}
}

// TestProxyEgressTrustsLoopbackProxyEndpointSeparately proves the trusted proxy
// endpoint exemption is scoped: the loopback proxy is usable while the same
// loopback address remains a denied destination.
func TestProxyEgressTrustsLoopbackProxyEndpointSeparately(t *testing.T) {
	t.Setenv("DISCO_ALLOW_LOOPBACK_TEST", "")

	var recorder proxyRequestRecorder
	proxy, _ := newProxyFixture(t, http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		recorder.record(req)
		w.WriteHeader(http.StatusOK)
	}))

	client, err := NewSafeHTTPClientForEgressViaProxy(time.Second,
		ProviderEgressPolicy(false, "1.1.1.1"), proxy.URL)
	if err != nil {
		t.Fatalf("loopback proxy endpoint was not trusted: %v", err)
	}
	resp, err := client.Get("http://1.1.1.1/a.jar")
	if err != nil {
		t.Fatalf("allowed destination through the loopback proxy failed: %v", err)
	}
	_ = resp.Body.Close()

	// The proxy's own loopback origin is not an allowed request destination.
	if resp, err := client.Get(proxy.URL + "/direct"); err == nil {
		_ = resp.Body.Close()
		t.Fatal("loopback proxy endpoint was trusted as a destination")
	}
	if got := recorder.count(); got != 1 {
		t.Fatalf("proxy saw %d requests, want only the one allowed destination", got)
	}
}

// TestExistingSSRFClientsIgnoreEnvironmentProxy proves the two existing
// constructors keep Proxy=nil and never honour HTTP_PROXY/HTTPS_PROXY. The
// direct target is in TEST-NET-1, so no real service is contacted.
func TestExistingSSRFClientsIgnoreEnvironmentProxy(t *testing.T) {
	t.Setenv("DISCO_ALLOW_LOOPBACK_TEST", "")

	var recorder proxyRequestRecorder
	fakeProxy, _ := newProxyFixture(t, http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		recorder.record(req)
		w.WriteHeader(http.StatusOK)
	}))

	for _, key := range []string{
		"HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY",
		"http_proxy", "https_proxy", "all_proxy",
	} {
		t.Setenv(key, fakeProxy.URL)
	}
	t.Setenv("NO_PROXY", "")
	t.Setenv("no_proxy", "")

	const target = "http://192.0.2.1/a.jar"

	plain := NewSafeHTTPClient(250*time.Millisecond, false)
	if resp, err := plain.Get(target); err == nil {
		_ = resp.Body.Close()
		t.Fatal("NewSafeHTTPClient used the environment proxy")
	}

	egress := NewSafeHTTPClientForEgress(250*time.Millisecond,
		ProviderEgressPolicy(false, "192.0.2.1"))
	if resp, err := egress.Get(target); err == nil {
		_ = resp.Body.Close()
		t.Fatal("NewSafeHTTPClientForEgress used the environment proxy")
	}

	if got := recorder.count(); got != 0 {
		t.Fatalf("environment proxy received %d requests from an SSRF-safe client", got)
	}
}

// TestProxyEgressRevalidatesRedirectToPrivateDestination proves the existing
// CheckRedirect policy path still fences redirects on the proxy client.
func TestProxyEgressRevalidatesRedirectToPrivateDestination(t *testing.T) {
	t.Setenv("DISCO_ALLOW_LOOPBACK_TEST", "")

	var recorder proxyRequestRecorder
	proxy, _ := newProxyFixture(t, http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		recorder.record(req)
		http.Redirect(w, req, "http://10.0.0.5/secret", http.StatusFound)
	}))

	client, err := NewSafeHTTPClientForEgressViaProxy(time.Second,
		ProviderEgressPolicy(false, "1.1.1.1"), proxy.URL)
	if err != nil {
		t.Fatalf("build proxy client: %v", err)
	}

	resp, err := client.Get("http://1.1.1.1/start")
	if resp != nil {
		// net/http returns the unfollowed redirect response alongside the
		// CheckRedirect error, with its body already closed.
		_ = resp.Body.Close()
	}
	if err == nil {
		t.Fatal("redirect to a private destination was followed")
	}
	if !strings.Contains(err.Error(), "egress policy") {
		t.Fatalf("redirect was not refused by the egress policy: %v", err)
	}
	if got := recorder.count(); got != 1 {
		t.Fatalf("proxy saw %d requests, want only the refused initial request", got)
	}
}
