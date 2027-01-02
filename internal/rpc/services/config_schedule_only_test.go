// SPDX-License-Identifier: MPL-2.0
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.

package services

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"connectrpc.com/connect"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	v1 "carbonmine.dev/panel/gen/go/carbonpanel/v1"
	storage "carbonmine.dev/panel/internal/db"
	"carbonmine.dev/panel/internal/docker"
	"carbonmine.dev/panel/internal/platform/logger"
)

type configDockerCalls struct {
	inspections int32
	mutations   int32
}

// newConfigDockerFixture points the ConfigService at a loopback Docker API that
// reports one fixed container state. Client construction and version
// negotiation make read-only requests, so the fixture counts status
// inspections and lifecycle mutations separately: a refusal must not mutate
// Docker, and a stored active state must not even inspect it.
func newConfigDockerFixture(t *testing.T, containerID, containerState string) (*ConfigService, *storage.Store, *configDockerCalls) {
	t.Helper()

	svc, store := setupConfigTestService(t)
	calls := &configDockerCalls{}
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/containers/"+containerID+"/json") {
			atomic.AddInt32(&calls.inspections, 1)
			state := map[string]any{
				"Status":  containerState,
				"Running": containerState == "running",
			}
			// Docker reports an unhealthy container as running with a failing
			// health check, not with status "unhealthy".
			if containerState == "unhealthy" {
				state["Status"] = "running"
				state["Running"] = true
				state["Health"] = map[string]any{"Status": "unhealthy"}
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"Id":    containerID,
				"State": state,
			})
			return
		}
		if strings.HasSuffix(r.URL.Path, "/stop") || strings.HasSuffix(r.URL.Path, "/start") ||
			strings.HasSuffix(r.URL.Path, "/restart") || strings.HasSuffix(r.URL.Path, "/kill") ||
			strings.Contains(r.URL.Path, "/containers/create") {
			atomic.AddInt32(&calls.mutations, 1)
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(api.Close)

	cli, err := docker.NewClient("tcp://"+strings.TrimPrefix(api.URL, "http://"), logger.New())
	require.NoError(t, err)
	t.Cleanup(func() { _ = cli.Close() })

	svc.docker = cli
	svc.pool = docker.NewClientPool(store, cli, logger.New())
	// Client construction/negotiation is fixture setup, not the operation
	// under test.
	atomic.StoreInt32(&calls.inspections, 0)
	atomic.StoreInt32(&calls.mutations, 0)
	return svc, store, calls
}

func seedConfigMOTD(t *testing.T, store *storage.Store, serverID, value string) *storage.ServerConfig {
	t.Helper()
	cfg, err := store.GetServerConfig(context.Background(), serverID)
	require.NoError(t, err)
	cfg.MOTD = &value
	require.NoError(t, store.SaveServerConfig(context.Background(), cfg))
	return cfg
}

func createConfigServer(t *testing.T, store *storage.Store, server *storage.Server) {
	t.Helper()
	require.NoError(t, store.CreateServer(context.Background(), server))
}

func liveMOTD(t *testing.T, store *storage.Store, serverID string) *string {
	t.Helper()
	cfg, err := store.GetServerConfig(context.Background(), serverID)
	require.NoError(t, err)
	return cfg.MOTD
}

