// SPDX-License-Identifier: MPL-2.0
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.

package services

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	v1 "carbonmine.dev/panel/gen/go/carbonpanel/v1"
	storage "carbonmine.dev/panel/internal/db"
	"carbonmine.dev/panel/internal/docker"
	"carbonmine.dev/panel/internal/platform/logger"
	"connectrpc.com/connect"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"
)

func newRuntimeStageService(t *testing.T, server *storage.Server) (*ServerService, *storage.Store) {
	t.Helper()
	store := setupTestStore(t)
	server.NodeID = "local"
	if server.DataPath == "" {
		server.DataPath = t.TempDir()
	}
	require.NoError(t, store.CreateServer(context.Background(), server))
	require.NoError(t, store.SaveServerConfig(context.Background(), store.CreateDefaultServerConfig(server.ID)))
	return &ServerService{store: store, log: logger.New()}, store
}

func TestStageServerRuntimeUpdateNameOnlyDoesNotTouchLiveServer(t *testing.T) {
	ctx := context.Background()
	server := &storage.Server{
		ID: "runtime-stage-name", Name: "Live Name", Status: storage.StatusRunning,
		ContainerID: "container-live", MCVersion: "1.21.1", ModLoader: storage.ModLoaderFabric,
	}
	svc, store := newRuntimeStageService(t, server)

	res, err := svc.StageServerRuntimeUpdate(ctx, connect.NewRequest(&v1.StageServerRuntimeUpdateRequest{
		ServerId: server.ID,
		Patch:    &v1.ServerRuntimePatch{Name: proto.String("Scheduled Name")},
	}))
	require.NoError(t, err)
	require.True(t, res.Msg.GetStaged())
	require.True(t, res.Msg.GetBatch().GetOpen())
	require.Equal(t, v1.ConfigApplyWindow_CONFIG_APPLY_WINDOW_NEXT_RESTART, res.Msg.GetBatch().GetWindow())
	require.Len(t, res.Msg.GetBatch().GetItems(), 1)
	require.Equal(t, "runtime", res.Msg.GetBatch().GetItems()[0].GetKind())

	live, err := store.GetServer(ctx, server.ID)
	require.NoError(t, err)
	require.Equal(t, "Live Name", live.Name, "staging must not write the live display name")
	require.Equal(t, storage.StatusRunning, live.Status)
	require.Equal(t, "container-live", live.ContainerID)

	// The returned identity can be used to join the same reviewed batch.
	res, err = svc.StageServerRuntimeUpdate(ctx, connect.NewRequest(&v1.StageServerRuntimeUpdateRequest{
		ServerId:              server.ID,
		Patch:                 &v1.ServerRuntimePatch{Name: proto.String("Scheduled Name")},
		ExpectedBatchId:       res.Msg.GetBatch().GetBatchId(),
		ExpectedBatchRevision: res.Msg.GetBatch().GetRevision(),
	}))
	require.NoError(t, err)
	require.Len(t, res.Msg.GetBatch().GetItems(), 1, "an idempotent add does not duplicate the runtime item")
}

