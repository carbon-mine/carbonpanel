// SPDX-License-Identifier: MPL-2.0
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.

package panel

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"carbonmine.dev/panel/internal/config"
	storage "carbonmine.dev/panel/internal/db"
	"carbonmine.dev/panel/internal/docker"
	"carbonmine.dev/panel/internal/platform/logger"
	"carbonmine.dev/panel/internal/serverruntime"
	"gorm.io/gorm"
)

func TestBindTransportUnwindsPanelOnNodeControlConflict(t *testing.T) {
	probe, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := probe.Addr().String()
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		t.Fatal(err)
	}
	if err := probe.Close(); err != nil {
		t.Fatal(err)
	}
	// Force the second bind to collide with the first, not an unrelated service.
	cfg := &config.Config{
		Server:      config.ServerConfig{Host: host, Port: port},
		NodeControl: config.NodeControlConfig{Enabled: true, ListenAddr: addr},
	}
	var life lifecycle
	listeners, err := bindTransport(t.Context(), &life, cfg)
	life.close()
	if listeners != nil || err == nil || !strings.Contains(err.Error(), "bind node control listener") {
		t.Fatalf("expected node bind refusal, got %v, %v", listeners, err)
	}
	cfg.NodeControl.Enabled = false
	listeners, err = bindTransport(t.Context(), &life, cfg)
	defer life.close()
	if err != nil {
		t.Fatalf("panel address not released after failed startup: %v", err)
	}
	if listeners.node != nil {
		t.Fatal("disabled node control still bound a socket")
	}
	if err := listeners.prepare(nil); err == nil {
		t.Fatal("accepted a missing panel RPC handler")
	}
}

type transportTestListener struct {
	net.Listener
	acceptError error
	closes      int
}

func (l *transportTestListener) Accept() (net.Conn, error) {
	if l.acceptError != nil {
		return nil, l.acceptError
	}
	return l.Listener.Accept()
}

func (l *transportTestListener) Close() error {
	l.closes++
	return l.Listener.Close()
}

type nodeFailureLog chan struct{}

func (l nodeFailureLog) Write(p []byte) (int, error) {
	if strings.Contains(string(p), "node accept failed") {
		close(l)
	}
	return len(p), nil
}

func shutdownDockerHost(t *testing.T, handler http.HandlerFunc) string {
	t.Helper()
	daemon := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/_ping" {
			w.Header().Set("Api-Version", "1.45")
			w.Header().Set("Ostype", "linux")
			return
		}
		handler(w, r)
	}))
	t.Cleanup(daemon.Close)
	return "tcp://" + strings.TrimPrefix(daemon.URL, "http://")
}

func shutdownDocker(t *testing.T, handler http.HandlerFunc) *docker.Client {
	t.Helper()
	cli, err := docker.NewClient(shutdownDockerHost(t, handler), logger.New(), docker.ClientConfig{InstallationID: "ours"})
	if err != nil {
		t.Fatal(err)
	}
	return cli // ownership transfers to the runtime pool
}

