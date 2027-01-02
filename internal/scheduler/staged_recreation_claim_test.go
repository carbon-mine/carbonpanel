// SPDX-License-Identifier: MPL-2.0
package scheduler

import (
	"context"
	"errors"
	"testing"

	"carbonmine.dev/panel/internal/db"
	"carbonmine.dev/panel/internal/docker"
	"github.com/stretchr/testify/require"
)

// TestFailedStagedReplacementStartPreservesRoutingClaim proves the scheduled
// recreate path persists only its recovery status when the replacement start
// fails. A routing claim made while Docker was starting the replacement must
// survive; the pre-claim server snapshot held by the caller must not be saved
// back over it.
func TestFailedStagedReplacementStartPreservesRoutingClaim(t *testing.T) {
	ctx := context.Background()
	store := setupTestStore(t)
	t.Cleanup(func() { _ = store.Close() })
	server := &db.Server{
		ID: "staged-failed-start", Name: "Staged Failed Start", NodeID: "local",
		DataPath: t.TempDir(), ContainerID: "original", Status: db.StatusStopped,
		ProxyHostname: "old.example.com", ProxyListenerID: "primary",
	}
	require.NoError(t, store.CreateServer(ctx, server))
	require.NoError(t, store.SaveServerConfig(ctx, store.CreateDefaultServerConfig(server.ID)))

	row, err := store.StageServerRuntimeUpdateExpectingRevision(ctx, server.ID, map[string]any{
		db.RuntimeFieldMCVersion: "1.20.6",
	}, db.UpdateWindowNextRestart, nil, 0, "", 0)
	require.NoError(t, err)
	_, _, err = store.ApplyStagedRuntimeChange(ctx, row.ID)
	require.NoError(t, err)
	_, err = store.OpenUpdateBatch(ctx, server.ID)
	require.NoError(t, err)

	startErr := errors.New("replacement start failed")
	var claimed *db.Server
	var claimErr error
	client := &fakeLifecycleDocker{
		result:   &docker.RecreateContainerResult{NewContainerID: "replacement", WasRunning: false},
		startErr: startErr,
	}
	client.onStart = func() {
		claimed, claimErr = store.ClaimServerRouting(ctx, server.ID, "later.example.com", "secondary", "old.example.com", "primary")
	}

	handled, err := recreateForPendingStagedConfig(ctx, store, client, nil, server, true, false, nil, nil)
	require.True(t, handled, "an applied engine runtime row must force a recreate")
	require.ErrorIs(t, err, startErr)
	require.NoError(t, claimErr)
	require.NotNil(t, claimed)
	require.Equal(t, []string{"replacement"}, client.starts)

	got, err := store.GetServer(ctx, server.ID)
	require.NoError(t, err)
	require.Equal(t, claimed.ProxyHostname, got.ProxyHostname, "failed start clobbered the routing hostname")
	require.Equal(t, claimed.ProxyListenerID, got.ProxyListenerID, "failed start clobbered the routing listener")
	require.Equal(t, db.StatusError, got.Status)
	require.Equal(t, "replacement", got.ContainerID)
}

// TestSuccessfulStagedReplacementPreservesRoutingClaim is the success-path
// counterpart: after the replacement starts, the scheduled recreate must not
// save its pre-operation snapshot over a routing claim made while Docker was
// starting the replacement.
func TestSuccessfulStagedReplacementPreservesRoutingClaim(t *testing.T) {
	ctx := context.Background()
	store := setupTestStore(t)
	t.Cleanup(func() { _ = store.Close() })
	server := &db.Server{
		ID: "staged-success-start", Name: "Staged Success Start", NodeID: "local",
		DataPath: t.TempDir(), ContainerID: "original", Status: db.StatusStopped,
		ProxyHostname: "old.example.com", ProxyListenerID: "primary",
	}
	require.NoError(t, store.CreateServer(ctx, server))
	require.NoError(t, store.SaveServerConfig(ctx, store.CreateDefaultServerConfig(server.ID)))

	row, err := store.StageServerRuntimeUpdateExpectingRevision(ctx, server.ID, map[string]any{
		db.RuntimeFieldMCVersion: "1.20.6",
	}, db.UpdateWindowNextRestart, nil, 0, "", 0)
	require.NoError(t, err)
	_, _, err = store.ApplyStagedRuntimeChange(ctx, row.ID)
	require.NoError(t, err)
	_, err = store.OpenUpdateBatch(ctx, server.ID)
	require.NoError(t, err)

	var claimed *db.Server
	var claimErr error
	client := &fakeLifecycleDocker{
		result: &docker.RecreateContainerResult{NewContainerID: "replacement", WasRunning: false},
	}
	client.onStart = func() {
		claimed, claimErr = store.ClaimServerRouting(ctx, server.ID, "later.example.com", "secondary", "old.example.com", "primary")
	}

	handled, err := recreateForPendingStagedConfig(ctx, store, client, nil, server, true, true, nil, nil)
	require.NoError(t, err)
	require.True(t, handled)
	require.NoError(t, claimErr)
	require.NotNil(t, claimed)
	require.Equal(t, []string{"replacement"}, client.starts)

	got, err := store.GetServer(ctx, server.ID)
	require.NoError(t, err)
	require.Equal(t, claimed.ProxyHostname, got.ProxyHostname, "successful start clobbered the routing hostname")
	require.Equal(t, claimed.ProxyListenerID, got.ProxyListenerID, "successful start clobbered the routing listener")
	require.Equal(t, db.StatusStarting, got.Status)
	require.Equal(t, "replacement", got.ContainerID)
	require.NotNil(t, got.LastStarted)
}

// TestDeepSleepWakeContainerIdentityPreservesRoutingClaim proves the deep-sleep
// wake path, which resolves or creates a container outside the normal start
// flow, records only the container identity. A routing claim made while the
// wake was resolving the container must survive.
func TestDeepSleepWakeContainerIdentityPreservesRoutingClaim(t *testing.T) {
	ctx := context.Background()
	store := setupTestStore(t)
	t.Cleanup(func() { _ = store.Close() })
	server := &db.Server{
		ID: "deep-sleep-wake", Name: "Deep Sleep Wake", NodeID: "local",
		DataPath: t.TempDir(), ContainerID: "", Status: db.StatusStopped,
		ProxyHostname: "old.example.com", ProxyListenerID: "primary",
	}
	require.NoError(t, store.CreateServer(ctx, server))

	claimed, claimErr := store.ClaimServerRouting(ctx, server.ID, "later.example.com", "secondary", "old.example.com", "primary")
	require.NoError(t, claimErr)
	require.NotNil(t, claimed)

	server.ContainerID = "wake-container"
	s := &Scheduler{store: store}
	require.NoError(t, s.persistContainerIdentity(ctx, server))

	got, err := store.GetServer(ctx, server.ID)
	require.NoError(t, err)
	require.Equal(t, "wake-container", got.ContainerID)
	require.Equal(t, claimed.ProxyHostname, got.ProxyHostname, "container identity save clobbered the routing hostname")
	require.Equal(t, claimed.ProxyListenerID, got.ProxyListenerID, "container identity save clobbered the routing listener")
}