func TestStageServerRuntimeUpdateFullRevertClosesEmptyBatch(t *testing.T) {
	ctx := context.Background()
	server := &storage.Server{
		ID: "runtime-stage-revert", Name: "Revert", Status: storage.StatusStopped,
		MCVersion: "1.21.1", ModLoader: storage.ModLoaderFabric,
	}
	svc, store := newRuntimeStageService(t, server)

	first, err := svc.StageServerRuntimeUpdate(ctx, connect.NewRequest(&v1.StageServerRuntimeUpdateRequest{
		ServerId: server.ID,
		Patch:    &v1.ServerRuntimePatch{McVersion: proto.String("1.20.6")},
	}))
	require.NoError(t, err)
	require.True(t, first.Msg.GetStaged())
	require.True(t, first.Msg.GetBatch().GetOpen())

	reverted, err := svc.StageServerRuntimeUpdate(ctx, connect.NewRequest(&v1.StageServerRuntimeUpdateRequest{
		ServerId:              server.ID,
		Patch:                 &v1.ServerRuntimePatch{McVersion: proto.String("1.21.1")},
		ExpectedBatchId:       first.Msg.GetBatch().GetBatchId(),
		ExpectedBatchRevision: first.Msg.GetBatch().GetRevision(),
	}))
	require.NoError(t, err, "a full revert is a normal no-op, not an internal error")
	require.False(t, reverted.Msg.GetStaged())
	require.NotNil(t, reverted.Msg.GetBatch())
	require.Empty(t, reverted.Msg.GetBatch().GetBatchId(), "a closed batch has no identity to continue on")
	require.Zero(t, reverted.Msg.GetBatch().GetRevision(), "a closed batch has no revision")
	require.False(t, reverted.Msg.GetBatch().GetOpen())
	open, err := store.OpenUpdateBatch(ctx, server.ID)
	require.NoError(t, err)
	require.Nil(t, open, "the empty batch closes like the last item discard")
}

// TestStageRuntimeBatchResponseKeepsCapturedIdentityAfterReplacement proves the
// RPC projects the receipt its staging transaction committed, not the server's
// later open batch. A discard plus a fresh stage is the replacement a
// post-commit open-batch read would mistake for the caller's batch.
func TestStageRuntimeBatchResponseKeepsCapturedIdentityAfterReplacement(t *testing.T) {
	ctx := context.Background()
	server := &storage.Server{
		ID: "runtime-stage-receipt-replaced", Name: "Receipt", Status: storage.StatusStopped,
		MCVersion: "1.21.1", ModLoader: storage.ModLoaderFabric,
	}
	svc, store := newRuntimeStageService(t, server)

	_, receipt, err := store.StageServerRuntimeUpdateExpectingRevisionReceipt(ctx, server.ID, map[string]any{
		storage.RuntimeFieldName: "Scheduled Name",
	}, storage.UpdateWindowNextRestart, nil, 0, "", 0)
	require.NoError(t, err)
	require.NotEmpty(t, receipt.BatchID)

	require.NoError(t, store.DiscardOpenUpdateBatchExpecting(ctx, server.ID, receipt.BatchID, receipt.Revision))
	replacement, replacementReceipt, err := store.StageServerRuntimeUpdateExpectingRevisionReceipt(ctx, server.ID, map[string]any{
		storage.RuntimeFieldName: "Later Name",
	}, storage.UpdateWindowNextRestart, nil, 0, "", 0)
	require.NoError(t, err)
	require.NotEmpty(t, replacementReceipt.BatchID)
	require.NotEqual(t, receipt.BatchID, replacementReceipt.BatchID)
	require.Equal(t, replacement.BatchID, replacementReceipt.BatchID)

	response, staged, err := svc.stageRuntimeBatchResponse(ctx, server.ID, receipt)
	require.NoError(t, err)
	require.True(t, staged)
	require.Equal(t, receipt.BatchID, response.GetBatchId(), "the response must keep the committed batch id")
	require.Equal(t, receipt.Revision, response.GetRevision())
	require.False(t, response.GetOpen(), "a batch closed after commit is not reported open")
	require.NotEqual(t, replacementReceipt.BatchID, response.GetBatchId(), "the response must not adopt the replacement batch")

	open, err := store.OpenUpdateBatch(ctx, server.ID)
	require.NoError(t, err)
	require.NotNil(t, open)
	require.Equal(t, replacementReceipt.BatchID, open.ID)
}