// TestUpdateServerConfigImmediateRefusesUnconfirmedStop proves every active or
// transitional stored state is refused before the live config or Docker is
// touched. Only an explicit stopped row proceeds to the node observation.
func TestUpdateServerConfigImmediateRefusesUnconfirmedStop(t *testing.T) {
	ctx := context.Background()
	statuses := []storage.ServerStatus{
		storage.StatusRunning,
		storage.StatusStarting,
		storage.StatusStopping,
		storage.StatusCreating,
		storage.StatusPaused,
		storage.StatusDeepSleep,
		storage.StatusError,
		storage.StatusUnhealthy,
	}
	for i, status := range statuses {
		t.Run(string(status), func(t *testing.T) {
			serverID := fmt.Sprintf("config-active-%d", i)
			containerID := "cont-" + serverID
			svc, store, calls := newConfigDockerFixture(t, containerID, "running")
			createConfigServer(t, store, &storage.Server{
				ID: serverID, Name: serverID, NodeID: "local", Port: 28000 + i, Memory: 1024,
				ContainerID: containerID, Status: status,
			})
			seedConfigMOTD(t, store, serverID, "live")

			_, err := svc.UpdateServerConfig(ctx, connect.NewRequest(&v1.UpdateServerConfigRequest{
				ServerId: serverID,
				Updates:  map[string]string{"motd": "applied-now"},
			}))
			require.Error(t, err)
			var connectErr *connect.Error
			require.ErrorAs(t, err, &connectErr)
			assert.Equal(t, connect.CodeFailedPrecondition, connectErr.Code())
			assert.Contains(t, connectErr.Message(), "confirmed stop")
			assert.Contains(t, connectErr.Message(), "Schedule these changes instead")

			assert.Equal(t, "live", *liveMOTD(t, store, serverID), "the live row is not written")
			got, err := store.GetServer(ctx, serverID)
			require.NoError(t, err)
			assert.Equal(t, status, got.Status)
			assert.Equal(t, containerID, got.ContainerID)
			assert.Zero(t, atomic.LoadInt32(&calls.inspections), "the stored state is refused before Docker")
			assert.Zero(t, atomic.LoadInt32(&calls.mutations), "the refusal never mutates Docker")
		})
	}
}

// TestUpdateServerConfigImmediateRefusesStaleStoppedRow covers the cached-status
// case: the row says stopped but the owning node still reports a running
// container, so the write must fail closed.
func TestUpdateServerConfigImmediateRefusesStaleStoppedRow(t *testing.T) {
	ctx := context.Background()
	const serverID, containerID = "config-stale-stop", "cont-config-stale"
	svc, store, calls := newConfigDockerFixture(t, containerID, "running")
	createConfigServer(t, store, &storage.Server{
		ID: serverID, Name: serverID, NodeID: "local", Port: 28100, Memory: 1024,
		ContainerID: containerID, Status: storage.StatusStopped,
	})
	seedConfigMOTD(t, store, serverID, "live")

	_, err := svc.UpdateServerConfig(ctx, connect.NewRequest(&v1.UpdateServerConfigRequest{
		ServerId: serverID,
		Updates:  map[string]string{"motd": "applied-now"},
	}))
	require.Error(t, err)
	var connectErr *connect.Error
	require.ErrorAs(t, err, &connectErr)
	assert.Equal(t, connect.CodeFailedPrecondition, connectErr.Code())
	assert.Contains(t, connectErr.Message(), `"running"`)
	assert.Equal(t, "live", *liveMOTD(t, store, serverID))
	assert.EqualValues(t, 1, atomic.LoadInt32(&calls.inspections), "only the status observation runs")
	assert.Zero(t, atomic.LoadInt32(&calls.mutations))
}

// TestUpdateServerConfigImmediateRefusesStoppedRowWithActiveContainer covers a
// stored stopped row whose container is paused or unhealthy: the observation is
// authoritative even when the cached status claims stopped.
func TestUpdateServerConfigImmediateRefusesStoppedRowWithActiveContainer(t *testing.T) {
	ctx := context.Background()
	for i, state := range []string{"paused", "unhealthy"} {
		t.Run(state, func(t *testing.T) {
			serverID := fmt.Sprintf("config-observed-%d", i)
			containerID := "cont-" + serverID
			svc, store, calls := newConfigDockerFixture(t, containerID, state)
			createConfigServer(t, store, &storage.Server{
				ID: serverID, Name: serverID, NodeID: "local", Port: 28110 + i, Memory: 1024,
				ContainerID: containerID, Status: storage.StatusStopped,
			})
			seedConfigMOTD(t, store, serverID, "live")

			_, err := svc.UpdateServerConfig(ctx, connect.NewRequest(&v1.UpdateServerConfigRequest{
				ServerId: serverID,
				Updates:  map[string]string{"motd": "applied-now"},
			}))
			require.Error(t, err)
			var connectErr *connect.Error
			require.ErrorAs(t, err, &connectErr)
			assert.Equal(t, connect.CodeFailedPrecondition, connectErr.Code())
			assert.Contains(t, connectErr.Message(), "not confirmed stopped")
			assert.Equal(t, "live", *liveMOTD(t, store, serverID), "the live row is not written")
			assert.EqualValues(t, 1, atomic.LoadInt32(&calls.inspections))
			assert.Zero(t, atomic.LoadInt32(&calls.mutations), "the refusal never mutates Docker")
		})
	}
}

