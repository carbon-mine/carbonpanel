// SPDX-License-Identifier: MPL-2.0
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.

package services

import (
	"context"
	"testing"

	v1 "carbonmine.dev/panel/gen/go/carbonpanel/v1"
	"carbonmine.dev/panel/internal/config"
	storage "carbonmine.dev/panel/internal/db"
	"carbonmine.dev/panel/internal/platform/logger"
	"connectrpc.com/connect"
	"google.golang.org/protobuf/proto"
)

// wholeFormUpdateRequest mirrors the Overview editor's legacy payload: every
// editable field is present, including unchanged max players, extra ports and
// Docker overrides. UpdateServer must compare effective values so this request
// cannot recreate a container on its own.
func wholeFormUpdateRequest(server *storage.Server) *v1.UpdateServerRequest {
	ports := make([]*v1.AdditionalPort, len(server.AdditionalPorts))
	for i, port := range server.AdditionalPorts {
		if port == nil {
			continue
		}
		ports[i] = proto.Clone(port).(*v1.AdditionalPort)
	}
	var overrides *v1.DockerOverrides
	if server.DockerOverrides != nil {
		overrides = proto.Clone(server.DockerOverrides).(*v1.DockerOverrides)
	}
	return &v1.UpdateServerRequest{
		Id:                      server.ID,
		Name:                    server.Name,
		Description:             server.Description,
		Port:                    int32Ptr(int32(server.Port)),
		MaxPlayers:              int32(server.MaxPlayers),
		Memory:                  int32(server.Memory),
		ModLoader:               string(server.ModLoader),
		McVersion:               server.MCVersion,
		LoaderVersion:           strPtr(server.LoaderVersion),
		DockerImage:             server.DockerImage,
		Detached:                boolPtr(server.Detached),
		AutoStart:               boolPtr(server.AutoStart),
		TpsCommand:              strPtr(server.TPSCommand),
		AutoHibernate:           boolPtr(server.AutoHibernate),
		IdleTimeoutMinutes:      int32Ptr(int32(server.IdleTimeoutMinutes)),
		AutoDeepSleep:           boolPtr(server.AutoDeepSleep),
		DeepSleepTimeoutMinutes: int32Ptr(int32(server.DeepSleepTimeoutMinutes)),
		AdditionalPorts:         ports,
		DockerOverrides:         overrides,
	}
}

func newWholeFormUpdateServer(t *testing.T) (*storage.Store, *storage.Server) {
	t.Helper()
	store := setupTestStore(t)
	server := &storage.Server{
		ID:            "whole-form-update",
		Name:          "Whole Form",
		Description:   "unchanged description",
		NodeID:        "test-node",
		Port:          25565,
		Memory:        2048,
		MaxPlayers:    20,
		ContainerID:   "existing-container",
		Status:        storage.StatusRunning,
		DataPath:      t.TempDir(),
		MCVersion:     "1.21.1",
		ModLoader:     storage.ModLoaderFabric,
		LoaderVersion: "0.16.5",
		DockerImage:   "itzg/minecraft-server:java21",
		AdditionalPorts: []*v1.AdditionalPort{{
			Name:          "BlueMap",
			ContainerPort: 8100,
			HostPort:      28100,
			Protocol:      "tcp",
			ExposePublic:  true,
		}},
		DockerOverrides: &v1.DockerOverrides{
			Environment: map[string]string{"VIEW_DISTANCE": "12"},
		},
	}
	if err := store.CreateServer(context.Background(), server); err != nil {
		t.Fatalf("create server fixture: %v", err)
	}
	if err := store.SaveServerConfig(context.Background(), store.CreateDefaultServerConfig(server.ID)); err != nil {
		t.Fatalf("save server config fixture: %v", err)
	}
	return store, server
}

