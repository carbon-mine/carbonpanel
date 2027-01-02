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
	"time"

	"carbonmine.dev/panel/internal/docker"
	"carbonmine.dev/panel/internal/module"
	"carbonmine.dev/panel/internal/reconciler"
	"carbonmine.dev/panel/internal/rpc"
	"carbonmine.dev/panel/internal/serverruntime"
)

func wireReconciler(b *bootstrap, rt *runtimeComponents, rpcServer *rpc.Server, admission *serverruntime.AdmissionCoordinator) *reconciler.Reconciler {
	store, log := b.store, b.log
	clientPool, proxyManager, eventBus, moduleManager := rt.clientPool, rt.proxyManager, rt.eventBus, rt.moduleManager
	reconcilerEngine := reconciler.New(
		store,
		reconciler.PoolResolver{Pool: clientPool},
		proxyManager,
		eventBus,
		// The RPC server owns both the log streamer and the WebSocket hub, so it
		// is the concrete LogMigrator that keeps console subscriptions attached
		// across a container recreation (MINE-108).
		rpcServer,
		log,
		admission,
		reconciler.Config{},
	)

	// Module containers get the same level-triggered convergence as server
	// containers: an externally removed or recreated sidecar is adopted or
	// recorded as stopped instead of drifting away from its row.
	reconcilerEngine.SetModuleReconciler(moduleReconcilerAdapter{manager: moduleManager})
	// The health endpoint asks the reconciler how old the stored statuses are:
	// a row is not rewritten when its status is unchanged, so its own update
	// time alone would make a healthy server look stale.
	rpcServer.SetLastObservation(reconcilerEngine.LastSweepAt)
	// Releasing a stale lifecycle lock does not touch Docker, so nothing emits
	// an event for it; nudge the reconciler so the server recovers at once.
	rpcServer.SetReconcilerNudge(reconcilerEngine.Nudge)
	return reconcilerEngine
}

func startReconciliation(ctx context.Context, life *lifecycle, b *bootstrap, rt *runtimeComponents, reconcilerEngine *reconciler.Reconciler) {
	store, log, clientPool := b.store, b.log, rt.clientPool
	docker.SetTransitionEndNotifier(reconciler.NotifyTransitionEnded)
	life.deferClose(func() { docker.SetTransitionEndNotifier(nil) })
	// Start the level-triggered, self-healing reconciler (MINE-107). It replaces
	// the legacy fixed-interval polling monitor: Docker lifecycle events from the
	// multi-node watcher schedule per-server convergence passes (coalesced into a
	// quiet window), backed by a periodic sweep so a dropped event cannot leave a
	// server permanently divergent.
	reconcileCtx, stopReconciler := context.WithCancel(ctx)

	eventSupervisor, err := reconciler.NewSupervisorFromNodeStore(reconcileCtx, clientPool, store, log)
	if err != nil {
		log.Error("Failed to initialize Docker events supervisor; reconciler will run on sweep only: %v", err)
	}

	var reconcileEvents <-chan reconciler.ContainerEvent
	if eventSupervisor != nil {
		if err := eventSupervisor.Start(reconcileCtx); err != nil {
			log.Error("Failed to start Docker events supervisor: %v", err)
		}
		reconcileEvents = eventSupervisor.Events()
		life.worker(reconcileCtx, func(watchCtx context.Context) {
			eventSupervisor.WatchGenerations(watchCtx, 15*time.Second, func(ctx context.Context) ([]reconciler.WatchedNode, error) {
				nodes, err := store.ListNodes(ctx)
				if err != nil {
					return nil, err
				}
				watched := make([]reconciler.WatchedNode, 0, len(nodes))
				for _, n := range nodes {
					if n != nil && n.Enabled {
						watched = append(watched, reconciler.WatchedNode{ID: n.ID, Generation: n.EndpointGeneration})
					}
				}
				return watched, nil
			})
		})
	}
	reconcilerEngine.Start(reconcileCtx, reconcileEvents)
	life.deferClose(func() {
		reconcilerEngine.Stop()
		stopReconciler()
		reconcilerEngine.Wait()
		// Events closes only after all Docker watchers and forwarders exit.
		if reconcileEvents != nil {
			for range reconcileEvents {
			}
		}
	})
}

// moduleReconcilerAdapter keeps the reconciler free of the module package: the
// engine schedules a module pass and the manager decides what it means.
type moduleReconcilerAdapter struct {
	manager *module.Manager
}

func (a moduleReconcilerAdapter) ReconcileModule(ctx context.Context, moduleID string) (string, error) {
	outcome, err := a.manager.ReconcileModule(ctx, moduleID)
	return string(outcome), err
}