func TestStageRuntimeBatchResponseRefusesForeignBatch(t *testing.T) {
	ctx := context.Background()
	server := &storage.Server{
		ID: "runtime-stage-foreign-owner", Name: "Owner", Status: storage.StatusStopped,
		MCVersion: "1.21.1", ModLoader: storage.ModLoaderFabric,
	}
	svc, store := newRuntimeStageService(t, server)

	foreign := &storage.Server{
		ID: "runtime-stage-foreign-batch", Name: "Foreign", Status: storage.StatusStopped,
		NodeID: "local", DataPath: t.TempDir(),
		MCVersion: "1.21.1", ModLoader: storage.ModLoaderFabric,
	}
	require.NoError(t, store.CreateServer(ctx, foreign))
	require.NoError(t, store.SaveServerConfig(ctx, store.CreateDefaultServerConfig(foreign.ID)))

	_, foreignReceipt, err := store.StageServerRuntimeUpdateExpectingRevisionReceipt(ctx, foreign.ID, map[string]any{
		storage.RuntimeFieldName: "Foreign Name",
	}, storage.UpdateWindowNextRestart, nil, 0, "", 0)
	require.NoError(t, err)
	require.NotEmpty(t, foreignReceipt.BatchID)

	response, staged, err := svc.stageRuntimeBatchResponse(ctx, server.ID, foreignReceipt)
	require.Error(t, err, "a receipt belonging to another server must not be reported as a success")
	require.Equal(t, connect.CodeInternal, connect.CodeOf(err))
	require.False(t, staged)
	require.Nil(t, response)
	require.Contains(t, err.Error(), "belongs to another server")

	open, err := store.OpenUpdateBatch(ctx, foreign.ID)
	require.NoError(t, err)
	require.NotNil(t, open)
	require.Equal(t, foreignReceipt.BatchID, open.ID, "the refusal must not mutate the foreign batch")
}

func TestStageServerRuntimeUpdateRefusesTimedWindow(t *testing.T) {
	ctx := context.Background()
	server := &storage.Server{ID: "runtime-stage-timed", Name: "Timed", Status: storage.StatusStopped}
	svc, store := newRuntimeStageService(t, server)

	_, err := svc.StageServerRuntimeUpdate(ctx, connect.NewRequest(&v1.StageServerRuntimeUpdateRequest{
		ServerId:    server.ID,
		Patch:       &v1.ServerRuntimePatch{Name: proto.String("Timed")},
		Window:      v1.ConfigApplyWindow_CONFIG_APPLY_WINDOW_AT_TIME,
		ApplyAtUnix: 1,
	}))
	require.Equal(t, connect.CodeInvalidArgument, connect.CodeOf(err))
	open, err := store.OpenUpdateBatch(ctx, server.ID)
	require.NoError(t, err)
	require.Nil(t, open)
}

func TestUpdateServerChangedStopOnlyRequiresConfirmedStop(t *testing.T) {
	ctx := context.Background()
	server := &storage.Server{
		ID: "runtime-immediate-running", Name: "Running", Status: storage.StatusRunning,
		ContainerID: "container-live", MCVersion: "1.21.1", ModLoader: storage.ModLoaderFabric,
		DockerImage: "java21",
	}
	svc, store := newRuntimeStageService(t, server)

	_, err := svc.UpdateServer(ctx, connect.NewRequest(&v1.UpdateServerRequest{
		Id:          server.ID,
		DockerImage: "java25",
	}))
	require.Equal(t, connect.CodeFailedPrecondition, connect.CodeOf(err))
	live, err := store.GetServer(ctx, server.ID)
	require.NoError(t, err)
	require.Equal(t, "java21", live.DockerImage, "the refusal happens before any writable action")
}

