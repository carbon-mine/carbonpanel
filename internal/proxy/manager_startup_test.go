// SPDX-License-Identifier: MPL-2.0
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.

package proxy

import (
	"context"
	"errors"
	"net"
	"testing"

	"carbonmine.dev/panel/internal/config"
	"carbonmine.dev/panel/internal/db"
	"carbonmine.dev/panel/internal/platform/logger"
	"github.com/moby/moby/api/types/container"
	"github.com/stretchr/testify/require"
)

func TestManagerStartContextCancelsRouteRestoration(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	store := setupTestStore(t)
	defer func() { require.NoError(t, store.Close()) }()
	listener := &db.ProxyListener{ID: "primary", Port: 25565, Enabled: true}
	require.NoError(t, store.CreateProxyListener(ctx, listener))
	for i, id := range []string{"one", "two"} {
		require.NoError(t, store.CreateServer(ctx, &db.Server{
			ID: id, Name: id, ContainerID: id, Status: db.StatusRunning, Port: 25570 + i,
			ProxyHostname: id + ".mc.test", ProxyListenerID: listener.ID, ProxyPort: listener.Port,
		}))
	}

	var inspections, binds int
	var inspectErr error
	inspector := &mockDockerClient{inspectFunc: func(inspectCtx context.Context, _ string) (container.InspectResponse, error) {
		inspections++
		cancel()
		inspectErr = inspectCtx.Err()
		return container.InspectResponse{}, inspectErr
	}}
	listeners := ListenerFactory{TCP: func(_, _ string) (net.Listener, error) {
		binds++
		return nil, errors.New("unexpected bind")
	}}
	log := logger.New()
	defer func() { require.NoError(t, log.Close()) }()
	cfg := &config.Config{Proxy: config.ProxyConfig{Enabled: true, BindHost: "127.0.0.1"}}
	m := NewManagerWithListeners(store, cfg, log, listeners, inspector)
	defer func() { require.NoError(t, m.Stop()) }()

	err := m.StartContext(ctx)
	require.ErrorIs(t, inspectErr, context.Canceled, "the active Docker inspect must inherit startup cancellation")
	require.ErrorIs(t, err, context.Canceled)
	require.Equal(t, 1, inspections)
	require.Zero(t, binds)
}

func TestManagerStartContextCanceledWithProxyDisabled(t *testing.T) {
	m, _ := newManagerUnitTest(t, config.ProxyConfig{})
	defer func() { require.NoError(t, m.logger.Close()) }()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	require.ErrorIs(t, m.StartContext(ctx), context.Canceled)
}

func TestUnstartedManagerDefersSubscription(t *testing.T) {
	var cfg config.Config
	cfg.Proxy.ValkeyURL = "invalid://fixture"
	log := logger.New()
	defer func() { _ = log.Close() }()
	inspector := &mockDockerClient{}
	m := NewUnstartedManager(nil, &cfg, log, inspector)
	if m.valkeySync != nil || m.config != &cfg.Proxy || cfg.Proxy.ValkeyURL != "invalid://fixture" || m.dockerClient != inspector {
		t.Fatal("construction must retain live settings and inspector without starting sync")
	}
}