// TestUpdateServerConfigImmediateRefusesMissingNodeWithConfiguredPool keeps a
// non-nil pool fail-closed when its strict client lookup cannot resolve the
// owning node.
func TestUpdateServerConfigImmediateRefusesMissingNodeWithConfiguredPool(t *testing.T) {
	ctx := context.Background()
	const serverID, containerID = "config-missing-node", "cont-config-missing-node"
	svc, store, calls := newConfigDockerFixture(t, containerID, "exited")
	require.NotNil(t, svc.pool, "the pool itself is configured")
	createConfigServer(t, store, &storage.Server{
		ID: serverID, Name: serverID, NodeID: "node-missing", Port: 28112, Memory: 1024,
		ContainerID: containerID, Status: storage.StatusStopped,
	})
	seedConfigMOTD(t, store, serverID, "live")

	_, err := svc.UpdateServerConfig(ctx, connect.NewRequest(&v1.UpdateServerConfigRequest{
		ServerId: serverID,
		Updates:  map[string]string{"motd": "applied-now"},
	}))
	require.Error(t, err)
	var connectErr *connect.Error
	require.ErrorAs(t, err, &connectErr)
	assert.Equal(t, connect.CodeFailedPrecondition, connectErr.Code())
	assert.Contains(t, connectErr.Message(), "cannot confirm")
	assert.Contains(t, connectErr.Message(), "node-missing")
	assert.Equal(t, "live", *liveMOTD(t, store, serverID))
	assert.Zero(t, atomic.LoadInt32(&calls.inspections), "no container is inspected without a client")
	assert.Zero(t, atomic.LoadInt32(&calls.mutations))
}