func TestStageServerRuntimeUpdateClearsStalePinWhenLoaderFamilyChanges(t *testing.T) {
	ctx := context.Background()
	server := &storage.Server{
		ID: "runtime-stage-pin", Name: "Pin", Status: storage.StatusStopped,
		MCVersion: "1.21.1", ModLoader: storage.ModLoaderFabric, LoaderVersion: "0.16.10",
	}
	svc, store := newRuntimeStageService(t, server)

	res, err := svc.StageServerRuntimeUpdate(ctx, connect.NewRequest(&v1.StageServerRuntimeUpdateRequest{
		ServerId: server.ID,
		Patch:    &v1.ServerRuntimePatch{ModLoader: proto.String("FORGE")},
	}))
	require.NoError(t, err, "an omitted pin on a family change clears instead of carrying the old build")
	require.True(t, res.Msg.GetStaged())
	require.Len(t, res.Msg.GetBatch().GetItems(), 1)

	rows, err := store.ListBatchRuntime(ctx, res.Msg.GetBatch().GetBatchId())
	require.NoError(t, err)
	require.Len(t, rows, 1)
	var payload map[string]any
	require.NoError(t, json.Unmarshal([]byte(rows[0].Payload), &payload))
	require.Equal(t, string(storage.ModLoaderForge), payload[storage.RuntimeFieldModLoader])
	require.Equal(t, "", payload[storage.RuntimeFieldLoaderVersion], "the staged patch must carry an explicit clear")

	live, err := store.GetServer(ctx, server.ID)
	require.NoError(t, err)
	require.Equal(t, storage.ModLoaderFabric, live.ModLoader, "staging never writes the live loader")
	require.Equal(t, "0.16.10", live.LoaderVersion, "staging never writes the live pin")

	_, applied, err := store.ApplyStagedRuntimeChange(ctx, rows[0].ID)
	require.NoError(t, err)
	require.Equal(t, storage.ModLoaderForge, applied.ModLoader)
	require.Empty(t, applied.LoaderVersion)
}

func TestStageServerRuntimeUpdateAppliesExplicitDestinationPin(t *testing.T) {
	ctx := context.Background()
	server := &storage.Server{
		ID: "runtime-stage-pin-replace", Name: "Pin Replace", Status: storage.StatusStopped,
		MCVersion: "1.21.1", ModLoader: storage.ModLoaderFabric, LoaderVersion: "0.16.10",
	}
	svc, store := newRuntimeStageService(t, server)

	res, err := svc.StageServerRuntimeUpdate(ctx, connect.NewRequest(&v1.StageServerRuntimeUpdateRequest{
		ServerId: server.ID,
		Patch: &v1.ServerRuntimePatch{
			ModLoader:     proto.String("FORGE"),
			LoaderVersion: proto.String("54.0.1"),
		},
	}))
	require.NoError(t, err)
	rows, err := store.ListBatchRuntime(ctx, res.Msg.GetBatch().GetBatchId())
	require.NoError(t, err)
	require.Len(t, rows, 1)

	_, applied, err := store.ApplyStagedRuntimeChange(ctx, rows[0].ID)
	require.NoError(t, err)
	require.Equal(t, storage.ModLoaderForge, applied.ModLoader)
	require.Equal(t, "54.0.1", applied.LoaderVersion)
}

func TestStageServerRuntimeUpdatePinFreeToPinCapableStaysUnpinned(t *testing.T) {
	ctx := context.Background()
	server := &storage.Server{
		ID: "runtime-stage-pin-free", Name: "Pin Free", Status: storage.StatusStopped,
		MCVersion: "1.21.1", ModLoader: storage.ModLoaderPaper, LoaderVersion: "",
	}
	svc, store := newRuntimeStageService(t, server)

	res, err := svc.StageServerRuntimeUpdate(ctx, connect.NewRequest(&v1.StageServerRuntimeUpdateRequest{
		ServerId: server.ID,
		Patch:    &v1.ServerRuntimePatch{ModLoader: proto.String("FABRIC")},
	}))
	require.NoError(t, err)
	rows, err := store.ListBatchRuntime(ctx, res.Msg.GetBatch().GetBatchId())
	require.NoError(t, err)
	require.Len(t, rows, 1)

	_, applied, err := store.ApplyStagedRuntimeChange(ctx, rows[0].ID)
	require.NoError(t, err)
	require.Equal(t, storage.ModLoaderFabric, applied.ModLoader)
	require.Empty(t, applied.LoaderVersion, "a destination pin is never invented")
}