func TestTransportStopsAcceptedBootAfterCancellation(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	boot, life := runtimeFixture(t, nil)
	boot.cfg.Server.Host, boot.cfg.Server.Port = "127.0.0.1", "0"
	listeners, err := bindTransport(ctx, life, boot.cfg)
	if err != nil {
		t.Fatal(err)
	}
	listeners.panel.server.Handler = http.NotFoundHandler()
	rt, err := buildRuntime(ctx, life, boot, serverruntime.NewAdmissionCoordinator())
	if err != nil {
		t.Fatal(err)
	}
	var running, joined, stopped atomic.Bool
	remote := shutdownDocker(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/info"):
			_, _ = io.WriteString(w, `{"MemTotal":4294967296}`)
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/containers/accepted/json"):
			if !running.Load() {
				_, _ = io.WriteString(w, `{"Id":"accepted","State":{"Status":"exited"}}`)
				return
			}
			if !joined.Load() {
				t.Error("shutdown inspected the container before joining boot")
			}
			_, _ = io.WriteString(w, `{"Id":"accepted","Config":{"Labels":{"carbon-panel.managed":"true","carbon-panel.server.id":"boot","carbon-panel.installation":"ours"}},"State":{"Running":true,"Status":"running","Health":{"Status":"starting"}}}`)
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/containers/accepted/start") && running.CompareAndSwap(false, true):
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/containers/accepted/exec") && running.Load():
			http.Error(w, "RCON not ready", http.StatusConflict)
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/containers/accepted/stop") && running.CompareAndSwap(true, false):
			stopped.Store(true)
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Errorf("unexpected remote request: %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	})
	rt.clientPool.RegisterClient("remote", remote)
	if err := boot.store.CreateNode(ctx, &storage.Node{ID: "remote", Name: "Remote", Host: remote.GetDockerClient().DaemonHost(), Enabled: true}); err != nil {
		t.Fatal(err)
	}
	server := &storage.Server{ID: "boot", Name: "Boot", NodeID: "remote", ContainerID: "accepted", Status: storage.StatusStopped, AutoStart: true, Memory: 1024}
	if err := boot.store.CreateServer(ctx, server); err != nil {
		t.Fatal(err)
	}

	var producers lifecycle
	producerCtx, stop := context.WithCancel(ctx)
	defer stop()
	// Interrupt after Docker accepts the start, before the status transaction.
	// Only the producer is canceled: the bounded settlement must still commit.
	if err := boot.store.DB().Callback().Update().Before("gorm:begin_transaction").Register("test:interrupt_boot", func(tx *gorm.DB) {
		fields, ok := tx.Statement.Dest.(map[string]any)
		if ok && fields["status"] == storage.StatusStarting {
			listeners.quit <- os.Interrupt
			<-producerCtx.Done()
		}
	}); err != nil {
		t.Fatal(err)
	}
	startBootServers(producerCtx, &producers, boot, rt, nil)
	err = listeners.serve(ctx, boot.log, boot.store, rt.clientPool, func(orderly bool) {
		rt.taskScheduler.BeginShutdown()
		stop()
		producers.close()
		joined.Store(orderly)
	}, func() {}, func() {})
	if err != nil {
		t.Fatal(err)
	}
	saved, err := boot.store.GetServer(ctx, server.ID)
	if err != nil || saved.Status != storage.StatusStarting || saved.LastStarted == nil {
		t.Fatalf("boot settlement = %+v, %v", saved, err)
	}
	if !joined.Load() || !stopped.Load() || running.Load() {
		t.Fatalf("accepted boot after interrupt: joined=%t stopped=%t running=%t", joined.Load(), stopped.Load(), running.Load())
	}
}

func TestStopManagedContainersRequiresActiveOwner(t *testing.T) {
	// A missing endpoint must not even negotiate with the SDK's default host.
	unexpected := func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("unexpected Docker request: %s %s", r.Method, r.URL.Path)
		http.NotFound(w, r)
	}
	fallback := httptest.NewServer(http.HandlerFunc(unexpected))
	defer fallback.Close()
	t.Setenv("DOCKER_HOST", "tcp://"+strings.TrimPrefix(fallback.URL, "http://"))
	boot, _ := runtimeFixture(t, nil)
	pool := docker.NewClientPool(boot.store, shutdownDocker(t, unexpected), boot.log)
	defer func() { _ = pool.Close() }()

	var inspected sync.Map
	var stopped atomic.Bool
	host := shutdownDockerHost(t, func(w http.ResponseWriter, r *http.Request) {
		// A cold shutdown lookup verifies the daemon, but must not set up networks.
		switch {
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/info"):
			_, _ = io.WriteString(w, `{"ID":"remote-daemon"}`)
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/json"):
			_, path, ok := strings.Cut(r.URL.Path, "/containers/")
			id := strings.TrimSuffix(path, "/json")
			if !ok || !docker.ServerTransitionInFlight(id) {
				t.Errorf("inspection without server transition: %s", r.URL.Path)
			}
			inspected.Store(id, true)
			serverID, owner, managed, status, running := id, "ours", "true", "running", true
			switch id {
			case "running":
			case "foreign":
				owner = "theirs"
			case "unmanaged":
				managed = "false"
			case "wrong-server":
				serverID = "different"
			case "short-id":
				id += "-full"
			case "failed-start":
				status, running = "exited", false
			case "inconsistent":
				running = false
			case "paused":
				status = "paused"
			case "unavailable":
				http.Error(w, "inspection failed", http.StatusServiceUnavailable)
				return
			default:
				unexpected(w, r)
				return
			}
			_, _ = fmt.Fprintf(w, `{"Id":%q,"Config":{"Labels":{"carbon-panel.managed":%q,"carbon-panel.server.id":%q,"carbon-panel.installation":%q}},"State":{"Running":%t,"Status":%q}}`, id, managed, serverID, owner, running, status)
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/containers/running/exec"):
			http.Error(w, "RCON disabled", http.StatusConflict)
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/containers/running/stop") && stopped.CompareAndSwap(false, true):
			w.WriteHeader(http.StatusNoContent)
		default:
			unexpected(w, r)
		}
	})
	for _, node := range []storage.Node{
		{ID: "remote", Name: "Remote", Host: host, DaemonID: "remote-daemon"},
		{ID: "blank", Name: "Blank", Host: "  "},
		{ID: "empty", Name: "Empty"},
	} {
		if err := boot.store.CreateNode(t.Context(), &node); err != nil {
			t.Fatal(err)
		}
	}
	servers := []storage.Server{
		{ID: "blank", NodeID: "blank", ContainerID: "blank", Status: storage.StatusStarting},
		{ID: "empty", NodeID: "empty", ContainerID: "empty", Status: storage.StatusRunning},
		{ID: "unknown", NodeID: "missing", ContainerID: "unknown", Status: storage.StatusStarting},
		{ID: "detached", NodeID: "remote", ContainerID: "detached", Status: storage.StatusStarting, Detached: true},
		{ID: "error", NodeID: "remote", ContainerID: "error", Status: storage.StatusError},
		{ID: "missing-id", NodeID: "remote", Status: storage.StatusStarting},
		{ID: "running", NodeID: "remote", ContainerID: "running", Status: storage.StatusRunning},
	}
	invalid := []string{"foreign", "unmanaged", "wrong-server", "short-id", "failed-start", "inconsistent", "paused", "unavailable"}
	for _, id := range invalid {
		servers = append(servers, storage.Server{ID: id, NodeID: "remote", ContainerID: id, Status: storage.StatusStarting})
	}
	if err := boot.store.DB().Create(&servers).Error; err != nil {
		t.Fatal(err)
	}
	// Time the shutdown itself, not fixture migrations or inserts.
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	// A detach completed after ListServers but before the transition claim.
	stale := &storage.Server{ID: "detached", NodeID: "remote", ContainerID: "detached", Status: storage.StatusStarting}
	if err := stopManagedContainer(ctx, boot.log, boot.store, pool, stale); err == nil {
		t.Error("stale snapshot authorized shutdown after detach")
	}
	stopManagedContainers(ctx, boot.log, boot.store, pool)
	if !stopped.Load() {
		t.Error("running remote server not stopped")
	}
	for _, id := range append(invalid, "running") {
		if _, ok := inspected.Load(id); !ok || docker.ServerTransitionInFlight(id) {
			t.Errorf("%s: missing inspection or leaked transition", id)
		}
	}
}

func TestTransportHandsInterruptFromRecoveryToServing(t *testing.T) {
	for _, duringRecovery := range []bool{true, false} {
		var life lifecycle
		tr := &transport{quit: make(chan os.Signal, 1)}
		ctx, finish := tr.watchStartup(t.Context(), &life)
		if duringRecovery {
			tr.quit <- os.Interrupt
			select {
			case <-ctx.Done():
			case <-time.After(3 * time.Second):
				t.Fatal("recovery ignored interrupt")
			}
			finish()
		} else {
			finish()
			tr.quit <- os.Interrupt
			select {
			case <-tr.quit:
			default:
				t.Fatal("startup stole serving signal")
			}
			if ctx.Err() != nil {
				t.Fatal("callback context cancelled at handoff")
			}
		}
		life.close()
		if ctx.Err() == nil {
			t.Fatal("startup context outlived dependencies")
		}
	}
}

func TestTransportServeShutdown(t *testing.T) {
	for _, tc := range []string{"interrupt", "cancel", "panel failure", "node failure"} {
		t.Run(tc, func(t *testing.T) {
			var life lifecycle
			cfg := &config.Config{
				Server:      config.ServerConfig{Host: "127.0.0.1", Port: "0"},
				NodeControl: config.NodeControlConfig{Enabled: tc == "node failure", ListenAddr: "127.0.0.1:0"},
			}
			cfg.Database.Path = filepath.Join(t.TempDir(), "panel.db")
			cfg.Database.AutoMigrate = true
			store, err := storage.NewSQLiteStore(cfg)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = store.Close() }()
			servers := []storage.Server{
				{ID: "running", ContainerID: "managed", Status: storage.StatusRunning},
				{ID: "detached", ContainerID: "detached", Detached: true, Status: storage.StatusRunning},
				{ID: "stopped", ContainerID: "stopped", Status: storage.StatusStopped},
			}
			if tc == "interrupt" {
				servers[0].Status = storage.StatusStopped
			}
			if tc == "cancel" || tc == "panel failure" {
				servers = append(servers, storage.Server{ID: "starting", ContainerID: "starting", Status: storage.StatusStarting})
			}
			if err := store.DB().Create(&servers).Error; err != nil {
				t.Fatal(err)
			}
			listeners, err := bindTransport(t.Context(), &life, cfg)
			if err != nil {
				t.Fatal(err)
			}
			defer life.close()
			rpcClosing := make(chan struct{})
			panel := &transportTestListener{Listener: listeners.panel.listener}
			listeners.panel.listener = panel
			listeners.panel.server.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if tc == "interrupt" {
					// An admitted start settles after the listener fence. The final scan
					// must observe this write, not the old stopped row.
					listeners.quit <- os.Interrupt
					select {
					case <-rpcClosing:
					case <-r.Context().Done():
						return
					}
					if err := store.UpdateServerFields(r.Context(), "running", map[string]any{"status": storage.StatusStarting}); err != nil {
						t.Error(err)
					}
				}
				w.WriteHeader(http.StatusNoContent)
			})
			log := logger.New()
			nodeFailed := make(nodeFailureLog)
			var node *transportTestListener
			var wantErr error
			switch tc {
			case "cancel":
				wantErr = context.Canceled
			case "panel failure":
				wantErr = errors.New("panel accept failed")
				panel.acceptError = wantErr
			case "node failure":
				log.SetOutput(nodeFailed)
				node = &transportTestListener{Listener: listeners.node.listener, acceptError: errors.New("node accept failed")}
				listeners.node.listener = node
				listeners.node.server.Handler = http.NotFoundHandler()
			}

			var mu sync.Mutex
			var order []string
			trace := func(step string) {
				mu.Lock()
				defer mu.Unlock()
				order = append(order, step)
			}
			local := shutdownDocker(t, func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/containers/managed/json"):
					trace("inspect:managed")
					_, _ = io.WriteString(w, `{"Id":"managed","Config":{"Labels":{"carbon-panel.managed":"true","carbon-panel.server.id":"running"}},"State":{"Running":true,"Status":"running"}}`)
				case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/containers/managed/exec"):
					http.Error(w, "RCON disabled", http.StatusConflict)
				case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/containers/managed/stop"):
					trace("stop:managed")
					w.WriteHeader(http.StatusNoContent)
				default:
					t.Errorf("unexpected shutdown request: %s %s", r.Method, r.URL.Path)
					http.NotFound(w, r)
				}
			})
			pool := docker.NewClientPool(store, local, log)
			defer func() { _ = pool.Close() }()
			// Start the watchdog after the fake daemon and pool are ready. Setup
			// time must not turn a listener failure into parent cancellation.
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			done := make(chan error, 1)
			go func() {
				done <- listeners.serve(ctx, log, store, pool, func(orderly bool) {
					for _, b := range []*boundServer{listeners.panel, listeners.node} {
						if b == nil {
							continue
						}
						w := httptest.NewRecorder()
						b.server.Handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/", nil))
						if w.Code != http.StatusServiceUnavailable {
							t.Errorf("%s shutdown response = %d, want 503", b.server.Addr, w.Code)
						}
					}
					if orderly {
						trace("orderly")
					} else {
						trace("failure")
					}
				}, func() { trace("rpc"); close(rpcClosing) }, func() { trace("joined") })
			}()
			if node != nil {
				// A successful request before the failed Serve result is processed
				// would not prove the primary survived the optional listener loss.
				select {
				case <-nodeFailed:
				case err := <-done:
					t.Fatalf("panel exited instead of logging node failure: %v", err)
				}
			}
			if tc != "panel failure" {
				client := &http.Client{Timeout: 3 * time.Second}
				resp, err := client.Get("http://" + panel.Addr().String())
				if err != nil {
					t.Error(err)
				} else {
					_ = resp.Body.Close()
					if resp.StatusCode != http.StatusNoContent {
						t.Errorf("panel response: %s", resp.Status)
					}
				}
				if tc == "cancel" {
					cancel()
				} else if tc != "interrupt" {
					listeners.quit <- os.Interrupt
				}
			}
			err = <-done
			life.close()
			if !errors.Is(err, wantErr) || ctx.Err() == context.DeadlineExceeded {
				t.Fatalf("serve returned %v (context %v), want %v", err, ctx.Err(), wantErr)
			}
			wantOrder := "failure rpc joined"
			if tc == "interrupt" || tc == "node failure" {
				wantOrder = "orderly rpc joined inspect:managed stop:managed"
			}
			mu.Lock()
			gotOrder := strings.Join(order, " ")
			mu.Unlock()
			if gotOrder != wantOrder {
				t.Errorf("shutdown order: %q, want %q", gotOrder, wantOrder)
			}
			if panel.closes != 1 {
				t.Errorf("panel listener closed %d times", panel.closes)
			}
			if node != nil && node.closes != 1 {
				t.Errorf("node listener closed %d times", node.closes)
			}
		})
	}
}