// TestUpdateServerConfigStageAppendsToReviewedBatch proves stage=true appends
// to the batch the caller reviewed, using its id and revision, and that a stale
// revision is refused without touching the live row or Docker.
func TestUpdateServerConfigStageAppendsToReviewedBatch(t *testing.T) {
	ctx := context.Background()
	const serverID, containerID = "config-append-active", "cont-config-append"
	svc, store, calls := newConfigDockerFixture(t, containerID, "running")
	createConfigServer(t, store, &storage.Server{
		ID: serverID, Name: serverID, NodeID: "local", Port: 28113, Memory: 1024,
		ContainerID: containerID, Status: storage.StatusRunning,
	})
	cfg := seedConfigMOTD(t, store, serverID, "live")
	pvp := true
	cfg.PVP = &pvp
	require.NoError(t, store.SaveServerConfig(ctx, cfg))

	res, err := svc.UpdateServerConfig(ctx, connect.NewRequest(&v1.UpdateServerConfigRequest{
		ServerId: serverID,
		Updates:  map[string]string{"motd": "first"},
		Stage:    true,
		Window:   v1.ConfigApplyWindow_CONFIG_APPLY_WINDOW_NEXT_RESTART,
	}))
	require.NoError(t, err)
	assert.True(t, res.Msg.GetStaged())
	batch, err := store.OpenUpdateBatch(ctx, serverID)
	require.NoError(t, err)
	require.NotNil(t, batch)
	// The stage response is the receipt the caller joins. It must name the exact
	// batch and revision the transaction committed, not a later read.
	assert.Equal(t, batch.ID, res.Msg.GetBatchId())
	assert.Equal(t, batch.Revision, res.Msg.GetBatchRevision())
	reviewedBatchID, reviewedRevision := res.Msg.GetBatchId(), res.Msg.GetBatchRevision()

	res, err = svc.UpdateServerConfig(ctx, connect.NewRequest(&v1.UpdateServerConfigRequest{
		ServerId:              serverID,
		Updates:               map[string]string{"pvp": "false"},
		Stage:                 true,
		Window:                v1.ConfigApplyWindow_CONFIG_APPLY_WINDOW_NEXT_RESTART,
		ExpectedBatchId:       reviewedBatchID,
		ExpectedBatchRevision: reviewedRevision,
	}))
	require.NoError(t, err)
	assert.True(t, res.Msg.GetStaged())
	rows, err := store.ListBatchConfig(ctx, batch.ID)
	require.NoError(t, err)
	require.Len(t, rows, 2, "the append joins the reviewed batch instead of replacing it")
	combined := ""
	for _, row := range rows {
		combined += row.Payload
	}
	assert.Contains(t, combined, `"motd":"first"`)
	assert.Contains(t, combined, `"pvp":false`)

	_, err = svc.UpdateServerConfig(ctx, connect.NewRequest(&v1.UpdateServerConfigRequest{
		ServerId:              serverID,
		Updates:               map[string]string{"difficulty": "hard"},
		Stage:                 true,
		Window:                v1.ConfigApplyWindow_CONFIG_APPLY_WINDOW_NEXT_RESTART,
		ExpectedBatchId:       batch.ID,
		ExpectedBatchRevision: batch.Revision + 1,
	}))
	require.Error(t, err)
	var connectErr *connect.Error
	require.ErrorAs(t, err, &connectErr)
	assert.Equal(t, connect.CodeFailedPrecondition, connectErr.Code())

	assert.Equal(t, "live", *liveMOTD(t, store, serverID), "staging never writes the live row")
	live, err := store.GetServerConfig(ctx, serverID)
	require.NoError(t, err)
	require.NotNil(t, live.PVP)
	assert.Equal(t, true, *live.PVP, "the live value stays untouched")
	after, err := store.ListBatchConfig(ctx, batch.ID)
	require.NoError(t, err)
	assert.Len(t, after, 2, "the stale append adds nothing")
	assert.Zero(t, atomic.LoadInt32(&calls.inspections), "staging never observes Docker")
	assert.Zero(t, atomic.LoadInt32(&calls.mutations), "staging never mutates Docker")
}

// TestUpdateServerConfigImmediateRefusesUnreachableNode keeps a stopped row
// without a resolvable client fail-closed instead of trusting the cache.
func TestUpdateServerConfigImmediateRefusesUnreachableNode(t *testing.T) {
	ctx := context.Background()
	svc, store := setupConfigTestService(t)
	const serverID = "config-unreachable"
	createConfigServer(t, store, &storage.Server{
		ID: serverID, Name: serverID, NodeID: "node-remote", Port: 28101, Memory: 1024,
		ContainerID: "cont-unreachable", Status: storage.StatusStopped,
	})
	seedConfigMOTD(t, store, serverID, "live")

	_, err := svc.UpdateServerConfig(ctx, connect.NewRequest(&v1.UpdateServerConfigRequest{
		ServerId: serverID,
		Updates:  map[string]string{"motd": "applied-now"},
	}))
	require.Error(t, err)
	var connectErr *connect.Error
	require.ErrorAs(t, err, &connectErr)
	assert.Equal(t, connect.CodeFailedPrecondition, connectErr.Code())
	assert.Contains(t, connectErr.Message(), "cannot confirm")
	assert.Equal(t, "live", *liveMOTD(t, store, serverID))
}

