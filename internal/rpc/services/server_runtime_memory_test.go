// SPDX-License-Identifier: MPL-2.0

package services

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	v1 "carbonmine.dev/panel/gen/go/carbonpanel/v1"
	storage "carbonmine.dev/panel/internal/db"
	"carbonmine.dev/panel/internal/docker"
	"carbonmine.dev/panel/internal/domain/jvmmemory"
	"connectrpc.com/connect"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"
)

func TestStageServerRuntimeMemoryWhileActiveOnlyWritesTheReviewedBatch(t *testing.T) {
	ctx := context.Background()
	svc, _ := newDockerPrivilegeTestService(t)
	svc.hostMemoryMB = func(context.Context, string) (int64, error) { return 16 * 1024, nil }
	server := &storage.Server{
		ID: "runtime-memory-active", Name: "Memory Active", NodeID: "test-node",
		Status: storage.StatusRunning, ContainerID: "container-live", Memory: 2048,
		MCVersion: "1.21.1", ModLoader: storage.ModLoaderVanilla, DataPath: t.TempDir(),
	}
	store := svc.store
	require.NoError(t, store.CreateServer(ctx, server))
	require.NoError(t, store.SaveServerConfig(ctx, store.CreateDefaultServerConfig(server.ID)))

	res, err := svc.StageServerRuntimeUpdate(ctx, connect.NewRequest(&v1.StageServerRuntimeUpdateRequest{
		ServerId: server.ID,
		Patch:    &v1.ServerRuntimePatch{Memory: proto.Int32(2045)},
	}))
	require.NoError(t, err)
	require.True(t, res.Msg.GetStaged())
	require.True(t, res.Msg.GetBatch().GetOpen())
	require.Equal(t, v1.ConfigApplyWindow_CONFIG_APPLY_WINDOW_NEXT_RESTART, res.Msg.GetBatch().GetWindow())
	require.Len(t, res.Msg.GetBatch().GetItems(), 1)
	require.Equal(t, "runtime", res.Msg.GetBatch().GetItems()[0].GetKind())
	require.Equal(t, "Memory: 2045 MB", res.Msg.GetBatch().GetItems()[0].GetSummary())

	live, err := store.GetServer(ctx, server.ID)
	require.NoError(t, err)
	require.Equal(t, 2048, live.Memory, "staging must not write the live allocation")
	require.Equal(t, storage.StatusRunning, live.Status)
	require.Equal(t, "container-live", live.ContainerID)
	cfg, err := store.GetServerConfig(ctx, server.ID)
	require.NoError(t, err)
	require.Nil(t, cfg.MaxMemory, "staging must not rewrite the config mirror")

	appended, err := svc.StageServerRuntimeUpdate(ctx, connect.NewRequest(&v1.StageServerRuntimeUpdateRequest{
		ServerId:              server.ID,
		Patch:                 &v1.ServerRuntimePatch{Memory: proto.Int32(2045)},
		ExpectedBatchId:       res.Msg.GetBatch().GetBatchId(),
		ExpectedBatchRevision: res.Msg.GetBatch().GetRevision(),
	}))
	require.NoError(t, err)
	require.Len(t, appended.Msg.GetBatch().GetItems(), 1, "an identical reviewed append does not duplicate the item")

	_, err = svc.StageServerRuntimeUpdate(ctx, connect.NewRequest(&v1.StageServerRuntimeUpdateRequest{
		ServerId:              server.ID,
		Patch:                 &v1.ServerRuntimePatch{Memory: proto.Int32(3000)},
		ExpectedBatchId:       res.Msg.GetBatch().GetBatchId(),
		ExpectedBatchRevision: res.Msg.GetBatch().GetRevision() + 1,
	}))
	require.Equal(t, connect.CodeFailedPrecondition, connect.CodeOf(err), "a stale reviewed revision is refused")
	live, err = store.GetServer(ctx, server.ID)
	require.NoError(t, err)
	require.Equal(t, 2048, live.Memory, "a stale refusal never mutates the live row")
}

