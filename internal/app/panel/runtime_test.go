// SPDX-License-Identifier: MPL-2.0
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.

package panel

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"carbonmine.dev/panel/internal/config"
	"carbonmine.dev/panel/internal/db"
	"carbonmine.dev/panel/internal/docker"
	"carbonmine.dev/panel/internal/nodestorage"
	"carbonmine.dev/panel/internal/platform/logger"
	"carbonmine.dev/panel/internal/proxy"
	"carbonmine.dev/panel/internal/serverruntime"
)

func runtimeFixture(t *testing.T, onStart http.HandlerFunc) (*bootstrap, *lifecycle) {
	t.Helper()
	daemon := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/_ping":
			w.Header().Set("Api-Version", "1.45")
			w.Header().Set("Ostype", "linux")
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/networks"):
			_, _ = w.Write([]byte(`[{"Name":"carbon-panel-network"}]`))
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/containers/json"):
			_, _ = w.Write([]byte(`[]`))
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/info"):
			_, _ = w.Write([]byte(`{"MemTotal":4294967296}`))
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/containers/boot/json"):
			_, _ = w.Write([]byte(`{"Id":"boot","State":{"Running":false,"Status":"exited"}}`))
		case onStart != nil && r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/containers/boot/start"):
			onStart(w, r)
		default:
			t.Errorf("unexpected Docker request: %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(daemon.Close)
	cfg := &config.Config{}
	cfg.Database.Path = filepath.Join(t.TempDir(), "panel.db")
	cfg.Database.AutoMigrate = true
	store, err := db.NewSQLiteStore(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	log := logger.New()
	client, err := docker.NewClient("tcp://"+strings.TrimPrefix(daemon.URL, "http://"), log)
	if err != nil {
		t.Fatal(err)
	}
	boot := &bootstrap{cfg: cfg, store: store, dockerClient: client, log: log}
	life := &lifecycle{}
	life.deferClose(func() {
		if !boot.poolOwnsClient {
			_ = client.Close()
		}
	})
	t.Cleanup(life.close)
	return boot, life
}

func TestBuildRuntimeRequiresAdmissionBeforeRecovery(t *testing.T) {
	boot, life := runtimeFixture(t, nil)
	if rt, err := buildRuntime(t.Context(), life, boot, nil); err == nil || rt != nil {
		t.Fatal("runtime accepted missing shared admission coordinator")
	}
	if _, isNew, err := boot.store.GetProxyConfig(t.Context()); err != nil || !isNew {
		t.Fatalf("refused build reached proxy config persistence: new=%v err=%v", isNew, err)
	}
}

func TestBuildRuntimeLoadsPersistedProxyBeforeStart(t *testing.T) {
	boot, life := runtimeFixture(t, nil)
	ctx := t.Context()
	if err := boot.store.SaveProxyConfig(ctx, &db.ProxyConfig{Enabled: true, BaseURL: "example.test"}); err != nil {
		t.Fatal(err)
	}
	if err := boot.store.CreateProxyListener(ctx, &db.ProxyListener{ID: "listener", Port: 25566, Enabled: true}); err != nil {
		t.Fatal(err)
	}
	rt, err := buildRuntime(ctx, life, boot, serverruntime.NewAdmissionCoordinator())
	if err != nil {
		t.Fatal(err)
	}
	if !boot.cfg.Proxy.Enabled || boot.cfg.Proxy.BaseURL != "example.test" || boot.cfg.Proxy.ListenPort != 25566 || !boot.dockerClient.GetConfig().ProxyEnabled {
		t.Fatal("persisted settings did not reach proxy and Docker")
	}
	if rt.proxyManager.IsRunning() {
		t.Fatal("proxy opened listeners before runtime start")
	}
	remote := nodestorage.NodeInfo{StorageRoot: filepath.Join(t.TempDir(), "remote-only")}
	if _, err := rt.storageResolver.ForNode(ctx, remote, "server"); !nodestorage.IsUnavailable(err) {
		t.Fatalf("disabled worker image: got %v, want unavailable", err)
	}
}

func TestStartRuntimeOwnsValkeySubscription(t *testing.T) {
	boot, life := runtimeFixture(t, nil)
	listener, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = listener.Close() }()
	boot.cfg.Proxy.ValkeyURL = listener.Addr().String()
	rt, err := buildRuntime(t.Context(), life, boot, serverruntime.NewAdmissionCoordinator())
	if err != nil {
		t.Fatal(err)
	}
	// Mark the boundary with a loopback connection. An eager subscriber
	// would already be queued ahead of it before mandatory wiring finishes.
	marker, err := net.DialTimeout("tcp", boot.cfg.Proxy.ValkeyURL, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = marker.Close() }()
	if err := listener.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	first, err := listener.Accept()
	if err != nil {
		t.Fatal(err)
	}
	_ = first.Close()
	if first.RemoteAddr().String() != marker.LocalAddr().String() {
		t.Fatal("Valkey connected during runtime construction")
	}

	accepted := make(chan net.Conn, 1)
	go func() {
		defer close(accepted)
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		if _, err := io.WriteString(conn, "*3\r\n+subscribe\r\n+"+proxy.ValkeyChannelRoutingEvents+"\r\n:1\r\n"); err != nil {
			_ = conn.Close()
			return
		}
		accepted <- conn
	}()
	startRuntime(t.Context(), life, boot, rt)
	subscription := <-accepted
	if subscription == nil {
		t.Fatal("failed to acknowledge subscription")
	}
	defer func() { _ = subscription.Close() }()
	life.close()
	if err := subscription.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	request, err := io.ReadAll(subscription)
	if err != nil || !strings.Contains(string(request), "SUBSCRIBE") {
		t.Fatalf("expected a subscription followed by EOF: %q, %v", request, err)
	}
}

func TestBootRejectsUnresolvedWorldEndpoint(t *testing.T) {
	boot, life := runtimeFixture(t, func(w http.ResponseWriter, r *http.Request) {
		t.Error("Docker start could recreate the missing world")
		w.WriteHeader(http.StatusNoContent)
	})
	ctx := t.Context()
	if err := boot.store.CreateNode(ctx, &db.Node{ID: "default", Name: "Local", Enabled: true, IsLocal: true, EndpointGeneration: -1}); err != nil {
		t.Fatal(err)
	}
	rt, err := buildRuntime(ctx, life, boot, serverruntime.NewAdmissionCoordinator())
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	held := filepath.Join(root, ".world-library", "old-test", "world", "level.dat")
	if err := os.MkdirAll(filepath.Dir(held), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(held, []byte("retained"), 0600); err != nil {
		t.Fatal(err)
	}
	server := &db.Server{ID: "invalid", NodeID: "default", ContainerID: "boot", Name: "Invalid", Memory: 512, DataPath: root, Status: db.StatusStopped, AutoStart: true}
	if err := boot.store.CreateServer(ctx, server); err != nil {
		t.Fatal(err)
	}
	if err := rt.taskScheduler.StartServerForBoot(ctx, server); err == nil || !strings.Contains(err.Error(), "endpoint generation") {
		t.Fatalf("boot refusal = %v", err)
	}
	if got, err := os.ReadFile(held); err != nil || string(got) != "retained" {
		t.Fatalf("retained world changed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "world")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unexpected live world: %v", err)
	}
}

func TestRuntimeBootAndDeepSleepWakeShareAdmission(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	boot, life := runtimeFixture(t, func(w http.ResponseWriter, r *http.Request) {
		close(entered)
		select {
		case <-release:
			w.WriteHeader(http.StatusNoContent)
		case <-r.Context().Done():
		}
	})
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if err := boot.store.CreateNode(ctx, &db.Node{ID: "node", Name: "Node", IsLocal: true, Enabled: true}); err != nil {
		t.Fatal(err)
	}
	first := &db.Server{ID: "runtime-boot", Name: "Boot", NodeID: "node", ContainerID: "boot", Memory: 3072, Status: db.StatusStopped}
	second := &db.Server{ID: "runtime-wake", Name: "Wake", NodeID: "node", ContainerID: "wake", Memory: 3072, Status: db.StatusDeepSleep}
	for _, server := range []*db.Server{first, second} {
		if err := boot.store.CreateServer(ctx, server); err != nil {
			t.Fatal(err)
		}
	}
	rt, err := buildRuntime(ctx, life, boot, serverruntime.NewAdmissionCoordinator())
	if err != nil {
		t.Fatal(err)
	}

	// Hold the boot entrypoint inside Docker, before it can persist its
	// reservation. A cold wake must wait rather than see an empty node.
	done := make(chan error, 1)
	go func() { done <- rt.taskScheduler.StartServerForBoot(ctx, first) }()
	select {
	case <-entered:
	case err := <-done:
		t.Fatalf("boot did not reach Docker: %v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	waiting, stop := context.WithTimeout(ctx, 500*time.Millisecond)
	wakeErr := rt.deepSleepMgr.WakeServer(waiting, second.ID)
	stop()
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if !errors.Is(wakeErr, context.DeadlineExceeded) || !strings.Contains(wakeErr.Error(), "start admission") {
		t.Fatalf("wake did not wait at admission: %v", wakeErr)
	}
	saved, err := boot.store.GetServer(ctx, first.ID)
	if err != nil || saved.Status != db.StatusStarting || saved.LastStarted == nil {
		t.Fatalf("boot reservation not persisted: server=%+v err=%v", saved, err)
	}
	// Once the gate is released the scheduler's wake preparer must account
	// for the newly persisted start, not dispatch a second container start.
	var refusal *serverruntime.AdmissionError
	if err := rt.deepSleepMgr.WakeServer(ctx, second.ID); !errors.As(err, &refusal) || refusal.Kind != serverruntime.CapacityExceeded {
		t.Fatalf("wake after boot: got %v, want capacity refusal", err)
	}
}
