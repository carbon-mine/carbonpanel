// SPDX-License-Identifier: MPL-2.0
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.

package docker_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"carbonmine.dev/panel/internal/config"
	"carbonmine.dev/panel/internal/db"
	"carbonmine.dev/panel/internal/docker"
	"carbonmine.dev/panel/internal/operation"
	"carbonmine.dev/panel/internal/platform/logger"
	"github.com/stretchr/testify/require"
)

func TestClientPoolCloseCancelsRemoteRecoveryNetworkSetup(t *testing.T) {
	for _, key := range []string{"DOCKER_HOST", "DOCKER_API_VERSION", "DOCKER_TLS_VERIFY", "DOCKER_CERT_PATH"} {
		t.Setenv(key, "")
	}
	entered, canceled, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/_ping":
			w.Header().Set("Api-Version", "1.45")
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/info"):
			_, _ = w.Write([]byte(`{"ID":"remote-engine"}`))
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/networks"):
			close(entered)
			select {
			case <-r.Context().Done():
				close(canceled)
			case <-release:
			}
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/containers/json") &&
			strings.Contains(r.URL.Query().Get("filters"), "carbon-panel.server.id=server-1"):
			_, _ = w.Write([]byte(`[{"Id":"container-1","State":"running"}]`))
		default:
			t.Errorf("unexpected request: %s %s", r.Method, r.URL)
			http.NotFound(w, r)
		}
	}))
	defer api.Close()
	defer close(release)
	store, err := db.NewSQLiteStore(&config.Config{Database: config.DatabaseConfig{
		Path: filepath.Join(t.TempDir(), "operations.db"), AutoMigrate: true,
	}})
	require.NoError(t, err)
	defer func() { _ = store.Close() }()
	ctx := t.Context()
	node := &db.Node{ID: "remote", Name: "remote", Host: "tcp://" + api.Listener.Addr().String(), DaemonID: "remote-engine"}
	require.NoError(t, store.CreateNode(ctx, node))
	require.NoError(t, store.CreateServer(ctx, &db.Server{ID: "server-1", Name: "server-1", NodeID: node.ID}))
	op, _, err := store.BeginServerOperation(ctx, "server-1", node.ID, "container-1", "request", "start", "digest")
	require.NoError(t, err)
	require.NoError(t, store.AdvanceServerOperation(ctx, op.ID, db.ServerOperationPrepared, db.ServerOperationExecuting, ""))

	log := logger.New()
	pool := docker.NewClientPool(store, nil, log)
	defer func() { _ = pool.Close() }()
	locator := docker.NewLocator(pool, nil, store)
	observer := operation.NewNodeDockerObserver(func(ctx context.Context, id string) (*docker.Client, error) {
		server, err := store.GetServer(ctx, id)
		if err != nil {
			return nil, err
		}
		return locator.For(ctx, server.NodeID)
	})
	summary, err := operation.RecoverInterrupted(ctx, store, observer, log)
	require.NoError(t, err)
	require.Equal(t, 1, summary.Recovered)
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("remote recovery did not start network setup")
	}
	// Failed startup unwinds the pool before canceling the caller's context.
	start := time.Now()
	require.NoError(t, pool.Close())
	require.Less(t, time.Since(start), time.Second, "Close waited for the Docker request timeout")
	select {
	case <-canceled:
	case <-time.After(time.Second):
		t.Fatal("network setup outlived recovery cleanup")
	}
	require.NoError(t, ctx.Err())
}