func TestStageServerRuntimeUpdateSwitchBackKeepsClearedPin(t *testing.T) {
	ctx := context.Background()
	server := &storage.Server{
		ID: "runtime-stage-pin-switch", Name: "Pin Switch", Status: storage.StatusStopped,
		MCVersion: "1.21.1", ModLoader: storage.ModLoaderFabric, LoaderVersion: "0.16.10",
	}
	svc, store := newRuntimeStageService(t, server)

	first, err := svc.StageServerRuntimeUpdate(ctx, connect.NewRequest(&v1.StageServerRuntimeUpdateRequest{
		ServerId: server.ID,
		Patch:    &v1.ServerRuntimePatch{ModLoader: proto.String("FORGE")},
	}))
	require.NoError(t, err)
	firstRows, err := store.ListBatchRuntime(ctx, first.Msg.GetBatch().GetBatchId())
	require.NoError(t, err)
	_, applied, err := store.ApplyStagedRuntimeChange(ctx, firstRows[0].ID)
	require.NoError(t, err)
	require.Empty(t, applied.LoaderVersion)

	batch, err := store.OpenUpdateBatch(ctx, server.ID)
	require.NoError(t, err)
	require.NotNil(t, batch)
	second, err := svc.StageServerRuntimeUpdate(ctx, connect.NewRequest(&v1.StageServerRuntimeUpdateRequest{
		ServerId:              server.ID,
		Patch:                 &v1.ServerRuntimePatch{ModLoader: proto.String("FABRIC")},
		ExpectedBatchId:       batch.ID,
		ExpectedBatchRevision: batch.Revision,
	}))
	require.NoError(t, err)
	secondRows, err := store.ListBatchRuntime(ctx, second.Msg.GetBatch().GetBatchId())
	require.NoError(t, err)
	require.Len(t, secondRows, 1)
	_, restored, err := store.ApplyStagedRuntimeChange(ctx, secondRows[0].ID)
	require.NoError(t, err)
	require.Equal(t, storage.ModLoaderFabric, restored.ModLoader)
	require.Empty(t, restored.LoaderVersion, "the historical Fabric pin must not silently reappear")
}

func TestStageServerRuntimeUpdateOverlappingFamilyChangeClearsPin(t *testing.T) {
	ctx := context.Background()
	server := &storage.Server{
		ID: "runtime-stage-pin-overlap", Name: "Pin Overlap", Status: storage.StatusStopped,
		MCVersion: "1.21.1", ModLoader: storage.ModLoaderFabric, LoaderVersion: "0.16.10",
	}
	svc, store := newRuntimeStageService(t, server)

	first, err := svc.StageServerRuntimeUpdate(ctx, connect.NewRequest(&v1.StageServerRuntimeUpdateRequest{
		ServerId: server.ID,
		Patch: &v1.ServerRuntimePatch{
			ModLoader:     proto.String("FORGE"),
			LoaderVersion: proto.String("54.0.1"),
		},
	}))
	require.NoError(t, err)
	require.True(t, first.Msg.GetStaged())

	second, err := svc.StageServerRuntimeUpdate(ctx, connect.NewRequest(&v1.StageServerRuntimeUpdateRequest{
		ServerId:              server.ID,
		Patch:                 &v1.ServerRuntimePatch{ModLoader: proto.String("FABRIC")},
		ExpectedBatchId:       first.Msg.GetBatch().GetBatchId(),
		ExpectedBatchRevision: first.Msg.GetBatch().GetRevision(),
	}))
	require.NoError(t, err, "the second family change resolves the pin against the staged batch")
	rows, err := store.ListBatchRuntime(ctx, first.Msg.GetBatch().GetBatchId())
	require.NoError(t, err)
	require.Len(t, rows, 1)
	var payload map[string]any
	require.NoError(t, json.Unmarshal([]byte(rows[0].Payload), &payload))
	require.NotContains(t, payload, storage.RuntimeFieldModLoader,
		"returning to the live loader drops the no-op field")
	require.Equal(t, "", payload[storage.RuntimeFieldLoaderVersion],
		"the staged payload must not keep the previous family's pinned build")
	require.Equal(t, second.Msg.GetBatch().GetBatchId(), first.Msg.GetBatch().GetBatchId())

	_, applied, err := store.ApplyStagedRuntimeChange(ctx, rows[0].ID)
	require.NoError(t, err)
	require.Equal(t, storage.ModLoaderFabric, applied.ModLoader)
	require.Empty(t, applied.LoaderVersion)
}

