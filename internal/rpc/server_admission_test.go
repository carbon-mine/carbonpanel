// SPDX-License-Identifier: MPL-2.0
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.

package rpc

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"carbonmine.dev/panel/gen/go/carbonpanel/v1/carbonpanelv1connect"
	"carbonmine.dev/panel/internal/command"
	"carbonmine.dev/panel/internal/config"
	"carbonmine.dev/panel/internal/db"
	"carbonmine.dev/panel/internal/docker"
	"carbonmine.dev/panel/internal/events"
	"carbonmine.dev/panel/internal/metrics"
	"carbonmine.dev/panel/internal/module"
	"carbonmine.dev/panel/internal/nodestorage"
	"carbonmine.dev/panel/internal/platform/logger"
	"carbonmine.dev/panel/internal/proxy"
	"carbonmine.dev/panel/internal/scheduler"
	"carbonmine.dev/panel/internal/serverruntime"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func newRPCServerFixture(t *testing.T, store *db.Store, daemon http.Handler, admission *serverruntime.AdmissionCoordinator) (*Server, error) {
	t.Helper()
	return newRPCServerFixtureWithAuth(t, store, daemon, admission, config.AuthConfig{AllowNoAuth: true})
}

func newRPCServerFixtureWithAuth(t *testing.T, store *db.Store, daemon http.Handler, admission *serverruntime.AdmissionCoordinator, authConfig config.AuthConfig) (*Server, error) {
	t.Helper()
	api := httptest.NewServer(daemon)
	t.Cleanup(api.Close)
	log := logger.New()
	cfg := &config.Config{
		Storage: config.StorageConfig{DataDir: t.TempDir(), TempDir: t.TempDir()},
		Auth:    authConfig,
	}
	cfg.Upload.SessionTTL = 10
	cfg.Docker.Host = "tcp://" + strings.TrimPrefix(api.URL, "http://")
	cli, err := docker.NewClient(cfg.Docker.Host, log)
	require.NoError(t, err)
	pool := docker.NewClientPool(store, cli, log)
	t.Cleanup(func() { _ = pool.Close() })
	sender := command.NewSender(store, cfg, cli, pool)
	router := proxy.NewManager(store, cfg, log, cli.GetDockerClient())
	t.Cleanup(func() { _ = router.Stop() })
	bus := events.NewBus(log)
	collector := metrics.NewCollectorWithPool(store, cli, pool, sender, cfg, bus, log)
	resolver := nodestorage.NewResolver(nil)
	sched := scheduler.NewScheduler(store, cli, sender, cfg, collector, log, scheduler.Config{Admission: admission, StorageResolver: resolver})
	modules := module.NewManagerWithPool(store, cli, pool, sender, cfg, router, log)
	s, err := NewServer(t.Context(), store, cli, sender, cfg, router, sched, collector, modules, bus, log, pool, docker.NewPlacementEngine(store), resolver, admission)
	if s != nil {
		t.Cleanup(s.Close)
	}
	return s, err
}

func TestNewServerRejectsIncompleteWiringAndAuthFailure(t *testing.T) {
	store := newTestStore(t)
	s, err := newRPCServerFixture(t, store, http.NotFoundHandler(), nil)
	require.ErrorContains(t, err, "admission coordinator")
	require.Nil(t, s)
	_, err = store.GetSystemSetting(t.Context(), "jwt_secret")
	require.ErrorIs(t, err, gorm.ErrRecordNotFound, "validation must precede authentication setup")

	require.NoError(t, store.SetSystemSetting(t.Context(), "jwt_secret", "not-hex"))
	s, err = newRPCServerFixture(t, store, http.NotFoundHandler(), serverruntime.NewAdmissionCoordinator())
	require.ErrorContains(t, err, "initialize auth manager")
	require.Nil(t, s)
	stored, err := store.GetSystemSetting(t.Context(), "jwt_secret")
	require.NoError(t, err)
	require.Equal(t, "not-hex", stored)
}

func TestServerCloseReleasesTransferSessionsAfterDrain(t *testing.T) {
	s, err := newRPCServerFixture(t, newTestStore(t), http.NotFoundHandler(), serverruntime.NewAdmissionCoordinator())
	require.NoError(t, err)
	require.NoError(t, s.Start(t.Context()))
	u, err := s.uploadManager.InitSession("fixture.zip", 16, 16)
	require.NoError(t, err)
	temp := filepath.Join(s.config.Storage.TempDir, "download.zip")
	require.NoError(t, os.WriteFile(temp, []byte("fixture"), 0o600))
	s.downloadManager.InitSession(temp, "download.zip", 7, true)
	s.Shutdown()
	require.FileExists(t, u.TempPath)
	require.FileExists(t, temp)
	s.Close()
	require.NoFileExists(t, u.TempPath)
	require.NoFileExists(t, temp)
}