// TestUpdateServerConfigImmediateRefusalCreatesNoConfigRow proves the gate runs
// before the read helper can restore defaults for a missing record.
func TestUpdateServerConfigImmediateRefusalCreatesNoConfigRow(t *testing.T) {
	ctx := context.Background()
	svc, store := setupConfigTestService(t)
	const serverID = "config-missing-active"
	createConfigServer(t, store, &storage.Server{
		ID: serverID, Name: serverID, NodeID: "local", Port: 28102, Memory: 1024,
		ContainerID: "cont-missing", Status: storage.StatusRunning,
	})
	require.NoError(t, store.DB().Where("server_id = ?", serverID).Delete(&storage.ServerConfig{}).Error)

	_, err := svc.UpdateServerConfig(ctx, connect.NewRequest(&v1.UpdateServerConfigRequest{
		ServerId: serverID,
		Updates:  map[string]string{"motd": "applied-now"},
	}))
	require.Error(t, err)
	var connectErr *connect.Error
	require.ErrorAs(t, err, &connectErr)
	assert.Equal(t, connect.CodeFailedPrecondition, connectErr.Code())

	_, err = store.GetServerConfig(ctx, serverID)
	require.ErrorIs(t, err, storage.ErrServerConfigNotFound, "no default row is written")
}

// TestUpdateServerConfigImmediateSavesWhenConfirmedStopped preserves the safe
// stop flow, including a server that has no container to recreate.
func TestUpdateServerConfigImmediateSavesWhenConfirmedStopped(t *testing.T) {
	ctx := context.Background()
	svc, store := setupConfigTestService(t)
	const serverID = "config-stopped"
	createConfigServer(t, store, &storage.Server{
		ID: serverID, Name: serverID, NodeID: "local", Port: 28103, Memory: 1024,
		Status: storage.StatusStopped,
	})
	seedConfigMOTD(t, store, serverID, "live")

	res, err := svc.UpdateServerConfig(ctx, connect.NewRequest(&v1.UpdateServerConfigRequest{
		ServerId: serverID,
		Updates:  map[string]string{"motd": "applied-safely"},
	}))
	require.NoError(t, err)
	assert.False(t, res.Msg.GetStaged())
	assert.Equal(t, "applied-safely", *liveMOTD(t, store, serverID))
	_, err = store.OpenUpdateBatch(ctx, serverID)
	require.NoError(t, err)
}

// TestUpdateServerConfigImmediateConfirmedStopRestoresMissingDefaults proves a
// confirmed-stopped server without a persisted config row still takes the
// immediate save: the store maps not-found to ErrServerConfigNotFound, so the
// read helper must build (and the save must persist) the defaults instead of
// returning Internal.
func TestUpdateServerConfigImmediateConfirmedStopRestoresMissingDefaults(t *testing.T) {
	ctx := context.Background()
	svc, store := setupConfigTestService(t)
	const serverID = "config-stopped-missing-row"
	createConfigServer(t, store, &storage.Server{
		ID: serverID, Name: serverID, NodeID: "local", Port: 28106, Memory: 1024,
		Status: storage.StatusStopped,
	})
	require.NoError(t, store.DB().Where("server_id = ?", serverID).Delete(&storage.ServerConfig{}).Error)
	_, err := store.GetServerConfig(ctx, serverID)
	require.ErrorIs(t, err, storage.ErrServerConfigNotFound)

	res, err := svc.UpdateServerConfig(ctx, connect.NewRequest(&v1.UpdateServerConfigRequest{
		ServerId: serverID,
		Updates:  map[string]string{"motd": "from-defaults"},
	}))
	require.NoError(t, err)
	assert.False(t, res.Msg.GetStaged())

	created, err := store.GetServerConfig(ctx, serverID)
	require.NoError(t, err)
	require.NotNil(t, created.MOTD)
	assert.Equal(t, "from-defaults", *created.MOTD)
	require.NotNil(t, created.EULA, "the default row is created, not refused as Internal")
	assert.Equal(t, "TRUE", *created.EULA)
	require.NotNil(t, created.RCONPassword)
	assert.NotEmpty(t, *created.RCONPassword)
}