// A single in-memory connection keeps net/http and the handler barrier inside
// the synctest bubble, including the forced connection close on timeout.
type transportPipeListener struct {
	conn   net.Conn
	closed chan struct{}
}

func (l *transportPipeListener) Accept() (net.Conn, error) {
	if l.conn != nil {
		c := l.conn
		l.conn = nil
		return c, nil
	}
	<-l.closed
	return nil, net.ErrClosed
}

func (l *transportPipeListener) Close() error {
	close(l.closed)
	return nil
}

func (l *transportPipeListener) Addr() net.Addr { return &net.TCPAddr{} }

func TestStartupInterruptReachesSchedulerRecovery(t *testing.T) {
	boot, life := runtimeFixture(t, nil)
	boot.cfg.Docker.SyncInterval = 30
	boot.cfg.Server.Host, boot.cfg.Server.Port = "127.0.0.1", "0"
	boot.cfg.Storage.DataDir, boot.cfg.Storage.TempDir = t.TempDir(), t.TempDir()
	boot.cfg.Auth.AllowNoAuth = true
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	interrupts := make(chan os.Signal, 1)
	var entered atomic.Bool
	if err := boot.store.DB().Callback().Update().Before("gorm:update").Register("test:interrupt-orphans", func(tx *gorm.DB) {
		if tx.Statement.Table != "task_executions" || !entered.CompareAndSwap(false, true) {
			return
		}
		interrupts <- os.Interrupt
		select {
		case <-tx.Statement.Context.Done():
		case <-time.After(3 * time.Second):
			t.Error("interrupt not delivered during scheduler recovery")
			cancel()
		}
	}); err != nil {
		t.Fatal(err)
	}
	err := servePanel(ctx, life, boot, interrupts)
	if !entered.Load() || !errors.Is(err, context.Canceled) {
		t.Fatalf("orphan recovery entered=%v, startup error=%v", entered.Load(), err)
	}
	for _, line := range boot.log.GetRecentLogs() {
		if strings.Contains(line, "Task scheduler started") || strings.Contains(line, "Starting Carbon Panel on") {
			t.Fatal("cancelled startup continued into serving")
		}
	}
}