func TestNewServerSharesAdmissionAcrossMountedRPCs(t *testing.T) {
	ctx := t.Context()
	store := newTestStore(t)
	require.NoError(t, store.CreateNode(ctx, &db.Node{ID: "local", Name: "local", IsLocal: true, Enabled: true, Status: db.NodeStatusOnline}))
	for i, id := range []string{"holder", "route", "config"} {
		server := &db.Server{ID: id, Name: id, NodeID: "local", ContainerID: "container-" + id,
			Port: 25565 + i, Memory: 1024, DataPath: t.TempDir(), Status: db.StatusStopped}
		if id == "route" {
			server.ProxyHostname = "old.example"
		}
		require.NoError(t, store.CreateServer(ctx, server))
	}
	entered, resume := make(chan struct{}), make(chan struct{})
	daemon := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/_ping":
			w.Header().Set("Api-Version", "1.45")
			w.Header().Set("Ostype", "linux")
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/info"):
			_, _ = w.Write([]byte(`{"MemTotal":4294967296}`))
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/containers/container-holder/start"):
			close(entered)
			select {
			case <-resume:
				w.WriteHeader(http.StatusNoContent)
			case <-r.Context().Done():
			}
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/containers/container-config/json"):
			_, _ = w.Write([]byte(`{"Id":"container-config","State":{"Status":"exited"}}`))
		default:
			// A recreation timeout can also map to a deadline response. No
			// Docker preflight beyond confirming the stop is allowed while
			// the gate is held, including image inspection or a pull.
			select {
			case <-resume: // The holder can now tail its container logs.
			default:
				t.Errorf("unexpected Docker call while start held: %s %s", r.Method, r.URL.Path)
			}
			http.NotFound(w, r)
		}
	})
	gate := serverruntime.NewAdmissionCoordinator()
	s, err := newRPCServerFixture(t, store, daemon, gate)
	require.NoError(t, err)
	require.NoError(t, s.Start(t.Context()))
	call := func(ctx context.Context, procedure, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequestWithContext(ctx, http.MethodPost, procedure, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		return w
	}
	for _, procedure := range []string{carbonpanelv1connect.ServerServicePauseServerProcedure, carbonpanelv1connect.ServerServiceDeepSleepServerProcedure} {
		w := call(ctx, procedure, `{"id":"holder"}`)
		require.Equal(t, http.StatusServiceUnavailable, w.Code, w.Body.String())
		require.Contains(t, w.Body.String(), "not configured")
	}

	// Wait for a real StartServer to hold the node gate inside Docker. The
	// other servers have distinct lifecycle locks but share that same node.
	done := make(chan struct{})
	var started *httptest.ResponseRecorder
	go func() {
		defer close(done)
		started = call(ctx, carbonpanelv1connect.ServerServiceStartServerProcedure, `{"id":"holder"}`)
	}()
	finish := sync.OnceFunc(func() {
		close(resume)
		select {
		case <-done:
			s.logStreamer.StopStreaming("container-holder")
		case <-time.After(10 * time.Second):
			t.Fatal("start did not finish after Docker resumed")
		}
	})
	defer finish()
	select {
	case <-entered:
	case <-done:
		t.Fatalf("start did not reach Docker: %s", started.Body)
	case <-time.After(10 * time.Second):
		t.Fatal("start did not reach Docker")
	}
	wait, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
	unlock, err := gate.Acquire(wait, "local")
	cancel()
	if unlock != nil {
		unlock()
	}
	require.ErrorIs(t, err, context.DeadlineExceeded, "RPC must use the controller's gate")
	for _, test := range []struct{ procedure, body string }{
		{carbonpanelv1connect.ProxyServiceUpdateServerRoutingProcedure, `{"serverId":"route"}`},
		{carbonpanelv1connect.ConfigServiceUpdateServerConfigProcedure, `{"serverId":"config","updates":{"motd":"saved"}}`},
	} {
		wait, cancel := context.WithTimeout(ctx, time.Second)
		w := call(wait, test.procedure, test.body)
		cancel()
		require.Equal(t, http.StatusGatewayTimeout, w.Code, "%s: %s", test.procedure, w.Body)
		require.Contains(t, w.Body.String(), "node local start admission")
	}
	route, err := store.GetServer(ctx, "route")
	require.NoError(t, err)
	require.Equal(t, "old.example", route.ProxyHostname)
	// Immediate config saves precede recreation, unlike a routing claim.
	cfg, err := store.GetServerConfig(ctx, "config")
	require.NoError(t, err)
	require.NotNil(t, cfg.MOTD)
	require.Equal(t, "saved", *cfg.MOTD)
	finish()
	require.Equal(t, http.StatusOK, started.Code, started.Body.String())
	holder, err := store.GetServer(ctx, "holder")
	require.NoError(t, err)
	require.Equal(t, db.StatusStarting, holder.Status)
	require.NotNil(t, holder.LastStarted)
}
