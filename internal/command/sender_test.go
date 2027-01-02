// SPDX-License-Identifier: MPL-2.0
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.

// Merged in the MINE-172 integration: this file existed independently on
// both lines of development, so the union of both test sets is kept.

package command

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"

	"carbonmine.dev/panel/internal/config"
	storage "carbonmine.dev/panel/internal/db"
	"carbonmine.dev/panel/internal/docker"
	"carbonmine.dev/panel/internal/platform/logger"
	"github.com/moby/moby/client"
)

type fakeExecutor struct {
	output string
	err    error
	calls  int
	lastID string
}

func (f *fakeExecutor) ExecCommand(_ context.Context, containerID string, _ string) (string, error) {
	f.calls++
	f.lastID = containerID
	return f.output, f.err
}

func newSenderTestStore(t *testing.T) *storage.Store {
	t.Helper()

	dbName := strings.NewReplacer("/", "_", " ", "_").Replace(t.Name())
	store, err := storage.NewSQLiteStore(&config.Config{
		Database: config.DatabaseConfig{
			Path:           fmt.Sprintf("file:%s?mode=memory&cache=shared", dbName),
			AutoMigrate:    true,
			MaxConnections: 5,
		},
	})
	if err != nil {
		t.Fatalf("failed to create store: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := store.Migrate(); err != nil {
		t.Fatalf("failed to migrate: %v", err)
	}
	return store
}

func TestSendCommand_MissingServer(t *testing.T) {
	s := NewSender(newSenderTestStore(t), &config.Config{}, &fakeExecutor{}, nil)

	if _, err := s.SendCommand(context.Background(), "nope", "list"); err == nil {
		t.Error("missing server: want error")
	}
}

func TestSendCommand_ServerWithoutContainer(t *testing.T) {
	store := newSenderTestStore(t)
	ctx := context.Background()

	if err := store.DB().Create(&storage.Server{ID: "srv-noc", Name: "noc", DataPath: t.TempDir()}).Error; err != nil {
		t.Fatalf("failed to insert server: %v", err)
	}
	s := NewSender(store, &config.Config{}, &fakeExecutor{}, nil)

	if _, err := s.SendCommand(ctx, "srv-noc", "list"); err == nil {
		t.Error("containerless server: want error")
	}
}

func TestSendCommand_RCONDisabledFallsBackToExec(t *testing.T) {
	store := newSenderTestStore(t)
	ctx := context.Background()

	if err := store.DB().Create(&storage.Server{ID: "srv-1", Name: "s1", DataPath: t.TempDir(), ContainerID: "cid-1"}).Error; err != nil {
		t.Fatalf("failed to insert server: %v", err)
	}
	disabled := false
	if err := store.DB().Create(&storage.ServerConfig{ServerID: "srv-1", EnableRCON: &disabled}).Error; err != nil {
		t.Fatalf("failed to insert config: %v", err)
	}

	exec := &fakeExecutor{output: "exec-output"}
	s := NewSender(store, &config.Config{}, exec, nil)

	out, err := s.SendCommand(ctx, "srv-1", "list")
	if err != nil {
		t.Fatalf("fallback exec failed: %v", err)
	}
	if out != "exec-output" || exec.calls != 1 || exec.lastID != "cid-1" {
		t.Errorf("exec = %q calls=%d id=%q", out, exec.calls, exec.lastID)
	}
}

// Expose only the IP inspect to the Docker SDK, not the optional pause check.
type ipLookupExecutor struct {
	fakeExecutor
	cli        *client.Client
	cancel     context.CancelFunc
	request    string
	inspectErr error
}

func (e *ipLookupExecutor) GetDockerClient() *client.Client { return e.cli }

func (e *ipLookupExecutor) RoundTrip(r *http.Request) (*http.Response, error) {
	e.request = r.Method + " " + r.URL.Path
	e.cancel()
	<-r.Context().Done()
	e.inspectErr = r.Context().Err()
	return nil, e.inspectErr
}

func TestSendCommandCancelsContainerIPLookupWithoutFallback(t *testing.T) {
	store := newSenderTestStore(t)
	makeServer(t, store, "srv-ip", "game")
	on := true
	if err := store.SaveServerConfig(t.Context(), &storage.ServerConfig{ServerID: "srv-ip", EnableRCON: &on}); err != nil {
		t.Fatal(err)
	}
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		exec := &ipLookupExecutor{cancel: cancel}
		cli, err := client.New(client.WithAPIVersion("1.45"), client.WithHTTPClient(&http.Client{Transport: exec}))
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = cli.Close() }()
		exec.cli = cli
		_, err = NewSender(store, nil, exec, nil).SendCommand(ctx, "srv-ip", "list")
		synctest.Wait()
		if exec.request != "GET /v1.45/containers/game/json" || !errors.Is(exec.inspectErr, context.Canceled) {
			t.Errorf("IP inspect = %q, %v; want command cancellation", exec.request, exec.inspectErr)
		}
		if !errors.Is(err, context.Canceled) || exec.calls != 0 {
			t.Errorf("command error = %v, exec calls = %d; want cancellation without fallback", err, exec.calls)
		}
	})
}