func TestUpdateServer_WholeFormWithoutEffectiveChangesDoesNotRecreate(t *testing.T) {
	tests := []struct {
		name         string
		mutate       func(*v1.UpdateServerRequest)
		wantName     string
		wantPortName string
	}{
		{
			name:     "byte-for-byte unchanged",
			wantName: "Whole Form",
		},
		{
			name: "rename only",
			mutate: func(req *v1.UpdateServerRequest) {
				req.Name = "Renamed Server"
			},
			wantName: "Renamed Server",
		},
		{
			name: "metadata mixed with unchanged stop-bound fields",
			mutate: func(req *v1.UpdateServerRequest) {
				req.Name = "Metadata Renamed"
				req.Description = "new description"
				req.AutoStart = boolPtr(false)
				req.AutoHibernate = boolPtr(true)
				req.IdleTimeoutMinutes = int32Ptr(15)
			},
			wantName: "Metadata Renamed",
		},
		{
			name: "additional port label only",
			mutate: func(req *v1.UpdateServerRequest) {
				req.AdditionalPorts[0].Name = "Map"
			},
			wantName:     "Whole Form",
			wantPortName: "Map",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			store, server := newWholeFormUpdateServer(t)
			defer func() { _ = store.Close() }()
			// A nil Docker client makes any attempted recreation fail loudly, so
			// a successful save is proof that the unchanged whole form stayed
			// immediate.
			svc := &ServerService{store: store, config: &config.Config{}, log: logger.New()}

			request := wholeFormUpdateRequest(server)
			if tc.mutate != nil {
				tc.mutate(request)
			}
			if _, err := svc.UpdateServer(ctxWithRole("operator"), connect.NewRequest(request)); err != nil {
				t.Fatalf("UpdateServer() error = %v; unchanged or metadata-only fields must not recreate", err)
			}

			updated, err := store.GetServer(context.Background(), server.ID)
			if err != nil {
				t.Fatalf("reload server: %v", err)
			}
			if updated.Name != tc.wantName {
				t.Fatalf("stored name = %q, want %q", updated.Name, tc.wantName)
			}
			if updated.Status != storage.StatusRunning {
				t.Fatalf("stored status = %q, want running (no recreation attempt)", updated.Status)
			}
			if updated.ContainerID != server.ContainerID {
				t.Fatalf("stored container ID = %q, want %q", updated.ContainerID, server.ContainerID)
			}
			if updated.MaxPlayers != server.MaxPlayers {
				t.Fatalf("stored max players = %d, want unchanged %d", updated.MaxPlayers, server.MaxPlayers)
			}
			if len(updated.AdditionalPorts) != 1 {
				t.Fatalf("stored additional ports = %d, want 1", len(updated.AdditionalPorts))
			}
			wantPortName := tc.wantPortName
			if wantPortName == "" {
				wantPortName = server.AdditionalPorts[0].Name
			}
			if updated.AdditionalPorts[0].Name != wantPortName {
				t.Fatalf("stored additional port name = %q, want %q", updated.AdditionalPorts[0].Name, wantPortName)
			}
			if updated.AdditionalPorts[0].HostPort != server.AdditionalPorts[0].HostPort {
				t.Fatalf("stored additional host port = %d, want unchanged %d", updated.AdditionalPorts[0].HostPort, server.AdditionalPorts[0].HostPort)
			}
		})
	}
}

func TestUpdateServer_EffectiveChangesRequireConfirmedStop(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*v1.UpdateServerRequest)
	}{
		{
			name: "max players",
			mutate: func(req *v1.UpdateServerRequest) {
				req.MaxPlayers = 30
			},
		},
		{
			name: "docker override value",
			mutate: func(req *v1.UpdateServerRequest) {
				req.DockerOverrides.Environment = map[string]string{"VIEW_DISTANCE": "16"}
			},
		},
		{
			name: "additional host port",
			mutate: func(req *v1.UpdateServerRequest) {
				req.AdditionalPorts[0].HostPort = 28101
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			store, server := newWholeFormUpdateServer(t)
			defer func() { _ = store.Close() }()
			svc := &ServerService{store: store, config: &config.Config{}, log: logger.New()}

			request := wholeFormUpdateRequest(server)
			tc.mutate(request)
			_, err := svc.UpdateServer(ctxWithRole("operator"), connect.NewRequest(request))
			// OSS-510's node-confirmed stopped admission covers every
			// restart-bound value, not only engine fields. A running server
			// must not be recreated by an immediate update; the refusal lands
			// before any write.
			if connErr, ok := err.(*connect.Error); !ok || connErr.Code() != connect.CodeFailedPrecondition {
				t.Fatalf("UpdateServer() error = %T %v, want CodeFailedPrecondition", err, err)
			}

			live, err := store.GetServer(context.Background(), server.ID)
			if err != nil {
				t.Fatalf("reload server: %v", err)
			}
			if live.MaxPlayers != server.MaxPlayers ||
				live.DockerOverrides.GetEnvironment()["VIEW_DISTANCE"] != "12" ||
				live.AdditionalPorts[0].HostPort != server.AdditionalPorts[0].HostPort {
				t.Fatalf("refused update wrote live values: %+v", live)
			}
		})
	}
}