// TestUpdateServerConfigImmediateConfigReadFailureIsInternal keeps a genuinely
// failed config read distinct from a missing row: it must not be treated as
// not-found and must surface as Internal.
func TestUpdateServerConfigImmediateConfigReadFailureIsInternal(t *testing.T) {
	ctx := context.Background()
	svc, store := setupConfigTestService(t)
	const serverID = "config-stopped-read-failure"
	createConfigServer(t, store, &storage.Server{
		ID: serverID, Name: serverID, NodeID: "local", Port: 28107, Memory: 1024,
		Status: storage.StatusStopped,
	})
	require.NoError(t, store.DB().Exec("ALTER TABLE server_configs RENAME TO server_configs_unavailable").Error)

	_, err := svc.UpdateServerConfig(ctx, connect.NewRequest(&v1.UpdateServerConfigRequest{
		ServerId: serverID,
		Updates:  map[string]string{"motd": "unreadable"},
	}))
	require.Error(t, err)
	var connectErr *connect.Error
	require.ErrorAs(t, err, &connectErr)
	assert.Equal(t, connect.CodeInternal, connectErr.Code())
	assert.Contains(t, connectErr.Message(), "failed to get server configuration")
}

// TestConfirmStoppedForImmediateConfigObservesOwningNode exercises the helper
// directly so the confirmed-stop success does not need a full container
// recreation fixture.
func TestConfirmStoppedForImmediateConfigObservesOwningNode(t *testing.T) {
	ctx := context.Background()
	const serverID, containerID = "config-observe", "cont-config-observe"
	svc, _, calls := newConfigDockerFixture(t, containerID, "exited")
	server := &storage.Server{
		ID: serverID, NodeID: "local", ContainerID: containerID, Status: storage.StatusStopped,
	}
	require.NoError(t, svc.confirmStoppedForImmediateConfig(ctx, server))
	assert.EqualValues(t, 1, atomic.LoadInt32(&calls.inspections))
	assert.Zero(t, atomic.LoadInt32(&calls.mutations))

	// A Docker observation failure also refuses rather than assuming stopped.
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "daemon unavailable", http.StatusInternalServerError)
	}))
	t.Cleanup(api.Close)
	cli, err := docker.NewClient("tcp://"+strings.TrimPrefix(api.URL, "http://"), logger.New())
	require.NoError(t, err)
	t.Cleanup(func() { _ = cli.Close() })
	svc.docker = cli
	svc.pool = docker.NewClientPool(nil, cli, logger.New())

	err = svc.confirmStoppedForImmediateConfig(ctx, server)
	require.Error(t, err)
	var connectErr *connect.Error
	require.ErrorAs(t, err, &connectErr)
	assert.Equal(t, connect.CodeFailedPrecondition, connectErr.Code())
	assert.Contains(t, connectErr.Message(), "cannot confirm")
}