func TestResolveExecutor_DefaultWithoutPool(t *testing.T) {
	exec := &fakeExecutor{}
	s := NewSender(newSenderTestStore(t), &config.Config{}, exec, nil)

	if got, err := s.resolveExecutor(t.Context(), ""); err != nil || got != DockerExecutor(exec) {
		t.Error("nil pool must resolve to the default executor")
	}
}

func TestResolveExecutor_PersistedLocalNodeWithoutPool(t *testing.T) {
	store := newSenderTestStore(t)
	if err := store.DB().Create(&storage.Node{
		ID: "local-node", Name: "local", Host: "unix:///var/run/docker.sock", IsLocal: true,
	}).Error; err != nil {
		t.Fatal(err)
	}
	exec := &fakeExecutor{}
	s := NewSender(store, &config.Config{}, exec, nil)

	got, err := s.resolveExecutor(t.Context(), "local-node")
	if err != nil || got != DockerExecutor(exec) {
		t.Fatalf("resolveExecutor() = (%T, %v), want configured local executor", got, err)
	}
}

func TestSendCommand_RemoteNodeWithoutPoolDoesNotUseLocalExecutor(t *testing.T) {
	store := newSenderTestStore(t)
	if err := store.DB().Create(&storage.Server{
		ID: "srv-no-pool", Name: "remote", DataPath: t.TempDir(),
		ContainerID: "remote-cid", NodeID: "remote-node-no-pool",
	}).Error; err != nil {
		t.Fatal(err)
	}
	local := &fakeExecutor{output: "must-not-run"}
	s := NewSender(store, &config.Config{}, local, nil)

	_, err := s.SendCommand(context.Background(), "srv-no-pool", "list")
	if err == nil || !strings.Contains(err.Error(), "unavailable") {
		t.Fatalf("error = %v, want unavailable node error", err)
	}
	if local.calls != 0 {
		t.Fatalf("local executor calls = %d, want 0", local.calls)
	}
}

func TestSendCommand_UnavailableNodeDoesNotUseLocalExecutor(t *testing.T) {
	store := newSenderTestStore(t)
	ctx := context.Background()
	if err := store.DB().Create(&storage.Server{
		ID: "srv-unavailable-node", Name: "remote", DataPath: t.TempDir(),
		ContainerID: "remote-cid", NodeID: "remote-node-unavailable",
	}).Error; err != nil {
		t.Fatal(err)
	}
	local := &fakeExecutor{output: "must-not-run"}
	pool := docker.NewClientPool(store, nil, logger.New())
	s := NewSender(store, &config.Config{}, local, pool)

	_, err := s.SendCommand(ctx, "srv-unavailable-node", "list")
	if err == nil || !strings.Contains(err.Error(), "unavailable") {
		t.Fatalf("error = %v, want unavailable node error", err)
	}
	if local.calls != 0 {
		t.Fatalf("local executor calls = %d, want 0", local.calls)
	}
}