func TestStartupCancelsOIDCDiscovery(t *testing.T) {
	boot, life := runtimeFixture(t, nil)
	boot.cfg.Server.Host, boot.cfg.Server.Port = "127.0.0.1", "0"
	boot.cfg.Storage.DataDir, boot.cfg.Storage.TempDir = t.TempDir(), t.TempDir()
	boot.cfg.Auth.AllowNoAuth = true
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var entered atomic.Bool
	issuer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		entered.Store(true)
		cancel()
		select {
		case <-r.Context().Done():
		case <-time.After(5 * time.Second):
			t.Error("discovery did not observe startup cancellation")
		}
	}))
	defer issuer.Close()
	boot.cfg.Auth.OIDC.Enabled = true
	boot.cfg.Auth.OIDC.IssuerURI = issuer.URL
	err := servePanel(ctx, life, boot, nil)
	if !entered.Load() || !errors.Is(err, context.Canceled) {
		t.Fatalf("discovery entered=%v, startup error=%v", entered.Load(), err)
	}
}

func TestTransportForcedDrainWaitsForHandler(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		client, server := net.Pipe()
		defer func() { _ = client.Close() }()
		entered := make(chan struct{})
		release := make(chan struct{})
		interrupted := make(chan struct{})
		b := &boundServer{
			interruptJobs: func() { close(interrupted) },
			listener:      &transportPipeListener{conn: server, closed: make(chan struct{})},
			server: &http.Server{Handler: http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
				close(entered)
				<-interrupted
				<-release // Local work can continue after connection closure.
			})},
		}
		served := make(chan error, 1)
		b.start(served)
		if _, err := io.WriteString(client, "GET / HTTP/1.1\r\nHost: panel\r\n\r\n"); err != nil {
			t.Fatal(err)
		}
		<-entered
		b.stopAdmission()
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		if err := client.SetReadDeadline(time.Now().Add(2 * time.Second)); err != nil {
			t.Fatal(err)
		}
		drained := make(chan error, 1)
		go func() { drained <- b.drain(ctx) }()
		<-ctx.Done()
		synctest.Wait()
		select {
		case <-interrupted:
		default:
			t.Fatal("forced drain never interrupted service I/O")
		}
		if err := <-served; err != nil {
			t.Errorf("serve: %v", err)
		}
		if _, err := client.Read(make([]byte, 1)); !errors.Is(err, io.EOF) {
			t.Errorf("connection not forcibly closed: %v", err)
		}
		if len(drained) != 0 {
			t.Error("drain released dependencies while a handler was still running")
		}
		close(release)
		if err := <-drained; !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("drain error = %v, want deadline exceeded", err)
		}
	})
}
