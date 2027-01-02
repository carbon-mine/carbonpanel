// SPDX-License-Identifier: MPL-2.0
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.

package reconciler

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/moby/moby/api/types/container"
	"github.com/stretchr/testify/require"

	"carbonmine.dev/panel/internal/config"
	"carbonmine.dev/panel/internal/db"
	"carbonmine.dev/panel/internal/docker"
)

// TestSelfHealRecreateIsGated proves a self-heal that starts a replacement
// container acquires the shared node gate before any Docker mutation (OSS-405).
func TestSelfHealRecreateIsGated(t *testing.T) {
	server := &db.Server{ID: "s1", Name: "Survival", NodeID: "node-heal", ContainerID: "c1", Status: db.StatusRunning}
	store := newFakeStore(server)
	store.nodeErr = errors.New("node lookup must wait for admission")
	cli := &fakeClient{}
	r := newTestReconciler(t, store, cli, &fakeProxy{}, &fakeBus{})

	release, err := r.admission.Acquire(context.Background(), "node-heal")
	if err != nil {
		t.Fatal(err)
	}
	defer release()

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	err = r.selfHealRecreate(ctx, cli, server)
	if err == nil || !strings.Contains(err.Error(), "node node-heal start admission") {
		t.Fatalf("selfHealRecreate error = %v, want node admission refusal", err)
	}
	if len(store.containers) != 0 {
		t.Fatalf("refused self-heal recorded container mutations: %+v", store.containers)
	}
}

type startupMissingClient struct {
	fakeClient
	resolved chan string
}

func (c *startupMissingClient) ResolveContainer(_ context.Context, serverID string) (*container.Summary, error) {
	select {
	case c.resolved <- serverID:
	default:
	}
	return nil, docker.ErrContainerNotResolved
}

func TestStartupSelfHealPreservesUnresolvedWorld(t *testing.T) {
	ctx := t.Context()
	cfg := &config.Config{}
	cfg.Database.Path = filepath.Join(t.TempDir(), "panel.db")
	cfg.Database.AutoMigrate = true
	store, err := db.NewSQLiteStore(cfg)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, store.Close()) })
	require.NoError(t, store.CreateNode(ctx, &db.Node{ID: "default", Name: "Local", Enabled: true, IsLocal: true, EndpointGeneration: -1}))

	root := t.TempDir()
	held := filepath.Join(root, ".world-library", "old-test", "world", "level.dat")
	require.NoError(t, os.MkdirAll(filepath.Dir(held), 0700))
	require.NoError(t, os.WriteFile(held, []byte("retained"), 0600))
	server := &db.Server{ID: "unresolved", Name: "Survival", NodeID: "default", DataPath: root, ContainerID: "gone", Status: db.StatusRunning}
	require.NoError(t, store.CreateServer(ctx, server))

	// Wait for the startup worker to observe the missing container, then join
	// it without cancelling its pass. No event or periodic sweep is needed.
	cli := &startupMissingClient{resolved: make(chan string, 1)}
	r := newTestReconciler(t, store, cli, &fakeProxy{}, &fakeBus{})
	r.Start(ctx, nil)
	var observed string
	select {
	case observed = <-cli.resolved:
	case <-time.After(5 * time.Second):
	}
	r.Stop()
	r.Wait()
	require.Equal(t, server.ID, observed, "startup must observe the missing container")

	require.Zero(t, cli.recreations)
	require.Empty(t, cli.started)
	require.Empty(t, cli.stops)
	got, err := store.GetServer(ctx, server.ID)
	require.NoError(t, err)
	require.Equal(t, db.StatusRunning, got.Status)
	require.Equal(t, "gone", got.ContainerID)
	data, err := os.ReadFile(held)
	require.NoError(t, err)
	require.Equal(t, "retained", string(data))
	_, err = os.Stat(filepath.Join(root, "world"))
	require.ErrorIs(t, err, os.ErrNotExist)
}

func TestReconcileSelfHealEndpointGeneration(t *testing.T) {
	readFailure := errors.New("node database unavailable")
	for _, tc := range []struct {
		name, nodeID string
		status       db.ServerStatus
		generation   int64
		lookupErr    error
		allow        bool
	}{
		{"negative default", "default", db.StatusRunning, -1, nil, false},
		{"zero local", "local", db.StatusStarting, 0, nil, false},
		{"zero remote", "node-b", db.StatusCreating, 0, nil, false},
		{"zero unnamed", "", db.StatusRunning, 0, nil, false},
		{"unknown default", "default", db.StatusRunning, 0, readFailure, false},
		{"absent remote", "node-b", db.StatusRunning, 0, db.ErrNodeNotFound, false},
		{"absent default", "default", db.StatusRunning, 0, db.ErrNodeNotFound, true},
		{"absent local", "local", db.StatusRunning, 0, db.ErrNodeNotFound, true},
		{"absent unnamed", "", db.StatusRunning, 0, db.ErrNodeNotFound, true},
		{"registered remote", "node-b", db.StatusCreating, 2, nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := &db.Server{ID: "heal", NodeID: tc.nodeID, ContainerID: "gone", Status: tc.status, StatusReason: "pending recovery"}
			store := newFakeStore(server)
			store.nodes[tc.nodeID].EndpointGeneration = tc.generation
			store.nodeErr = tc.lookupErr
			cli := &fakeClient{resolveErr: docker.ErrContainerNotResolved}
			proxy, bus := &fakeProxy{}, &fakeBus{}
			r := newTestReconciler(t, store, cli, proxy, bus)
			err := r.ReconcileServer(t.Context(), server.ID)
			if !tc.allow {
				require.Zero(t, cli.recreations)
				require.Empty(t, cli.started)
				require.Empty(t, store.containers)
				require.Empty(t, store.statuses)
				require.Equal(t, "pending recovery", server.StatusReason)
				require.Zero(t, proxy.count())
				require.Empty(t, bus.types())
				if tc.lookupErr != nil {
					require.ErrorIs(t, err, tc.lookupErr)
				} else {
					require.ErrorContains(t, err, "endpoint generation")
				}

				// Repairing the node must let the next pass honor the original intent.
				store.nodeErr = nil
				store.nodes[tc.nodeID].EndpointGeneration = 2
				err = r.ReconcileServer(t.Context(), server.ID)
			}
			require.NoError(t, err)
			require.Equal(t, 1, cli.recreations)
			require.Equal(t, []string{"recreated-container"}, cli.started)
			require.Equal(t, db.StatusStarting, server.Status)
			require.Equal(t, "recreated-container", server.ContainerID)
		})
	}
}