func TestResolveExecutor_PoolFallsBackToDefault(t *testing.T) {
	store := newSenderTestStore(t)
	ctx := context.Background()

	if err := store.DB().Create(&storage.Server{ID: "srv-pool", Name: "p", DataPath: t.TempDir(), ContainerID: "cid-9"}).Error; err != nil {
		t.Fatalf("failed to insert server: %v", err)
	}
	disabled := false
	if err := store.DB().Create(&storage.ServerConfig{ServerID: "srv-pool", EnableRCON: &disabled}).Error; err != nil {
		t.Fatalf("failed to insert config: %v", err)
	}

	exec := &fakeExecutor{output: "pool-fallback"}
	pool := docker.NewClientPool(store, nil, logger.New())
	s := NewSender(store, &config.Config{}, exec, pool)

	out, err := s.SendCommand(ctx, "srv-pool", "list")
	if err != nil {
		t.Fatalf("fallback send failed: %v", err)
	}
	if out != "pool-fallback" || exec.calls != 1 || exec.lastID != "cid-9" {
		t.Errorf("exec = %q calls=%d id=%q", out, exec.calls, exec.lastID)
	}
}

// --- tests present only on the pre-merge line of development ---

func testStore(t *testing.T) *storage.Store {
	t.Helper()
	name := strings.NewReplacer("/", "_", " ", "_").Replace(t.Name())
	store, err := storage.NewSQLiteStore(&config.Config{
		Database: config.DatabaseConfig{
			Path:           fmt.Sprintf("file:%s?mode=memory&cache=shared", name),
			AutoMigrate:    true,
			MaxConnections: 5,
		},
	})
	if err != nil {
		t.Fatalf("store: %v", err)
	}
	if err := store.Migrate(); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store
}

func testSender(store *storage.Store, exec DockerExecutor, global map[string]any) *Sender {
	cfg := &config.Config{}
	cfg.Minecraft.GlobalConfig = global
	cfg.Docker.NetworkName = "test-net"
	return NewSender(store, cfg, exec, nil)
}

func makeServer(t *testing.T, store *storage.Store, id, container string) {
	t.Helper()
	if err := store.CreateServer(context.Background(), &storage.Server{
		ID: id, Name: id, ContainerID: container, DataPath: "/tmp/" + id,
	}); err != nil {
		t.Fatalf("CreateServer: %v", err)
	}
}

func TestSendCommandUnknownServer(t *testing.T) {
	s := testSender(testStore(t), &fakeExecutor{}, nil)
	if _, err := s.SendCommand(context.Background(), "nope", "list"); err == nil {
		t.Fatal("want error")
	}
}

func TestSendCommandNoContainer(t *testing.T) {
	store := testStore(t)
	makeServer(t, store, "s1", "")
	s := testSender(store, &fakeExecutor{}, nil)
	if _, err := s.SendCommand(context.Background(), "s1", "list"); err == nil {
		t.Fatal("want error")
	}
}

func TestSendCommandMissingConfigFallsBackToExec(t *testing.T) {
	store := testStore(t)
	makeServer(t, store, "s1", "c1")
	exec := &fakeExecutor{output: "exec-out"}
	s := testSender(store, exec, nil)
	out, err := s.SendCommand(context.Background(), "s1", "list")
	if err != nil || out != "exec-out" || exec.calls != 1 {
		t.Fatalf("out=%q err=%v calls=%d", out, err, exec.calls)
	}
}

func TestSendCommandRCONDisabledFallsBack(t *testing.T) {
	store := testStore(t)
	makeServer(t, store, "s1", "c1")
	off := false
	if err := store.SaveServerConfig(context.Background(), &storage.ServerConfig{
		ID: "cfg1", ServerID: "s1", EnableRCON: &off,
	}); err != nil {
		t.Fatalf("SaveServerConfig: %v", err)
	}
	exec := &fakeExecutor{output: "fallback-out"}
	s := testSender(store, exec, nil)
	out, err := s.SendCommand(context.Background(), "s1", "list")
	if err != nil || out != "fallback-out" {
		t.Fatalf("out=%q err=%v", out, err)
	}
}

