// SPDX-License-Identifier: MPL-2.0
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.

package panel

import (
	"context"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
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
	if err := listeners.prepare(t.Context(), nil); err == nil {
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
			var node *transportTestListener
			var wantErr error
			switch tc {
			case "cancel":
				wantErr = context.Canceled
			case "panel failure":
				wantErr = errors.New("panel accept failed")
				panel.acceptError = wantErr
			case "node failure":
				wantErr = errors.New("node accept failed")
				node = &transportTestListener{Listener: listeners.node.listener, acceptError: wantErr}
				listeners.node.listener = node
			}

			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			var trace transportShutdownTrace
			done := make(chan error, 1)
			go func() {
				done <- listeners.serve(ctx, logger.New(), store, &trace, func(orderly bool) {
					if orderly {
						trace.order += "orderly "
					} else {
						trace.order += "failure "
					}
				}, func() { trace.order += "rpc" })
			}()
			if tc == "interrupt" || tc == "cancel" {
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
				if tc == "interrupt" {
					listeners.quit <- os.Interrupt
				} else {
					cancel()
				}
			}
			err = <-done
			life.close()
			if !errors.Is(err, wantErr) || ctx.Err() == context.DeadlineExceeded {
				t.Fatalf("serve returned %v (context %v), want %v", err, ctx.Err(), wantErr)
			}
			wantOrder := "failure rpc"
			if tc == "interrupt" {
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