func TestUpdateServer_ErrorStateRetriesRuntimeRecreation(t *testing.T) {
	t.Run("max players after failed recreation", func(t *testing.T) {
		store, server := newWholeFormUpdateServer(t)
		defer func() { _ = store.Close() }()
		svc := &ServerService{store: store, config: &config.Config{}, log: logger.New()}
		ctx := ctxWithRole("operator")

		// Seed the row a failed recreation leaves behind: the requested value is
		// already stored, the status is error and the old container id remains.
		server.MaxPlayers = 50
		server.Status = storage.StatusError
		if err := store.UpdateServer(context.Background(), server); err != nil {
			t.Fatalf("seed error-state server: %v", err)
		}

		// An identical retry changes no value, so the stopped admission gate does
		// not apply; the pending replacement is re-attempted.
		retry := &v1.UpdateServerRequest{Id: server.ID, MaxPlayers: 50}
		if _, err := svc.UpdateServer(ctx, connect.NewRequest(retry)); err == nil {
			t.Fatal("retry UpdateServer() error = nil; a failed recreation must be re-attempted")
		} else if connErr, ok := err.(*connect.Error); !ok || connErr.Code() != connect.CodeUnavailable {
			t.Fatalf("retry UpdateServer() error = %T %v, want CodeUnavailable", err, err)
		}

		// A further restart-bound change in the error state still needs a
		// node-confirmed stop, so it refuses before touching the row.
		changed := &v1.UpdateServerRequest{Id: server.ID, MaxPlayers: 60}
		if _, err := svc.UpdateServer(ctx, connect.NewRequest(changed)); err == nil {
			t.Fatal("changed UpdateServer() error = nil; a restart-bound change needs a confirmed stop")
		} else if connErr, ok := err.(*connect.Error); !ok || connErr.Code() != connect.CodeFailedPrecondition {
			t.Fatalf("changed UpdateServer() error = %T %v, want CodeFailedPrecondition", err, err)
		}

		retried, err := store.GetServer(context.Background(), server.ID)
		if err != nil {
			t.Fatalf("reload server after retry: %v", err)
		}
		if retried.Status != storage.StatusError {
			t.Fatalf("stored status after retry = %q, want error (container still unapplied)", retried.Status)
		}
		if retried.MaxPlayers != 50 {
			t.Fatalf("stored max players after retry = %d, want 50", retried.MaxPlayers)
		}
		if retried.ContainerID != "existing-container" {
			t.Fatalf("stored container ID after retry = %q, want the pre-recreation container", retried.ContainerID)
		}
	})

	tests := []struct {
		name    string
		request func(*storage.Server) *v1.UpdateServerRequest
	}{
		{
			name: "unchanged additional ports",
			request: func(server *storage.Server) *v1.UpdateServerRequest {
				ports := make([]*v1.AdditionalPort, len(server.AdditionalPorts))
				for i, port := range server.AdditionalPorts {
					if port != nil {
						ports[i] = proto.Clone(port).(*v1.AdditionalPort)
					}
				}
				return &v1.UpdateServerRequest{Id: server.ID, AdditionalPorts: ports}
			},
		},
		{
			name: "unchanged docker overrides",
			request: func(server *storage.Server) *v1.UpdateServerRequest {
				return &v1.UpdateServerRequest{
					Id:              server.ID,
					DockerOverrides: proto.Clone(server.DockerOverrides).(*v1.DockerOverrides),
				}
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			store, server := newWholeFormUpdateServer(t)
			defer func() { _ = store.Close() }()
			server.Status = storage.StatusError
			if err := store.UpdateServer(context.Background(), server); err != nil {
				t.Fatalf("seed error-state server: %v", err)
			}
			svc := &ServerService{store: store, config: &config.Config{}, log: logger.New()}

			_, err := svc.UpdateServer(ctxWithRole("operator"), connect.NewRequest(tc.request(server)))
			if err == nil {
				t.Fatal("UpdateServer() error = nil; a runtime-bearing retry in error state must attempt recreation")
			}
			if connErr, ok := err.(*connect.Error); !ok || connErr.Code() != connect.CodeUnavailable {
				t.Fatalf("UpdateServer() error = %T %v, want CodeUnavailable", err, err)
			}

			retried, err := store.GetServer(context.Background(), server.ID)
			if err != nil {
				t.Fatalf("reload server after retry: %v", err)
			}
			if retried.Status != storage.StatusError {
				t.Fatalf("stored status after retry = %q, want error (container still unapplied)", retried.Status)
			}
			if retried.ContainerID != "existing-container" {
				t.Fatalf("stored container ID after retry = %q, want the pre-recreation container", retried.ContainerID)
			}
		})
	}
}