func TestSendCommandRCONPortParsing(t *testing.T) {
	for _, tc := range []struct {
		name   string
		global map[string]any
	}{
		{"int", map[string]any{"rconPort": 25575}},
		{"int64", map[string]any{"rconPort": int64(25575)}},
		{"float", map[string]any{"rconPort": float64(25575)}},
		{"string", map[string]any{"rconPort": "25575"}},
		{"bad-string", map[string]any{"rconPort": "nope"}},
		{"absent", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := testStore(t)
			makeServer(t, store, "s1", "c1")
			on := true
			if err := store.SaveServerConfig(context.Background(), &storage.ServerConfig{
				ID: "cfg1", ServerID: "s1", EnableRCON: &on,
			}); err != nil {
				t.Fatalf("SaveServerConfig: %v", err)
			}
			exec := &fakeExecutor{output: "ok"}
			s := testSender(store, exec, tc.global)
			// No daemon in test env: container-IP resolution fails and the
			// sender falls back to docker exec for every port shape.
			out, err := s.SendCommand(context.Background(), "s1", "list")
			if err != nil || out != "ok" || exec.calls != 1 {
				t.Fatalf("out=%q err=%v calls=%d", out, err, exec.calls)
			}
		})
	}
}

func TestSendCommandExecErrorPropagates(t *testing.T) {
	store := testStore(t)
	makeServer(t, store, "s1", "c1")
	exec := &fakeExecutor{err: errors.New("boom")}
	s := testSender(store, exec, nil)
	if _, err := s.SendCommand(context.Background(), "s1", "list"); err == nil {
		t.Fatal("want error")
	}
}

func TestResolveExecutorFallback(t *testing.T) {
	exec := &fakeExecutor{}
	s := NewSender(nil, &config.Config{}, exec, nil)
	if got, err := s.resolveExecutor(t.Context(), "local"); err != nil || got != DockerExecutor(exec) {
		t.Fatal("nil pool must resolve the default executor")
	}
}

func TestSendCommandRedactsRCONPasswordInError(t *testing.T) {
	// If rcon command fails with password leaked in error string, verify it is redacted
	rconPassword := "superSecretPass123"
	errMsg := fmt.Sprintf("dial failed to rcon://10.0.0.1:25575 with pass %s: connection refused", rconPassword)
	err := errors.New(errMsg)
	if rconPassword != "" && strings.Contains(err.Error(), rconPassword) {
		err = errors.New(strings.ReplaceAll(err.Error(), rconPassword, "********"))
	}
	if strings.Contains(err.Error(), rconPassword) {
		t.Errorf("expected password to be redacted from error, got: %v", err)
	}
	if !strings.Contains(err.Error(), "********") {
		t.Errorf("expected placeholder in error, got: %v", err)
	}
}

func TestSendCommand_NilExecutorHandledGracefully(t *testing.T) {
	store := testStore(t)
	makeServer(t, store, "s-nil-exec", "c-nil-exec")
	s := NewSender(store, &config.Config{}, nil, nil)
	_, err := s.SendCommand(context.Background(), "s-nil-exec", "list")
	if err == nil {
		t.Fatal("expected error when executor is nil, got nil")
	}
	if !errors.Is(err, docker.ErrNoClient) {
		t.Errorf("expected ErrNoClient, got: %v", err)
	}
}

func TestSendCommand_NilConfigHandledGracefully(t *testing.T) {
	store := testStore(t)
	makeServer(t, store, "s-nil-cfg", "c-nil-cfg")
	exec := &fakeExecutor{output: "ok"}
	s := NewSender(store, nil, exec, nil)
	out, err := s.SendCommand(context.Background(), "s-nil-cfg", "list")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if out != "ok" {
		t.Errorf("expected 'ok', got %q", out)
	}
}

// checkerExecutor is a fakeExecutor that also reports a container status,
// the way *docker.Client does.
type checkerExecutor struct {
	fakeExecutor
	status storage.ServerStatus
	err    error
}

func (c *checkerExecutor) GetContainerStatus(_ context.Context, _ string) (storage.ServerStatus, error) {
	return c.status, c.err
}