func TestStageServerRuntimeUpdateRefusesPinOnlyForStagedFamily(t *testing.T) {
	ctx := context.Background()
	server := &storage.Server{
		ID: "runtime-stage-pin-foreign", Name: "Pin Foreign", Status: storage.StatusStopped,
		MCVersion: "1.21.1", ModLoader: storage.ModLoaderFabric, LoaderVersion: "0.16.9",
	}
	svc, store := newRuntimeStageService(t, server)

	first, err := svc.StageServerRuntimeUpdate(ctx, connect.NewRequest(&v1.StageServerRuntimeUpdateRequest{
		ServerId: server.ID,
		Patch:    &v1.ServerRuntimePatch{ModLoader: proto.String("FORGE")},
	}))
	require.NoError(t, err)

	_, err = svc.StageServerRuntimeUpdate(ctx, connect.NewRequest(&v1.StageServerRuntimeUpdateRequest{
		ServerId:              server.ID,
		Patch:                 &v1.ServerRuntimePatch{LoaderVersion: proto.String("0.16.9")},
		ExpectedBatchId:       first.Msg.GetBatch().GetBatchId(),
		ExpectedBatchRevision: first.Msg.GetBatch().GetRevision(),
	}))
	require.Equal(t, connect.CodeInvalidArgument, connect.CodeOf(err),
		"a Fabric pin supplied alone must not be accepted for the staged Forge family")

	rows, err := store.ListBatchRuntime(ctx, first.Msg.GetBatch().GetBatchId())
	require.NoError(t, err)
	require.Len(t, rows, 1)
	var payload map[string]any
	require.NoError(t, json.Unmarshal([]byte(rows[0].Payload), &payload))
	require.Equal(t, string(storage.ModLoaderForge), payload[storage.RuntimeFieldModLoader])
	require.Equal(t, "", payload[storage.RuntimeFieldLoaderVersion])
}

func TestStageServerRuntimeUpdateKeepsStagedPinWhenBatchLoaderIsUnchanged(t *testing.T) {
	ctx := context.Background()
	server := &storage.Server{
		ID: "runtime-stage-pin-keep", Name: "Pin Keep", Status: storage.StatusStopped,
		MCVersion: "1.21.1", ModLoader: storage.ModLoaderFabric, LoaderVersion: "0.16.10",
	}
	svc, store := newRuntimeStageService(t, server)

	first, err := svc.StageServerRuntimeUpdate(ctx, connect.NewRequest(&v1.StageServerRuntimeUpdateRequest{
		ServerId: server.ID,
		Patch: &v1.ServerRuntimePatch{
			ModLoader:     proto.String("FORGE"),
			LoaderVersion: proto.String("54.0.1"),
		},
	}))
	require.NoError(t, err)

	_, err = svc.StageServerRuntimeUpdate(ctx, connect.NewRequest(&v1.StageServerRuntimeUpdateRequest{
		ServerId:              server.ID,
		Patch:                 &v1.ServerRuntimePatch{ModLoader: proto.String("FORGE")},
		ExpectedBatchId:       first.Msg.GetBatch().GetBatchId(),
		ExpectedBatchRevision: first.Msg.GetBatch().GetRevision(),
	}))
	require.NoError(t, err, "the batch already selects Forge, so an omitted pin preserves its pinned build")

	rows, err := store.ListBatchRuntime(ctx, first.Msg.GetBatch().GetBatchId())
	require.NoError(t, err)
	require.Len(t, rows, 1)
	var payload map[string]any
	require.NoError(t, json.Unmarshal([]byte(rows[0].Payload), &payload))
	require.Equal(t, "54.0.1", payload[storage.RuntimeFieldLoaderVersion])
}

