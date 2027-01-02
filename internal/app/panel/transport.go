// SPDX-License-Identifier: MIT AND MPL-2.0
// This file includes DiscoPanel material under the MIT License,
// Copyright (c) 2025 Nicholas W. Heyer. The MIT license text is in LICENSE
// and still applies to that inherited material.
// Maintainer changes are licensed under the Mozilla Public License, v. 2.0.
// If a copy of the MPL was not distributed with this file, You can obtain
// one at https://mozilla.org/MPL/2.0/.

package panel

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"carbonmine.dev/panel/internal/config"
	storage "carbonmine.dev/panel/internal/db"
	"carbonmine.dev/panel/internal/platform/logger"
	"carbonmine.dev/panel/internal/rpc"
)

type containerStopper interface {
	StopContainer(context.Context, string) (bool, error)
}

type transport struct {
	panel      *boundServer
	node       *boundServer
	nodeConfig config.NodeControlConfig
	quit       chan os.Signal
}

type boundServer struct {
	server   *http.Server
	listener net.Listener
}

func bindServer(ctx context.Context, life *lifecycle, server *http.Server) (*boundServer, error) {
	var lc net.ListenConfig
	listener, err := lc.Listen(ctx, "tcp", server.Addr)
	if err != nil {
		return nil, err
	}
	bound := &boundServer{server: applyPanelRequestLimits(server), listener: listener}
	life.deferClose(func() {
		// Before Serve takes ownership, a later startup error must release the socket.
		if bound.listener != nil {
			_ = bound.listener.Close()
		}
	})
	return bound, nil
}

// Reserve both addresses before constructing any workers. Only prepare can
// attach the dedicated NodeControl handler and its TLS configuration.
func bindTransport(ctx context.Context, life *lifecycle, cfg *config.Config) (*transport, error) {
	if life == nil || cfg == nil {
		return nil, errors.New("binding panel listeners requires lifecycle and configuration")
	}
	protocols := new(http.Protocols)
	protocols.SetHTTP1(true)
	protocols.SetUnencryptedHTTP2(true)
	panel, err := bindServer(ctx, life, &http.Server{
		Addr:         fmt.Sprintf("%s:%s", cfg.Server.Host, cfg.Server.Port),
		ReadTimeout:  time.Duration(cfg.Server.ReadTimeout) * time.Second,
		WriteTimeout: time.Duration(cfg.Server.WriteTimeout) * time.Second,
		IdleTimeout:  time.Duration(cfg.Server.IdleTimeout) * time.Second,
		Protocols:    protocols,
	})
	if err != nil {
		return nil, fmt.Errorf("bind panel listener: %w", err)
	}
	t := &transport{panel: panel, nodeConfig: cfg.NodeControl, quit: make(chan os.Signal, 1)}
	if !cfg.NodeControl.Enabled {
		return t, nil
	}
	node := &http.Server{
		Addr:              cfg.NodeControl.ListenAddr,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       panel.server.ReadTimeout,
		WriteTimeout:      panel.server.WriteTimeout,
		IdleTimeout:       panel.server.IdleTimeout,
	}
	if node.ReadTimeout <= 0 {
		node.ReadTimeout = 15 * time.Second
	}
	if node.WriteTimeout <= 0 {
		node.WriteTimeout = 15 * time.Second
	}
	if node.IdleTimeout <= 0 {
		node.IdleTimeout = 60 * time.Second
	}
	t.node, err = bindServer(ctx, life, node)
	if err != nil {
		return nil, fmt.Errorf("bind node control listener: %w", err)
	}
	return t, nil
}

func (t *transport) prepare(ctx context.Context, rpcServer *rpc.Server) error {
	if rpcServer == nil || rpcServer.Handler() == nil {
		return errors.New("panel RPC handler unavailable")
	}
	if t.node != nil {
		ncCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		handler, tlsConfig, err := rpcServer.NodeControlHandler(ncCtx, t.nodeConfig)
		if err != nil {
			return fmt.Errorf("initialize node control listener: %w", err)
		}
		t.node.server.Handler = handler
		t.node.server.TLSConfig = tlsConfig
		t.node.listener = tls.NewListener(t.node.listener, tlsConfig)
	}
	t.panel.server.Handler = rpcServer.Handler()
	return nil
}

func (b *boundServer) start(done chan<- error) {
	listener := b.listener
	b.listener = nil // http.Server.Serve closes its listener on every return path.
	go func() {
		err := b.server.Serve(listener)
		if errors.Is(err, http.ErrServerClosed) {
			err = nil
		} else if err != nil {
			err = fmt.Errorf("serve %s: %w", b.server.Addr, err)
		}
		done <- err
	}()
}

func (b *boundServer) drain(ctx context.Context) error {
	if err := b.server.Shutdown(ctx); err != nil {
		// Shutdown leaves active connections open if its deadline expires.
		return fmt.Errorf("shutdown %s: %w", b.server.Addr, errors.Join(err, b.server.Close()))
	}
	return nil
}

func (t *transport) serve(ctx context.Context, log *logger.Logger, store *storage.Store, dockerClient containerStopper, beginShutdown func(orderly bool), shutdownRPC func()) error {
	if t.panel.server.Handler == nil || log == nil || store == nil || dockerClient == nil || beginShutdown == nil || shutdownRPC == nil {
		return errors.New("incomplete panel transport dependencies")
	}
	signal.Notify(t.quit, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(t.quit)
	done := make(chan error, 2)
	log.Info("Starting Carbon Panel on %s", t.panel.listener.Addr())
	t.panel.start(done)
	remaining := 1
	if t.node != nil {
		log.Info("Starting node control TLS listener on %s", t.node.listener.Addr())
		t.node.start(done)
		remaining++
	}

	var err error
	var orderly bool
	select {
	case <-t.quit:
		orderly = true
	case <-ctx.Done():
		err = ctx.Err()
	case err = <-done:
		remaining--
	}
	log.Info("Shutting down server...")
	beginShutdown(orderly)
	shutdownCtx, finish := context.WithTimeout(context.Background(), 30*time.Second)
	defer finish()
	// Give node control a clean shutdown window before slow container stops.
	if t.node != nil {
		ncCtx, ncCancel := context.WithTimeout(shutdownCtx, 5*time.Second)
		err = errors.Join(err, t.node.drain(ncCtx))
		ncCancel()
	}
	// Losing a listener is not an operator request to stop running worlds.
	if orderly {
		stopManagedContainers(shutdownCtx, log, store, dockerClient)
	}
	// Shutdown does not wait for hijacked WebSocket connections.
	shutdownRPC()
	err = errors.Join(err, t.panel.drain(shutdownCtx))
	for range remaining {
		err = errors.Join(err, <-done)
	}
	log.Info("Server stopped")
	return err
}

func stopManagedContainers(ctx context.Context, log *logger.Logger, store *storage.Store, dockerClient containerStopper) {
	log.Info("Checking for managed containers...")
	managedServers, lsErr := store.ListServers(ctx)
	if lsErr != nil {
		log.Error("Unable to list managed containers prior to shutdown: %v", lsErr)
	}

	for _, server := range managedServers {
		if server.Detached {
			log.Info("Skipping shutdown of detached server: %s", server.Name)
		} else if server.Status == storage.StatusRunning {
			log.Info("Stopping managed container for server: %s", server.Name)
			if _, err := dockerClient.StopContainer(ctx, server.ContainerID); err != nil {
				log.Error("Failed to stop container %s: %v", server.ContainerID, err)
			}
		}
	}
}