func TestStageServerRuntimeMemoryRefusesNonPositiveValue(t *testing.T) {
	ctx := context.Background()
	server := &storage.Server{ID: "runtime-memory-zero", Name: "Memory Zero", Status: storage.StatusRunning, Memory: 2048}
	svc, store := newRuntimeStageService(t, server)

	_, err := svc.StageServerRuntimeUpdate(ctx, connect.NewRequest(&v1.StageServerRuntimeUpdateRequest{
		ServerId: server.ID,
		Patch:    &v1.ServerRuntimePatch{Memory: proto.Int32(0)},
	}))
	require.Equal(t, connect.CodeInvalidArgument, connect.CodeOf(err))
	open, openErr := store.OpenUpdateBatch(ctx, server.ID)
	require.NoError(t, openErr)
	require.Nil(t, open)
}

func TestStageServerRuntimeMemoryCapacityRefusalIsVisible(t *testing.T) {
	ctx := context.Background()
	svc, _ := newDockerPrivilegeTestService(t)
	svc.hostMemoryMB = func(context.Context, string) (int64, error) { return 4096, nil }
	server := &storage.Server{
		ID: "runtime-memory-capacity", Name: "Memory Capacity", NodeID: "test-node",
		Status: storage.StatusRunning, ContainerID: "container-live", Memory: 2048,
		MCVersion: "1.21.1", ModLoader: storage.ModLoaderVanilla,
	}
	require.NoError(t, svc.store.CreateServer(ctx, server))
	cfg := svc.store.CreateDefaultServerConfig(server.ID)
	require.NoError(t, svc.store.SaveServerConfig(ctx, cfg))

	_, err := svc.StageServerRuntimeUpdate(ctx, connect.NewRequest(&v1.StageServerRuntimeUpdateRequest{
		ServerId: server.ID,
		Patch:    &v1.ServerRuntimePatch{Memory: proto.Int32(6144)},
	}))
	require.Equal(t, connect.CodeResourceExhausted, connect.CodeOf(err))
	require.Contains(t, err.Error(), "lacks memory capacity", "the refusal names the owning node limit")
	open, openErr := svc.store.OpenUpdateBatch(ctx, server.ID)
	require.NoError(t, openErr)
	require.Nil(t, open, "a refused capacity stage creates no batch")
}

// memoryDockerAPI serves one stopped tracked container and captures the
// replacement create request so a test can inspect the effective runtime.
func memoryDockerAPI(t *testing.T) (*httptest.Server, *[]map[string]any, *sync.Mutex) {
	t.Helper()
	var mu sync.Mutex
	var creates []map[string]any
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/_ping":
			w.Header().Set("Api-Version", "1.45")
			w.Header().Set("Ostype", "linux")
		case strings.HasSuffix(r.URL.Path, "/info"):
			_, _ = w.Write([]byte(`{"MemTotal":17179869184}`))
		case strings.Contains(r.URL.Path, "/images/") && strings.HasSuffix(r.URL.Path, "/json"):
			_, _ = w.Write([]byte(`{"Id":"sha256:fixture"}`))
		case strings.HasSuffix(r.URL.Path, "/containers/json"):
			_, _ = w.Write([]byte(`[]`))
		case strings.Contains(r.URL.Path, "/containers/") && strings.HasSuffix(r.URL.Path, "/json"):
			_, _ = w.Write([]byte(`{"Id":"observed","Name":"/observed","State":{"Running":false,"Status":"exited"}}`))
		case strings.HasSuffix(r.URL.Path, "/containers/create"):
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			creates = append(creates, body)
			mu.Unlock()
			w.WriteHeader(http.StatusCreated)
			_, _ = fmt.Fprintf(w, `{"Id":"replacement-%d"}`, len(creates))
		case strings.HasSuffix(r.URL.Path, "/wait"):
			_, _ = w.Write([]byte(`{"StatusCode":0}`))
		case r.Method == http.MethodPost || r.Method == http.MethodDelete:
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(api.Close)
	return api, &creates, &mu
}