func TestStageServerRuntimeUpdateRefusesUnsupportedDestinationPin(t *testing.T) {
	ctx := context.Background()
	server := &storage.Server{
		ID: "runtime-stage-pin-unsupported", Name: "Pin Unsupported", Status: storage.StatusStopped,
		MCVersion: "1.21.1", ModLoader: storage.ModLoaderFabric, LoaderVersion: "0.16.10",
	}
	svc, store := newRuntimeStageService(t, server)

	_, err := svc.StageServerRuntimeUpdate(ctx, connect.NewRequest(&v1.StageServerRuntimeUpdateRequest{
		ServerId: server.ID,
		Patch: &v1.ServerRuntimePatch{
			ModLoader:     proto.String("PAPER"),
			LoaderVersion: proto.String("0.16.10"),
		},
	}))
	require.Equal(t, connect.CodeInvalidArgument, connect.CodeOf(err))
	open, openErr := store.OpenUpdateBatch(ctx, server.ID)
	require.NoError(t, openErr)
	require.Nil(t, open, "a refused pin creates no batch")
	live, err := store.GetServer(ctx, server.ID)
	require.NoError(t, err)
	require.Equal(t, storage.ModLoaderFabric, live.ModLoader)
	require.Equal(t, "0.16.10", live.LoaderVersion)
}

func TestRuntimeStageErrorCodeUsesTypedSentinels(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want connect.Code
	}{
		{"invalid patch", fmt.Errorf("%w: server name is required", storage.ErrInvalidRuntimePatch), connect.CodeInvalidArgument},
		{"runtime window", storage.ErrRuntimeWindowUnsupported, connect.CodeFailedPrecondition},
		{"batch conflict", fmt.Errorf("%w: stale revision", storage.ErrUpdateBatchConflict), connect.CodeFailedPrecondition},
		{"server missing", storage.ErrServerNotFound, connect.CodeNotFound},
		{"unexpected storage", errors.New("disk I/O error"), connect.CodeInternal},
		{"corrupt payload", fmt.Errorf("staged runtime payload is corrupt: %w", errors.New("bad json")), connect.CodeInternal},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.want, runtimeStageErrorCode(tc.err))
		})
	}
}

func newRuntimeAdmissionService(t *testing.T, containerStatus string) (*ServerService, *storage.Store) {
	t.Helper()
	store := setupTestStore(t)
	t.Cleanup(func() { _ = store.Close() })
	log := logger.New()
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/containers/live/json") {
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w, `{"Id":"live","State":{"Status":%q,"Running":%t,"Paused":false}}`,
				containerStatus, containerStatus == "running")
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(api.Close)
	client, err := docker.NewClient("tcp://"+strings.TrimPrefix(api.URL, "http://"), log)
	require.NoError(t, err)
	t.Cleanup(func() { _ = client.Close() })
	return &ServerService{store: store, docker: client, log: log}, store
}