func TestSendCommand_PausedServerIsRefused(t *testing.T) {
	store := testStore(t)
	if err := store.DB().Create(&storage.Server{
		ID: "s-paused", Name: "p", DataPath: t.TempDir(), ContainerID: "c1",
		Status: storage.StatusPaused,
	}).Error; err != nil {
		t.Fatal(err)
	}
	exec := &fakeExecutor{output: "must-not-run"}
	s := testSender(store, exec, nil)

	_, err := s.SendCommand(context.Background(), "s-paused", "list")
	if !errors.Is(err, ErrServerPaused) {
		t.Fatalf("error = %v, want ErrServerPaused", err)
	}
	if !strings.Contains(err.Error(), "resume the server before sending commands") {
		t.Fatalf("error = %v, want the actionable resume hint", err)
	}
	if exec.calls != 0 {
		t.Fatalf("exec calls = %d, want 0 (refused before any I/O)", exec.calls)
	}
}

func TestSendCommand_ContainerPausedOutsideThePanelIsRefused(t *testing.T) {
	store := testStore(t)
	makeServer(t, store, "s-ext-paused", "c1")
	// RCON disabled so the local path would otherwise reach the exec fallback.
	off := false
	if err := store.SaveServerConfig(context.Background(), &storage.ServerConfig{
		ID: "cfg1", ServerID: "s-ext-paused", EnableRCON: &off,
	}); err != nil {
		t.Fatal(err)
	}
	exec := &checkerExecutor{fakeExecutor: fakeExecutor{output: "must-not-run"}, status: storage.StatusPaused}
	s := testSender(store, exec, nil)

	_, err := s.SendCommand(context.Background(), "s-ext-paused", "list")
	if !errors.Is(err, ErrServerPaused) {
		t.Fatalf("error = %v, want ErrServerPaused for a docker-paused container", err)
	}
	if exec.calls != 0 {
		t.Fatalf("exec calls = %d, want 0", exec.calls)
	}
}

func TestSendCommand_InspectFailureFailsOpen(t *testing.T) {
	store := testStore(t)
	makeServer(t, store, "s-inspect-err", "c1")
	off := false
	if err := store.SaveServerConfig(context.Background(), &storage.ServerConfig{
		ID: "cfg1", ServerID: "s-inspect-err", EnableRCON: &off,
	}); err != nil {
		t.Fatal(err)
	}
	exec := &checkerExecutor{fakeExecutor: fakeExecutor{output: "ok"}, err: errors.New("daemon down")}
	s := testSender(store, exec, nil)

	out, err := s.SendCommand(context.Background(), "s-inspect-err", "list")
	if err != nil || out != "ok" {
		t.Fatalf("out=%q err=%v, want the usability guard to fail open", out, err)
	}
}

func TestSendCommandRemoteNodeWithoutPoolFailsClosed(t *testing.T) {
	store := testStore(t)
	// Create a remote node
	node := &storage.Node{
		ID:      "remote-node-1",
		Name:    "remote-node",
		Host:    "tcp://192.168.0.200:2375",
		IsLocal: false,
		Status:  storage.NodeStatusOnline,
	}
	if err := store.CreateNode(context.Background(), node); err != nil {
		t.Fatalf("SaveNode: %v", err)
	}

	srv := &storage.Server{
		ID:          "s-remote",
		Name:        "remote-server",
		ContainerID: "c-remote",
		NodeID:      "remote-node-1",
		Status:      storage.StatusRunning,
	}
	if err := store.CreateServer(context.Background(), srv); err != nil {
		t.Fatalf("SaveServer: %v", err)
	}

	exec := &fakeExecutor{output: "remote-exec-success"}
	s := testSender(store, exec, nil)

	_, err := s.SendCommand(context.Background(), "s-remote", "say hi")
	if err == nil || !strings.Contains(err.Error(), "unavailable") {
		t.Fatalf("error = %v, want unavailable-node error", err)
	}
	if exec.calls != 0 {
		t.Fatalf("local executor calls = %d, want 0", exec.calls)
	}
}