func TestStartServerPublishesStagedMemoryIntoTheDockerRuntime(t *testing.T) {
	ctx := context.Background()
	svc, _ := newDockerPrivilegeTestService(t)
	api, creates, mu := memoryDockerAPI(t)
	_ = svc.docker.Close()
	client, err := docker.NewClient("tcp://"+strings.TrimPrefix(api.URL, "http://"), svc.log)
	require.NoError(t, err)
	defer func() { _ = client.Close() }()
	svc.docker, svc.pool = client, nil

	started := time.Now().Add(-time.Hour).Truncate(time.Second)
	server := &storage.Server{
		ID: "runtime-memory-publish", Name: "Memory Publish", NodeID: "test-node",
		Status: storage.StatusStopped, ContainerID: "observed", DataPath: t.TempDir(),
		Port: 25761, Memory: 2048, MCVersion: "1.21.1", ModLoader: storage.ModLoaderVanilla,
		DockerImage: "java21", LastStarted: &started,
	}
	require.NoError(t, svc.store.CreateServer(ctx, server))
	require.NoError(t, svc.store.SaveServerConfig(ctx, svc.store.CreateDefaultServerConfig(server.ID)))

	_, err = svc.StageServerRuntimeUpdate(ctx, connect.NewRequest(&v1.StageServerRuntimeUpdateRequest{
		ServerId: server.ID,
		Patch:    &v1.ServerRuntimePatch{Memory: proto.Int32(2045)},
	}))
	require.NoError(t, err)
	mu.Lock()
	require.Empty(t, *creates, "staging must not create or replace a container")
	mu.Unlock()

	_, err = svc.StartServer(ctxWithRole("operator"), connect.NewRequest(&v1.StartServerRequest{Id: server.ID}))
	require.NoError(t, err)

	mu.Lock()
	require.Len(t, *creates, 1, "the next start replaces the container once")
	body := (*creates)[0]
	mu.Unlock()

	hostConfig, ok := body["HostConfig"].(map[string]any)
	require.True(t, ok)
	want := jvmmemory.CalculateMemoryAllocation(2045)
	_, wantBytes := jvmmemory.EnsureMemoryHeadroom(want.MaxMemoryMB, want.ContainerLimitMB)
	require.EqualValues(t, wantBytes, hostConfig["Memory"])
	require.EqualValues(t, wantBytes, hostConfig["MemorySwap"])

	env, ok := body["Env"].([]any)
	require.True(t, ok)
	require.Contains(t, env, "MAX_MEMORY="+want.MaxMemoryStr)
	require.Contains(t, env, "INIT_MEMORY="+want.InitMemoryStr)

	live, err := svc.store.GetServer(ctx, server.ID)
	require.NoError(t, err)
	require.Equal(t, 2045, live.Memory)
	liveCfg, err := svc.store.GetServerConfig(ctx, server.ID)
	require.NoError(t, err)
	require.NotNil(t, liveCfg.MaxMemory)
	require.Equal(t, want.MaxMemoryStr, *liveCfg.MaxMemory)
}

