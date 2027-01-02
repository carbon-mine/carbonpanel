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
	"testing/synctest"
	"time"

	"carbonmine.dev/panel/internal/config"
	storage "carbonmine.dev/panel/internal/db"
	"carbonmine.dev/panel/internal/platform/logger"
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

type transportShutdownTrace struct{ order string }

func (s *transportShutdownTrace) StopContainer(_ context.Context, id string) (bool, error) {
	s.order += "stop:" + id + " "
	return true, nil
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
			store, err := storage.NewSQLiteStore(cfg)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = store.Close() }()
			if err := store.DB().AutoMigrate(&storage.Server{}); err != nil {
				t.Fatal(err)
			}
			servers := []storage.Server{
				{ID: "running", ContainerID: "managed", Status: storage.StatusRunning},
				{ID: "detached", ContainerID: "detached", Detached: true, Status: storage.StatusRunning},
				{ID: "stopped", ContainerID: "stopped", Status: storage.StatusStopped},
			}
			if err := store.DB().Create(&servers).Error; err != nil {
				t.Fatal(err)
			}
			listeners, err := bindTransport(t.Context(), &life, cfg)
			if err != nil {
				t.Fatal(err)
			}
			defer life.close()
			panel := &transportTestListener{Listener: listeners.panel.listener}
			listeners.panel.listener = panel
			listeners.panel.server.Handler = http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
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

			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			var trace transportShutdownTrace
			done := make(chan error, 1)
			go func() {
				done <- listeners.serve(ctx, log, store, &trace, func(orderly bool) {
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
						trace.order += "orderly "
					} else {
						trace.order += "failure "
					}
				}, func() { trace.order += "rpc" })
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
				} else {
					listeners.quit <- os.Interrupt
				}
			}
			err = <-done
			life.close()
			if !errors.Is(err, wantErr) || ctx.Err() == context.DeadlineExceeded {
				t.Fatalf("serve returned %v (context %v), want %v", err, ctx.Err(), wantErr)
			}
			wantOrder := "failure rpc"
			if tc == "interrupt" || tc == "node failure" {
				wantOrder = "orderly stop:managed rpc"
			}
			if trace.order != wantOrder {
				t.Errorf("shutdown order: %q, want %q", trace.order, wantOrder)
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

func TestTransportForcedDrainWaitsForHandler(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		client, server := net.Pipe()
		defer func() { _ = client.Close() }()
		entered := make(chan struct{})
		release := make(chan struct{})
		b := &boundServer{
			listener: &transportPipeListener{conn: server, closed: make(chan struct{})},
			server: &http.Server{Handler: http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
				close(entered)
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
