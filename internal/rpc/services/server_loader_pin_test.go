// SPDX-License-Identifier: MPL-2.0
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.

package services

import (
	"context"
	"strings"
	"testing"

	v1 "carbonmine.dev/panel/gen/go/carbonpanel/v1"
	storage "carbonmine.dev/panel/internal/db"
	"carbonmine.dev/panel/internal/docker"
	"connectrpc.com/connect"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"
)

// newLoaderPinUpdateService uses the stopped-container Docker fixture so an
// immediate confirmed-stopped update can complete its replacement without a
// real daemon.
func newLoaderPinUpdateService(t *testing.T) (*ServerService, *storage.Store) {
	t.Helper()
	svc, _ := newDockerPrivilegeTestService(t)
	api, _, _ := memoryDockerAPI(t)
	require.NoError(t, svc.docker.Close())
	client, err := docker.NewClient("tcp://"+strings.TrimPrefix(api.URL, "http://"), svc.log)
	require.NoError(t, err)
	t.Cleanup(func() { _ = client.Close() })
	svc.docker, svc.pool = client, nil
	return svc, svc.store
}

func newLoaderPinServer(t *testing.T, store *storage.Store, id string, loader storage.ModLoader, pin string) *storage.Server {
	t.Helper()
	server := &storage.Server{
		ID: id, Name: id, NodeID: "test-node", Status: storage.StatusStopped,
		ContainerID: "observed", Port: 25565, Memory: 2048, MaxPlayers: 20,
		MCVersion: "1.21.1", ModLoader: loader, LoaderVersion: pin,
		DockerImage: "java21", DataPath: t.TempDir(),
	}
	require.NoError(t, store.CreateServer(context.Background(), server))
	require.NoError(t, store.SaveServerConfig(context.Background(), store.CreateDefaultServerConfig(server.ID)))
	return server
}

func TestUpdateServerClearsStalePinWhenLoaderFamilyChanges(t *testing.T) {
	ctx := context.Background()
	svc, store := newLoaderPinUpdateService(t)
	server := newLoaderPinServer(t, store, "update-pin-family", storage.ModLoaderFabric, "0.16.10")

	_, err := svc.UpdateServer(ctx, connect.NewRequest(&v1.UpdateServerRequest{
		Id: server.ID, ModLoader: "FORGE",
	}))
	require.NoError(t, err)

	live, err := store.GetServer(ctx, server.ID)
	require.NoError(t, err)
	require.Equal(t, storage.ModLoaderForge, live.ModLoader)
	require.Empty(t, live.LoaderVersion, "the old Fabric build must not carry into Forge")
}

func TestUpdateServerPinFreeToPinCapableStaysUnpinned(t *testing.T) {
	ctx := context.Background()
	svc, store := newLoaderPinUpdateService(t)
	server := newLoaderPinServer(t, store, "update-pin-free", storage.ModLoaderPaper, "")

	_, err := svc.UpdateServer(ctx, connect.NewRequest(&v1.UpdateServerRequest{
		Id: server.ID, ModLoader: "FABRIC",
	}))
	require.NoError(t, err)

	live, err := store.GetServer(ctx, server.ID)
	require.NoError(t, err)
	require.Equal(t, storage.ModLoaderFabric, live.ModLoader)
	require.Empty(t, live.LoaderVersion, "an omitted pin never invents a destination build")
}

func TestUpdateServerSwitchBackKeepsClearedPin(t *testing.T) {
	ctx := context.Background()
	svc, store := newLoaderPinUpdateService(t)
	server := newLoaderPinServer(t, store, "update-pin-switch", storage.ModLoaderFabric, "0.16.10")

	_, err := svc.UpdateServer(ctx, connect.NewRequest(&v1.UpdateServerRequest{
		Id: server.ID, ModLoader: "FORGE",
	}))
	require.NoError(t, err)
	_, err = svc.UpdateServer(ctx, connect.NewRequest(&v1.UpdateServerRequest{
		Id: server.ID, ModLoader: "FABRIC",
	}))
	require.NoError(t, err)

	live, err := store.GetServer(ctx, server.ID)
	require.NoError(t, err)
	require.Equal(t, storage.ModLoaderFabric, live.ModLoader)
	require.Empty(t, live.LoaderVersion, "the historical Fabric pin must not silently reappear")
}

func TestUpdateServerAppliesExplicitDestinationPin(t *testing.T) {
	ctx := context.Background()
	svc, store := newLoaderPinUpdateService(t)
	server := newLoaderPinServer(t, store, "update-pin-explicit", storage.ModLoaderFabric, "0.16.10")

	_, err := svc.UpdateServer(ctx, connect.NewRequest(&v1.UpdateServerRequest{
		Id: server.ID, ModLoader: "FORGE", LoaderVersion: proto.String("54.0.1"),
	}))
	require.NoError(t, err)

	live, err := store.GetServer(ctx, server.ID)
	require.NoError(t, err)
	require.Equal(t, storage.ModLoaderForge, live.ModLoader)
	require.Equal(t, "54.0.1", live.LoaderVersion)
}

func TestUpdateServerRefusesUnsupportedDestinationPin(t *testing.T) {
	ctx := context.Background()
	svc, store := newLoaderPinUpdateService(t)
	server := newLoaderPinServer(t, store, "update-pin-unsupported", storage.ModLoaderFabric, "0.16.10")

	_, err := svc.UpdateServer(ctx, connect.NewRequest(&v1.UpdateServerRequest{
		Id: server.ID, ModLoader: "PAPER", LoaderVersion: proto.String("0.16.10"),
	}))
	require.Equal(t, connect.CodeInvalidArgument, connect.CodeOf(err))

	live, err := store.GetServer(ctx, server.ID)
	require.NoError(t, err)
	require.Equal(t, storage.ModLoaderFabric, live.ModLoader, "a refused pin changes no stored loader")
	require.Equal(t, "0.16.10", live.LoaderVersion)
}

func TestUpdateServerClearsPinIntoPinFreeLoader(t *testing.T) {
	ctx := context.Background()
	svc, store := newLoaderPinUpdateService(t)
	server := newLoaderPinServer(t, store, "update-pin-to-free", storage.ModLoaderFabric, "0.16.10")

	_, err := svc.UpdateServer(ctx, connect.NewRequest(&v1.UpdateServerRequest{
		Id: server.ID, ModLoader: "PAPER",
	}))
	require.NoError(t, err)

	live, err := store.GetServer(ctx, server.ID)
	require.NoError(t, err)
	require.Equal(t, storage.ModLoaderPaper, live.ModLoader)
	require.Empty(t, live.LoaderVersion)
}
