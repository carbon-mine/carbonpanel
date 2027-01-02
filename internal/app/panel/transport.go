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
	"sync"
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
	nodeTLS    *rpc.PreparedNodeControlTLS
	quit       chan os.Signal
}

type boundServer struct {
	server   *http.Server
	listener net.Listener

	mu       sync.Mutex
	stopping bool
	handlers sync.WaitGroup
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

// Validate the enabled listener once, before recovery or worker startup.
// Attach the same credentials later rather than reopening operator files.
func (t *transport) prepareNodeTLS(ctx context.Context, store *storage.Store) error {
	if t.node == nil {
		return nil
	}
	ncCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	prepared, err := rpc.PrepareNodeControlTLS(ncCtx, store, t.nodeConfig)
	if err != nil {
		return fmt.Errorf("initialize node control listener: %w", err)
	}
	t.nodeTLS = prepared
	return nil
}

func (t *transport) prepare(rpcServer *rpc.Server) error {
	if rpcServer == nil || rpcServer.Handler() == nil {
		return errors.New("panel RPC handler unavailable")
	}
	if t.node != nil {
		handler, tlsConfig, err := rpcServer.PreparedNodeControlHandler(t.nodeTLS)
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
	next := b.server.Handler
	b.server.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b.mu.Lock()
		if b.stopping {
			b.mu.Unlock()
			http.Error(w, "server shutting down", http.StatusServiceUnavailable)
			return
		}
		b.handlers.Add(1)
		b.mu.Unlock()
		defer b.handlers.Done()
		next.ServeHTTP(w, r)
	})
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

// Seal admission under the same lock as Add before drain can start waiting.
func (b *boundServer) stopAdmission() {
	b.mu.Lock()
	b.stopping = true
	b.mu.Unlock()
}

func (b *boundServer) drain(ctx context.Context) error {
	// Close interrupts connections, not handlers doing local work. Their
	// dependencies must outlive them even when graceful shutdown times out.
	defer b.handlers.Wait()
	if err := b.server.Shutdown(ctx); err != nil {
		// Shutdown leaves active connections open if its deadline expires.
		return fmt.Errorf("shutdown %s: %w", b.server.Addr, errors.Join(err, b.server.Close()))
	}
	return nil
}

func (t *transport) serve(ctx context.Context, log *logger.Logger, store *storage.Store, dockerClient containerStopper, beginShutdown func(orderly bool), shutdownRPC func()) error {
	if t.panel.server.Handler == nil || (t.node != nil && t.node.server.Handler == nil) ||
		log == nil || store == nil || dockerClient == nil || beginShutdown == nil || shutdownRPC == nil {
		return errors.New("incomplete panel transport dependencies")
	}
	signal.Notify(t.quit, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(t.quit)
	panelDone := make(chan error, 1)
	log.Info("Starting Carbon Panel on %s", t.panel.listener.Addr())
	t.panel.start(panelDone)
	var nodeDone chan error
	if t.node != nil {
		log.Info("Starting node control TLS listener on %s", t.node.listener.Addr())
		nodeDone = make(chan error, 1)
		t.node.start(nodeDone)
	}
	logNodeExit := func(err error) {
		if err != nil {
			log.Error("Node control listener stopped with error: %v", err)
		}
	}

	var err error
	var orderly bool
	for {
		select {
		case <-t.quit:
			orderly = true
		case <-ctx.Done():
			err = ctx.Err()
		case err = <-panelDone:
			panelDone = nil
		case nodeErr := <-nodeDone:
			// A post-bind failure of the optional listener leaves the panel up.
			logNodeExit(nodeErr)
			nodeDone = nil
			continue
		}
		break
	}
	t.panel.stopAdmission()
	if t.node != nil {
		t.node.stopAdmission()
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
	if panelDone != nil {
		err = errors.Join(err, <-panelDone)
	}
	if nodeDone != nil {
		logNodeExit(<-nodeDone)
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