func TestUpdateServerStaleStoppedRefusesRecreateFields(t *testing.T) {
	ctx := context.Background()
	svc, store := newRuntimeAdmissionService(t, "running")
	server := &storage.Server{
		ID: "runtime-stale-stopped", Name: "Stale Stopped", NodeID: "local",
		Status: storage.StatusStopped, ContainerID: "live",
		Port: 25565, MaxPlayers: 20, Memory: 1024,
		MCVersion: "1.21.1", ModLoader: storage.ModLoaderFabric, DockerImage: "java21",
	}
	require.NoError(t, store.CreateServer(ctx, server))
	require.NoError(t, store.SaveServerConfig(ctx, store.CreateDefaultServerConfig(server.ID)))

	_, err := svc.UpdateServer(ctx, connect.NewRequest(&v1.UpdateServerRequest{
		Id: server.ID, Port: proto.Int32(25566),
	}))
	require.Equal(t, connect.CodeFailedPrecondition, connect.CodeOf(err), "a cached stopped row must not apply a port change while the container runs")

	_, err = svc.UpdateServer(ctx, connect.NewRequest(&v1.UpdateServerRequest{
		Id: server.ID, MaxPlayers: 30,
	}))
	require.Equal(t, connect.CodeFailedPrecondition, connect.CodeOf(err), "a cached stopped row must not apply max_players while the container runs")

	_, err = svc.UpdateServer(ctx, connect.NewRequest(&v1.UpdateServerRequest{
		Id: server.ID, Memory: 4096,
	}))
	require.Equal(t, connect.CodeFailedPrecondition, connect.CodeOf(err), "a cached stopped row must not apply memory while the container runs")

	live, err := store.GetServer(ctx, server.ID)
	require.NoError(t, err)
	require.Equal(t, 25565, live.Port)
	require.Equal(t, 20, live.MaxPlayers)
	require.Equal(t, 1024, live.Memory)
}

func TestRuntimeChangeAdmissionUsesObservedStop(t *testing.T) {
	ctx := context.Background()

	t.Run("stored stopped but observed running refuses", func(t *testing.T) {
		svc, _ := newRuntimeAdmissionService(t, "running")
		server := &storage.Server{
			ID: "runtime-observed-running", Name: "Observed Running", NodeID: "local",
			Status: storage.StatusStopped, ContainerID: "live",
		}
		err := svc.confirmStoppedForRuntimeChange(ctx, server)
		require.Error(t, err)
		require.Equal(t, connect.CodeFailedPrecondition, connect.CodeOf(err))
	})

	t.Run("stored running refuses even when the container is stopped", func(t *testing.T) {
		svc, _ := newRuntimeAdmissionService(t, "exited")
		server := &storage.Server{
			ID: "runtime-stored-running", Name: "Stored Running", NodeID: "local",
			Status: storage.StatusRunning, ContainerID: "live",
		}
		err := svc.confirmStoppedForRuntimeChange(ctx, server)
		require.Error(t, err)
		require.Equal(t, connect.CodeFailedPrecondition, connect.CodeOf(err))
	})

	t.Run("stored and observed stopped admits the direct apply", func(t *testing.T) {
		svc, _ := newRuntimeAdmissionService(t, "exited")
		server := &storage.Server{
			ID: "runtime-observed-stopped", Name: "Observed Stopped", NodeID: "local",
			Status: storage.StatusStopped, ContainerID: "live",
		}
		require.NoError(t, svc.confirmStoppedForRuntimeChange(ctx, server))
	})
}

func TestUpdateServerUnchangedMetadataSucceedsDespiteStaleStopped(t *testing.T) {
	ctx := context.Background()
	svc, store := newRuntimeAdmissionService(t, "running")
	server := &storage.Server{
		ID: "runtime-stale-metadata", Name: "Before", NodeID: "local",
		Status: storage.StatusStopped, ContainerID: "live",
		Port: 25565, MaxPlayers: 20, Memory: 1024,
		MCVersion: "1.21.1", ModLoader: storage.ModLoaderFabric, DockerImage: "java21",
	}
	require.NoError(t, store.CreateServer(ctx, server))
	require.NoError(t, store.SaveServerConfig(ctx, store.CreateDefaultServerConfig(server.ID)))

	_, err := svc.UpdateServer(ctx, connect.NewRequest(&v1.UpdateServerRequest{
		Id: server.ID, Name: "After", Description: "updated",
	}))
	require.NoError(t, err, "name and description stay immediate and do not need a stopped confirmation")

	live, err := store.GetServer(ctx, server.ID)
	require.NoError(t, err)
	require.Equal(t, "After", live.Name)
	require.Equal(t, "updated", live.Description)
	require.Equal(t, "live", live.ContainerID)
}