// TestUpdateServerConfigSchedulingStaysAvailableWhileActive keeps every
// existing staged window and the reviewed window edit working while the
// instance is running, with the live row untouched.
func TestUpdateServerConfigSchedulingStaysAvailableWhileActive(t *testing.T) {
	ctx := context.Background()
	svc, store, calls := newConfigDockerFixture(t, "cont-config-schedule", "running")
	const serverID, containerID = "config-schedule-active", "cont-config-schedule"
	createConfigServer(t, store, &storage.Server{
		ID: serverID, Name: serverID, NodeID: "local", Port: 28104, Memory: 1024,
		ContainerID: containerID, Status: storage.StatusRunning,
	})
	seedConfigMOTD(t, store, serverID, "live")

	applyAt := time.Now().UTC().Add(time.Hour).Truncate(time.Second)
	res, err := svc.UpdateServerConfig(ctx, connect.NewRequest(&v1.UpdateServerConfigRequest{
		ServerId:    serverID,
		Updates:     map[string]string{"motd": "scheduled"},
		Stage:       true,
		Window:      v1.ConfigApplyWindow_CONFIG_APPLY_WINDOW_AT_TIME,
		ApplyAtUnix: applyAt.Unix(),
	}))
	require.NoError(t, err)
	assert.True(t, res.Msg.GetStaged())
	assert.Equal(t, "live", *liveMOTD(t, store, serverID))

	batch, err := store.OpenUpdateBatch(ctx, serverID)
	require.NoError(t, err)
	require.NotNil(t, batch)
	assert.Equal(t, string(storage.UpdateWindowAtTime), batch.Window)

	// The reviewed window edit is part of the same schedule-only workflow.
	_, err = svc.UpdateServerConfig(ctx, connect.NewRequest(&v1.UpdateServerConfigRequest{
		ServerId:              serverID,
		UpdateBatchWindow:     true,
		Window:                v1.ConfigApplyWindow_CONFIG_APPLY_WINDOW_IDLE,
		IdleMinutes:           15,
		ExpectedBatchId:       batch.ID,
		ExpectedBatchRevision: batch.Revision,
	}))
	require.NoError(t, err)
	updated, err := store.OpenUpdateBatch(ctx, serverID)
	require.NoError(t, err)
	require.NotNil(t, updated)
	assert.Equal(t, string(storage.UpdateWindowIdle), updated.Window)
	assert.Equal(t, 15, updated.IdleMinutes)
	assert.Equal(t, "live", *liveMOTD(t, store, serverID))
	assert.Zero(t, atomic.LoadInt32(&calls.inspections), "staging never observes Docker")
	assert.Zero(t, atomic.LoadInt32(&calls.mutations), "staging never mutates Docker")
}

// TestUpdateServerConfigImmediateStillRejectsBadUpdatesWhenStopped keeps input
// validation intact for the allowed immediate flow.
func TestUpdateServerConfigImmediateStillRejectsBadUpdatesWhenStopped(t *testing.T) {
	ctx := context.Background()
	svc, store := setupConfigTestService(t)
	const serverID = "config-stopped-invalid"
	createConfigServer(t, store, &storage.Server{
		ID: serverID, Name: serverID, NodeID: "local", Port: 28105, Memory: 1024,
		Status: storage.StatusStopped,
	})
	seedConfigMOTD(t, store, serverID, "live")

	_, err := svc.UpdateServerConfig(ctx, connect.NewRequest(&v1.UpdateServerConfigRequest{
		ServerId: serverID,
		Updates:  map[string]string{"maxBuildHeight": "not-a-number"},
	}))
	require.Error(t, err)
	var connectErr *connect.Error
	require.ErrorAs(t, err, &connectErr)
	assert.Equal(t, connect.CodeInvalidArgument, connectErr.Code())
}

// TestUpdateServerConfigImmediateUnknownServer keeps the existing not-found
// mapping ahead of the lifecycle gate.
func TestUpdateServerConfigImmediateUnknownServer(t *testing.T) {
	svc, _ := setupConfigTestService(t)
	_, err := svc.UpdateServerConfig(context.Background(), connect.NewRequest(&v1.UpdateServerConfigRequest{
		ServerId: "no-such-server",
		Updates:  map[string]string{"motd": "x"},
	}))
	require.Error(t, err)
	var connectErr *connect.Error
	require.ErrorAs(t, err, &connectErr)
	assert.Equal(t, connect.CodeNotFound, connectErr.Code())
}

// TestConfirmStoppedForImmediateConfigNilServer fails closed on a missing row.
func TestConfirmStoppedForImmediateConfigNilServer(t *testing.T) {
	svc, _ := setupConfigTestService(t)
	err := svc.confirmStoppedForImmediateConfig(context.Background(), nil)
	require.Error(t, err)
	var connectErr *connect.Error
	require.ErrorAs(t, err, &connectErr)
	assert.Equal(t, connect.CodeFailedPrecondition, connectErr.Code())
}