func TestRestartServerRefusesStagedMemoryBeforeApplyingMixedConfig(t *testing.T) {
	ctx := context.Background()
	svc, _ := newDockerPrivilegeTestService(t)
	server := &storage.Server{
		ID: "runtime-memory-restart-mixed", Name: "Memory Restart Mixed", NodeID: "test-node",
		Status: storage.StatusStopped, ContainerID: "stopped", DataPath: t.TempDir(),
		Port: 25763, Memory: 2048, MCVersion: "1.21.1", ModLoader: storage.ModLoaderVanilla,
		DockerImage: "java21",
	}
	require.NoError(t, svc.store.CreateServer(ctx, server))
	cfg := svc.store.CreateDefaultServerConfig(server.ID)
	liveMOTD, memory, customMax, customInit := "live motd", "2048M", "5000M", "2500M"
	cfg.MOTD, cfg.Memory, cfg.MaxMemory, cfg.InitMemory = &liveMOTD, &memory, &customMax, &customInit
	require.NoError(t, svc.store.SaveServerConfig(ctx, cfg))

	node, err := svc.store.GetNode(ctx, "test-node")
	require.NoError(t, err)
	node.MaxMemoryMB = 8192
	require.NoError(t, svc.store.UpdateNode(ctx, node))

	_, err = svc.StageServerRuntimeUpdate(ctx, connect.NewRequest(&v1.StageServerRuntimeUpdateRequest{
		ServerId: server.ID,
		Patch:    &v1.ServerRuntimePatch{Memory: proto.Int32(4096)},
	}))
	require.NoError(t, err)
	_, err = svc.store.StageServerConfigUpdate(ctx, server.ID, map[string]any{
		"motd": "staged motd",
	}, storage.UpdateWindowNextRestart, nil, 0)
	require.NoError(t, err, "the mixed runtime/config batch is the reviewed unit")

	node, err = svc.store.GetNode(ctx, "test-node")
	require.NoError(t, err)
	node.MaxMemoryMB = 3000
	require.NoError(t, svc.store.UpdateNode(ctx, node))

	_, err = svc.RestartServer(ctxWithRole("operator"), connect.NewRequest(&v1.RestartServerRequest{Id: server.ID}))
	require.Equal(t, connect.CodeResourceExhausted, connect.CodeOf(err), "capacity is rechecked before any config record apply")

	live, err := svc.store.GetServer(ctx, server.ID)
	require.NoError(t, err)
	require.Equal(t, 2048, live.Memory, "the applied memory is compensated")
	require.Equal(t, "stopped", live.ContainerID, "a refused restart does not touch the container")
	require.Equal(t, storage.StatusStopped, live.Status)
	liveCfg, err := svc.store.GetServerConfig(ctx, server.ID)
	require.NoError(t, err)
	require.Equal(t, liveMOTD, *liveCfg.MOTD, "the staged config was never applied")
	require.Equal(t, memory, *liveCfg.Memory, "the exact pre-publication mirror is restored")
	require.Equal(t, customMax, *liveCfg.MaxMemory)
	require.Equal(t, customInit, *liveCfg.InitMemory)

	runtimeRows, err := svc.store.ListStagedRuntimeChanges(ctx, server.ID, storage.StagedStatusStaged)
	require.NoError(t, err)
	require.Len(t, runtimeRows, 1, "the reviewed memory change stays staged for retry")
	configRows, err := svc.store.ListStagedConfigChanges(ctx, server.ID, storage.StagedStatusStaged)
	require.NoError(t, err)
	require.Len(t, configRows, 1, "the mixed batch keeps its config item staged")
	open, err := svc.store.OpenUpdateBatch(ctx, server.ID)
	require.NoError(t, err)
	require.NotNil(t, open, "the whole mixed batch remains open for review")
}

func TestStartServerRevalidatesStagedMemoryAndCompensatesOnCapacityLoss(t *testing.T) {
	ctx := context.Background()
	svc, _ := newDockerPrivilegeTestService(t)
	server := &storage.Server{
		ID: "runtime-memory-shrink", Name: "Memory Shrink", NodeID: "test-node",
		Status: storage.StatusStopped, ContainerID: "stopped", DataPath: t.TempDir(),
		Port: 25762, Memory: 2048, MCVersion: "1.21.1", ModLoader: storage.ModLoaderVanilla,
		DockerImage: "java21",
	}
	require.NoError(t, svc.store.CreateServer(ctx, server))
	require.NoError(t, svc.store.SaveServerConfig(ctx, svc.store.CreateDefaultServerConfig(server.ID)))

	_, err := svc.StageServerRuntimeUpdate(ctx, connect.NewRequest(&v1.StageServerRuntimeUpdateRequest{
		ServerId: server.ID,
		Patch:    &v1.ServerRuntimePatch{Memory: proto.Int32(4096)},
	}))
	require.NoError(t, err)

	node, err := svc.store.GetNode(ctx, "test-node")
	require.NoError(t, err)
	node.MaxMemoryMB = 3000
	require.NoError(t, svc.store.UpdateNode(ctx, node))

	_, err = svc.StartServer(ctxWithRole("operator"), connect.NewRequest(&v1.StartServerRequest{Id: server.ID}))
	require.Equal(t, connect.CodeResourceExhausted, connect.CodeOf(err), "publication revalidates the requested memory")
	live, getErr := svc.store.GetServer(ctx, server.ID)
	require.NoError(t, getErr)
	require.Equal(t, 2048, live.Memory, "a refused publication compensates the applied memory")
	rows, listErr := svc.store.ListStagedRuntimeChanges(ctx, server.ID, storage.StagedStatusStaged)
	require.NoError(t, listErr)
	require.Len(t, rows, 1, "the reviewed memory change stays staged for retry")
}
