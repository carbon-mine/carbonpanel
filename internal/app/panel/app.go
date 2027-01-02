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
	"fmt"
	"os"
	"sync"

	"carbonmine.dev/panel/internal/rpc"
	"carbonmine.dev/panel/internal/serverruntime"
)

// Run owns the command's resources. Only the outer main may call os.Exit:
// returning here releases even a partially assembled panel.
func Run() int {
	var life lifecycle
	defer life.close()
	ctx := context.Background()
	boot, code := configure(ctx, &life, os.Args[1:])
	if boot == nil {
		return code
	}
	if err := servePanel(ctx, &life, boot, nil); err != nil {
		boot.log.Error("Panel failed: %v", err)
		return 1
	}
	return 0
}

func servePanel(ctx context.Context, life *lifecycle, boot *bootstrap, interrupts chan os.Signal) error {
	if life == nil || boot == nil || boot.cfg == nil || boot.log == nil || boot.store == nil || boot.dockerClient == nil {
		return fmt.Errorf("incomplete panel bootstrap")
	}
	listeners, err := bindTransport(ctx, life, boot.cfg)
	if err != nil {
		return err
	}
	if interrupts != nil {
		listeners.quit = interrupts
	}
	startupCtx, finishStartup := listeners.watchStartup(ctx, life)
	defer finishStartup()
	if err := listeners.prepareNodeTLS(startupCtx, boot.store); err != nil {
		return err
	}
	admission := serverruntime.NewAdmissionCoordinator()
	rt, err := buildRuntime(startupCtx, life, boot, admission)
	if err != nil {
		return err
	}

	// Hooks and delayed init are process work, not workloads. Fence them
	// even when startup fails before the serving loop takes ownership.
	closeModuleWorkers := sync.OnceFunc(rt.moduleManager.CloseWorkers)
	life.deferClose(closeModuleWorkers)
	cfg, log := boot.cfg, boot.log
	taskScheduler, metricsCollector, eventBus := rt.taskScheduler, rt.metricsCollector, rt.eventBus
	// NewServer installs the shared mod-update planner before the scheduler
	// can see a persisted policy, a lifecycle event or a metrics sample.
	rpcServer, err := rpc.NewServer(startupCtx, boot.store, boot.dockerClient, rt.sender, cfg, rt.proxyManager,
		taskScheduler, metricsCollector, rt.moduleManager, eventBus, log, rt.clientPool,
		rt.placementEngine, rt.storageResolver, admission)
	if err != nil {
		return err
	}
	life.deferClose(func() { rpcServer.Close() })
	shutdownRPC := sync.OnceFunc(rpcServer.Shutdown)
	life.deferClose(shutdownRPC)
	rpcServer.SetHibernationManager(rt.hibernationMgr)
	rpcServer.SetDeepSleepManager(rt.deepSleepMgr)
	engine := wireReconciler(boot, rt, rpcServer, admission)

	// The auth manager persists the recovery key. Announce the secret only
	// when this process generated it; later starts log the path alone so a
	// restart does not copy the key into the log stream (MINE-209).
	keyPath := recoveryKeyPath(cfg.Storage.DataDir)
	if rpcServer.RecoveryKeyCreated() {
		announceRecoveryKey(os.Stderr, rpcServer.RecoveryKey(), keyPath, recoveryKeyPrintAllowed(boot.printRecoveryKey, os.LookupEnv))
	} else if rpcServer.RecoveryKey() != "" {
		announceExistingRecoveryKey(os.Stderr, keyPath)
	}
	if err := listeners.prepare(rpcServer); err != nil {
		return err
	}

	if err := rpcServer.Start(startupCtx); err != nil {
		return fmt.Errorf("start RPC services: %w", err)
	}

	if err := startupCtx.Err(); err != nil {
		return err
	}

	// Module.Stop stops actual workloads, not just process-owned workers.
	// A bind/start/serve failure must never trigger that policy.
	var orderly bool
	life.deferClose(func() {
		if orderly {
			if err := rt.moduleManager.Stop(); err != nil {
				log.Error("Failed to stop module manager: %v", err)
			}
		}
	})
	// Keep runtime producers separate from the pool and store: on a signal
	// drain admitted handlers and join producers before the last server scan.
	var workers lifecycle
	life.deferClose(workers.close)
	startRuntime(startupCtx, &workers, boot, rt)
	workers.deferClose(closeModuleWorkers)
	if err := startupCtx.Err(); err != nil {
		return err
	}
	if err := taskScheduler.StartContext(startupCtx); err != nil {
		return fmt.Errorf("start task scheduler: %w", err)
	}
	workers.deferClose(func() {
		if err := taskScheduler.Stop(); err != nil {
			log.Error("Failed to stop task scheduler: %v", err)
		}
	})
	if err := startupCtx.Err(); err != nil {
		return err
	}
	eventBus.Subscribe(taskScheduler.HandleServerEvent)
	if err := metricsCollector.Start(); err != nil {
		return fmt.Errorf("start metrics collector: %w", err)
	}
	workers.deferClose(func() { metricsCollector.Stop() })

	// Stop producers and join reconciliation before deliberate container
	// stops. An early return uses the same teardown without stopping worlds.
	var producers lifecycle
	producerCtx, cancelProducers := context.WithCancel(startupCtx)
	beginShutdown := sync.OnceFunc(func() {
		taskScheduler.BeginShutdown()
		rt.stopReview()
		cancelProducers()
		// A producer can be blocked broadcasting a route while holding
		// the proxy lock. Interrupt its socket before joining producers.
		if rt.stopRouteSync != nil {
			rt.stopRouteSync()
		}
		closeModuleWorkers()
		producers.close()
	})
	life.deferClose(beginShutdown)
	startReconciliation(producerCtx, &producers, boot, rt, engine)
	startSessionCleanup(producerCtx, &producers, boot)
	startBootServers(producerCtx, &producers, boot, rt, rpcServer)
	finishStartup()
	if err := startupCtx.Err(); err != nil {
		return err
	}
	return listeners.serve(ctx, log, boot.store, rt.clientPool, func(requested bool) {
		orderly = requested
		beginShutdown()
	}, shutdownRPC, func() {
		rpcServer.JoinJobs()
		workers.close()
	})
}