func TestAdditionalPortRuntimeChanged(t *testing.T) {
	port := func(name, protocol string, containerPort, hostPort int32, expose bool) *v1.AdditionalPort {
		return &v1.AdditionalPort{
			Name:          name,
			ContainerPort: containerPort,
			HostPort:      hostPort,
			Protocol:      protocol,
			ExposePublic:  expose,
		}
	}
	base := []*v1.AdditionalPort{port("Map", "tcp", 8100, 28100, true)}
	tests := []struct {
		name      string
		current   []*v1.AdditionalPort
		requested []*v1.AdditionalPort
		want      bool
	}{
		{name: "identical", current: base, requested: base, want: false},
		{name: "label only", current: base, requested: []*v1.AdditionalPort{port("Renamed", "tcp", 8100, 28100, true)}, want: false},
		{name: "empty protocol is tcp", current: base, requested: []*v1.AdditionalPort{port("Map", "", 8100, 28100, true)}, want: false},
		{name: "reordered", current: append(base, port("RCON", "tcp", 25575, 28102, false)), requested: []*v1.AdditionalPort{port("RCON", "tcp", 25575, 28102, false), base[0]}, want: false},
		{name: "host port", current: base, requested: []*v1.AdditionalPort{port("Map", "tcp", 8100, 28101, true)}, want: true},
		{name: "container port", current: base, requested: []*v1.AdditionalPort{port("Map", "tcp", 8101, 28100, true)}, want: true},
		{name: "protocol", current: base, requested: []*v1.AdditionalPort{port("Map", "udp", 8100, 28100, true)}, want: true},
		{name: "public bind", current: base, requested: []*v1.AdditionalPort{port("Map", "tcp", 8100, 28100, false)}, want: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := additionalPortRuntimeChanged(tc.current, tc.requested); got != tc.want {
				t.Fatalf("additionalPortRuntimeChanged() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestDockerOverridesEqual(t *testing.T) {
	tests := []struct {
		name      string
		current   *v1.DockerOverrides
		requested *v1.DockerOverrides
		want      bool
	}{
		{name: "both absent", want: true},
		{name: "absent and empty", current: &v1.DockerOverrides{}, want: true},
		{name: "empty and absent", requested: &v1.DockerOverrides{}, want: true},
		{name: "same values", current: &v1.DockerOverrides{Environment: map[string]string{"A": "1"}}, requested: &v1.DockerOverrides{Environment: map[string]string{"A": "1"}}, want: true},
		{name: "different environment", current: &v1.DockerOverrides{Environment: map[string]string{"A": "1"}}, requested: &v1.DockerOverrides{Environment: map[string]string{"A": "2"}}, want: false},
		{name: "different cpu", current: &v1.DockerOverrides{CpuLimit: 1}, requested: &v1.DockerOverrides{CpuLimit: 2}, want: false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := dockerOverridesEqual(tc.current, tc.requested); got != tc.want {
				t.Fatalf("dockerOverridesEqual() = %v, want %v", got, tc.want)
			}
		})
	}
}
