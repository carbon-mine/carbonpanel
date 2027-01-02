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
	"carbonmine.dev/panel/internal/docker"
	"carbonmine.dev/panel/internal/operation"
	"carbonmine.dev/panel/internal/platform/logger"
	"carbonmine.dev/panel/internal/rpc"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"
)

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

	mu            sync.Mutex
	stopping      bool
	handlers      sync.WaitGroup
	interruptJobs func()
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

// watchStartup gives recovery the same signal source as the HTTP loop.
// At handoff either recovery was cancelled, or the buffered signal belongs
// to serve. Keep the context alive for callbacks installed by buildRuntime.
func (t *transport) watchStartup(parent context.Context, life *lifecycle) (context.Context, func()) {
	ctx, cancel := context.WithCancel(parent)
	signal.Notify(t.quit, os.Interrupt, syscall.SIGTERM)
	handoff, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		select {
		case <-t.quit:
			cancel()
		case <-ctx.Done():
		case <-handoff:
		}
	}()
	finish := sync.OnceFunc(func() { close(handoff); <-done })
	life.deferClose(func() { signal.Stop(t.quit); cancel(); finish() })
	return ctx, finish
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
	t.panel.interruptJobs = rpcServer.CancelFileJobs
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
	// Forced connection closure cannot interrupt a handler waiting on
	// service-owned I/O. Cancel that work only after its grace period.
	if b.interruptJobs != nil {
		done := make(chan struct{})
		stop := context.AfterFunc(ctx, func() { defer close(done); b.interruptJobs() })
		defer func() {
			if !stop() {
				<-done
			}
		}()
	}
	// Close interrupts connections, not handlers doing local work. Their
	// dependencies must outlive them even when graceful shutdown times out.
	defer b.handlers.Wait()
	if err := b.server.Shutdown(ctx); err != nil {
		// Shutdown leaves active connections open if its deadline expires.
		return fmt.Errorf("shutdown %s: %w", b.server.Addr, errors.Join(err, b.server.Close()))
	}
	return nil
}

func (t *transport) serve(ctx context.Context, log *logger.Logger, store *storage.Store, pool *docker.ClientPool, beginShutdown func(orderly bool), shutdownRPC, joinWorkers func()) error {
	if t.panel.server.Handler == nil || (t.node != nil && t.node.server.Handler == nil) ||
		log == nil || store == nil || pool == nil || beginShutdown == nil || shutdownRPC == nil || joinWorkers == nil {
		return errors.New("incomplete panel transport dependencies")
	}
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
	shutdownCtx, finish := context.WithTimeout(context.Background(), 30*time.Second)
	defer finish()
	beginShutdown(orderly)
	// Give node control a clean shutdown window before slow container stops.
	if t.node != nil {
		ncCtx, ncCancel := context.WithTimeout(shutdownCtx, 5*time.Second)
		err = errors.Join(err, t.node.drain(ncCtx))
		ncCancel()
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
	joinWorkers()
	// A listener failure is not an operator request to stop running worlds.
	// Bound admission separately from handler drainage. An admitted stop
	// can outlive this scan deadline to give the JVM time to save.
	if orderly {
		stopCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		stopManagedContainers(stopCtx, log, store, pool)
	}
	return err
}

func stopManagedContainers(ctx context.Context, log *logger.Logger, store *storage.Store, pool *docker.ClientPool) {
	log.Info("Checking for managed containers...")
	servers, err := store.ListServers(ctx)
	if err != nil {
		log.Error("Unable to list managed containers prior to shutdown: %v", err)
		return
	}
	for _, server := range servers {
		if !shutdownCandidate(server) {
			continue
		}
		if err := ctx.Err(); err != nil {
			log.Error("Managed container shutdown scan ended before all servers were checked: %v", err)
			return
		}
		if err := stopManagedContainer(ctx, log, store, pool, server); err != nil {
			log.Error("Failed to stop server %s on node %s: %v", server.ID, server.NodeID, err)
		}
	}
}

// Boot can settle an accepted start after cancellation, too late for the
// reconciler to promote it. Neither status alone proves Docker is still up.
func shutdownCandidate(server *storage.Server) bool {
	return !server.Detached && (server.Status == storage.StatusRunning || server.Status == storage.StatusStarting)
}

func stopManagedContainer(ctx context.Context, log *logger.Logger, store *storage.Store, pool *docker.ClientPool, server *storage.Server) error {
	// Admission is sealed, but a previously admitted detach or recreation can
	// still be finishing. Recheck the snapshot under the lifecycle claim.
	transition, err := docker.TryBeginServerTransition(server.ID)
	if err != nil {
		return err
	}
	defer transition.Release()
	current, err := store.GetServer(ctx, server.ID)
	if err != nil {
		return err
	}
	if !shutdownCandidate(current) {
		return errors.New("server no longer eligible for shutdown")
	}
	if current.NodeID != server.NodeID || current.ContainerID != server.ContainerID || server.ContainerID == "" {
		return errors.New("container identity missing or changed")
	}
	// Recovery can retain a durable lock without an in-process transition.
	if err := store.AssertNoServerOperation(ctx, current.ID); err != nil {
		return err
	}
	cli, err := pool.GetClientForShutdown(ctx, server.NodeID)
	if err != nil {
		return err
	}
	// Inspect the recorded ID, never a name or the first label search result.
	result, err := cli.GetDockerClient().ContainerInspect(ctx, server.ContainerID, client.ContainerInspectOptions{})
	if err != nil {
		return err
	}
	actual := result.Container
	if actual.ID != server.ContainerID || actual.Config == nil {
		return errors.New("container identity not confirmed")
	}
	labels := actual.Config.Labels
	if labels["carbon-panel.managed"] != "true" || labels["carbon-panel.server.id"] != server.ID {
		return errors.New("managed server labels do not match")
	}
	// Legacy managed containers predate the installation label.
	if owner, present := labels[docker.LabelInstallation]; present && (owner == "" || owner != cli.GetConfig().InstallationID) {
		return errors.New("container installation does not match")
	}
	state := actual.State
	if state == nil || !state.Running || state.Paused || state.Dead || (state.Status != container.StateRunning && state.Status != container.StateRestarting) {
		return errors.New("container is not confirmed active")
	}
	// Inspection leaves time for another operation to claim the server.
	// Only the journal owner may issue the stop commands.
	_, err = operation.RunShutdownStop(ctx, store, log, current, func(ctx context.Context) (bool, error) {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		log.Info("Stopping managed container for server: %s", current.Name)
		// Even the game command can take effect without a reply. Keep the
		// journal lock for recovery unless the stop is confirmed.
		err := cli.StopContainerForShutdown(ctx, actual.ID)
		return err != nil, err
	})
	return err
}
