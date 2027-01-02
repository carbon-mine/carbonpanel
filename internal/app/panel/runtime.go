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
	"errors"
	"sync"
	"time"

	"carbonmine.dev/panel/internal/blueprint"
	"carbonmine.dev/panel/internal/command"
	"carbonmine.dev/panel/internal/docker"
	"carbonmine.dev/panel/internal/events"
	"carbonmine.dev/panel/internal/metrics"
	"carbonmine.dev/panel/internal/module"
	"carbonmine.dev/panel/internal/nodestorage"
	"carbonmine.dev/panel/internal/operation"
	"carbonmine.dev/panel/internal/proxy"
	"carbonmine.dev/panel/internal/scheduler"
	"carbonmine.dev/panel/internal/serverruntime"
)

type runtimeComponents struct {
	clientPool       *docker.ClientPool
	storageResolver  *nodestorage.Resolver
	sender           *command.Sender
	eventBus         *events.Bus
	metricsCollector *metrics.Collector
	hibernationMgr   *docker.HibernationManager
	proxyManager     *proxy.Manager
	taskScheduler    *scheduler.Scheduler
	deepSleepMgr     *docker.DeepSleepManager
	moduleManager    *module.Manager
	placementEngine  *docker.PlacementEngine
	stopReview       context.CancelFunc
	stopRouteSync    func()
	nodeObserver     operation.Observer
	reviewIDs        []string
}

// buildRuntime runs synchronous recovery before boot, but exposes no listeners
// or worker loops. The caller must wire RPC and its scheduler planner first.
func buildRuntime(ctx context.Context, life *lifecycle, boot *bootstrap, admission *serverruntime.AdmissionCoordinator) (*runtimeComponents, error) {
	if life == nil || boot == nil || boot.cfg == nil || boot.log == nil || boot.store == nil {
		return nil, errors.New("runtime requires lifecycle, configuration, logger and store")
	}
	if boot.dockerClient == nil || boot.dockerClient.GetDockerClient() == nil {
		return nil, errors.New("runtime requires a Docker client")
	}
	if admission == nil {
		return nil, errors.New("runtime requires a shared admission coordinator")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	cfg, log, store, dockerClient := boot.cfg, boot.log, boot.store, boot.dockerClient
	rt := &runtimeComponents{clientPool: docker.NewClientPool(store, dockerClient, log)}
	boot.poolOwnsClient = true
	life.deferClose(func() { _ = rt.clientPool.Close() })
	locator := docker.NewLocator(rt.clientPool, dockerClient, store)
	var err error
	rt.nodeObserver, rt.reviewIDs, err = recoverOperations(ctx, boot, locator)
	if err != nil {
		return nil, err
	}
	if err := reconcileContainers(ctx, boot); err != nil {
		return nil, err
	}
	loadProxyConfig(ctx, boot)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	rt.clientPool.SetProxyEnabled(cfg.Proxy.Enabled)

	// A missing worker image leaves transport-only nodes unavailable. Shared
	// and local storage still use the same instance-owned resolver.
	var storageTransport nodestorage.Transport
	if cfg.Storage.WorkerImage != "" {
		storageTransport = docker.NewStorageTransport(rt.clientPool, log, cfg.Storage.WorkerImage)
	}
	rt.storageResolver = nodestorage.NewResolver(storageTransport)
	rt.sender = command.NewSender(store, cfg, dockerClient, rt.clientPool)
	if err := recoverBackupsAndStaging(ctx, boot, rt); err != nil {
		return nil, err
	}

	rt.eventBus = events.NewBus(log)
	rt.metricsCollector = metrics.NewCollectorWithPool(store, dockerClient, rt.clientPool, rt.sender, cfg, rt.eventBus, log)
	rt.metricsCollector.SetStorageResolver(rt.storageResolver)
	rt.proxyManager = proxy.NewUnstartedManager(store, cfg, log, dockerClient.GetDockerClient())
	rt.taskScheduler = scheduler.NewScheduler(store, dockerClient, rt.sender, cfg, rt.metricsCollector, log, scheduler.Config{
		CheckInterval:   time.Duration(cfg.Docker.SyncInterval) * time.Second,
		Admission:       admission,
		ClientPool:      rt.clientPool,
		StorageResolver: rt.storageResolver,
	})
	rt.wireIdleManagers(ctx, boot, locator, admission)

	// Subscribe the module consumer before RPC construction. The scheduler
	// must not be subscribed until RPC installs its shared mod-update planner.
	rt.moduleManager = module.NewManagerWithPool(store, dockerClient, rt.clientPool, rt.sender, cfg, rt.proxyManager, log)
	rt.taskScheduler.SetModuleRecreator(rt.moduleManager.RecreateModule)
	rt.eventBus.Subscribe(rt.moduleManager.HandleServerEvent)
	rt.placementEngine = docker.NewPlacementEngine(store)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return rt, nil
}

func loadProxyConfig(ctx context.Context, boot *bootstrap) {
	cfg, log, store := boot.cfg, boot.log, boot.store
	proxyConfig, isNew, err := store.GetProxyConfig(ctx)
	if err != nil {
		log.Warn("Failed to load proxy config from database, using file config: %v", err)
		return
	}
	if isNew {
		proxyConfig.Enabled = cfg.Proxy.Enabled
		proxyConfig.BaseURL = cfg.Proxy.BaseURL
		if err := store.SaveProxyConfig(ctx, proxyConfig); err != nil {
			log.Error("Failed to set proxy configs from startup configuration values: %v", err)
		}
	} else {
		cfg.Proxy.Enabled = proxyConfig.Enabled
		cfg.Proxy.BaseURL = proxyConfig.BaseURL
	}

	// Load listeners and build ports array
	listeners, err := store.GetProxyListeners(ctx)
	if err == nil && len(listeners) > 0 {
		listenPorts := make([]int, 0, len(listeners))
		for _, l := range listeners {
			if l.Enabled {
				listenPorts = append(listenPorts, l.Port)
			}
		}
		if len(listenPorts) > 0 {
			cfg.Proxy.ListenPorts = listenPorts
			cfg.Proxy.ListenPort = listenPorts[0]
		}
	}

	log.Info("Loaded proxy configuration from database: enabled=%v, base_url=%v, listeners=%d",
		cfg.Proxy.Enabled, cfg.Proxy.BaseURL, len(cfg.Proxy.ListenPorts))
}

func (rt *runtimeComponents) wireIdleManagers(ctx context.Context, boot *bootstrap, locator *docker.Locator, admission *serverruntime.AdmissionCoordinator) {
	// The database does not persist live player counts. All idle decisions
	// must use the same metrics, and login intent resets both idle timers.
	playerCount := func(serverID string) int {
		if m := rt.metricsCollector.GetMetrics(serverID); m != nil {
			return m.PlayersOnline
		}
		return 0
	}
	rt.taskScheduler.SetPlayerCountProvider(playerCount)
	rt.hibernationMgr = docker.NewHibernationManager(boot.dockerClient, boot.store, boot.log)
	rt.hibernationMgr.SetFreezerResolver(func(nodeID string) docker.ContainerFreezer {
		freezer, err := locator.For(context.Background(), nodeID)
		if err != nil {
			boot.log.Warn("No docker freezer for node %q: %v", nodeID, err)
			return nil
		}
		return freezer
	})
	rt.hibernationMgr.SetPlayerCountProvider(playerCount)
	rt.proxyManager.SetWakeHandler(rt.hibernationMgr.WakeServer)

	// A scheduled batch must refresh its route before reporting success.
	refresh := func(ctx context.Context, serverID string) error {
		srv, err := boot.store.GetServer(ctx, serverID)
		if err != nil {
			return err
		}
		return rt.proxyManager.UpdateServerRoute(srv)
	}
	rt.taskScheduler.SetRouteRefresher(refresh)
	rt.deepSleepMgr = docker.NewDeepSleepManager(boot.dockerClient, boot.store, rt.sender, func(serverID string) {
		if err := refresh(ctx, serverID); err != nil {
			boot.log.Error("Failed to update proxy route for server %s: %v", serverID, err)
		}
	}, boot.log)
	rt.deepSleepMgr.SetControllerResolver(func(nodeID string) docker.SleepController {
		if nodeID == "" {
			return boot.dockerClient
		}
		// Fail closed: an unknown remote node must not fall back to the local
		// daemon, otherwise sleep/wake would act on the wrong host's containers.
		cli, err := rt.clientPool.GetClientStrict(nodeID)
		if err != nil || cli == nil {
			return nil
		}
		return cli
	})
	// Hold the shared gate through preparation, StartContainer and status
	// persistence, not just the scheduler's capacity check.
	rt.deepSleepMgr.SetWakePreparer(rt.taskScheduler.PrepareDeepSleepWake)
	rt.deepSleepMgr.SetAdmissionGate(admission)
	rt.deepSleepMgr.SetPlayerCountProvider(playerCount)
	rt.proxyManager.SetSleepWakeHandler(rt.deepSleepMgr.WakeServer)
	rt.proxyManager.SetActivityHandler(func(serverID string) {
		rt.hibernationMgr.RecordActivity(serverID)
		rt.deepSleepMgr.RecordActivity(serverID)
	})
}

// startRuntime follows mandatory wiring and precedes scheduler startup.
func startRuntime(ctx context.Context, life *lifecycle, boot *bootstrap, rt *runtimeComponents) {
	log, store := boot.log, boot.store
	reviewCtx, stopReview := context.WithCancel(ctx)
	rt.stopReview = stopReview
	life.deferClose(stopReview)
	if len(rt.reviewIDs) > 0 {
		life.worker(reviewCtx, func(ctx context.Context) {
			operation.RetryReview(ctx, store, rt.nodeObserver, log, rt.reviewIDs, 15*time.Second)
		})
	}
	rt.clientPool.StartHealthChecker(30 * time.Second)
	life.deferClose(rt.clientPool.StopHealthChecker)
	rt.hibernationMgr.Start(ctx, 30*time.Second)
	life.deferClose(rt.hibernationMgr.Stop)

	if addr := boot.cfg.Proxy.ValkeyURL; addr != "" {
		routeSync := proxy.NewValkeySyncManager(proxy.NewRespClient(addr), "node-local", log)
		rt.stopRouteSync = sync.OnceFunc(func() { _ = routeSync.Close() })
		life.deferClose(rt.stopRouteSync)
		rt.proxyManager.SetValkeySync(routeSync)
		if err := routeSync.Start(ctx); err != nil {
			log.Warn("Failed to subscribe to proxy route updates")
		}
	}
	// A failed start may still have opened direct-knock listeners.
	life.deferClose(func() { _ = rt.proxyManager.Stop() })
	if err := rt.proxyManager.StartContext(ctx); err != nil {
		if ctx.Err() != nil {
			return
		}
		log.Error("Failed to start proxy manager: %v", err)
	}
	rt.deepSleepMgr.Start(ctx, 60*time.Second)
	life.deferClose(rt.deepSleepMgr.Stop)
	startPanelDBBackup(ctx, life, store, boot.cfg, log)
	startModules(ctx, boot, rt.moduleManager)
}

// Start launches no worker. Stop shuts down running workloads, so
// the caller invokes it only on orderly shutdown, not on startup failure.
func startModules(ctx context.Context, boot *bootstrap, moduleManager *module.Manager) {
	log, store := boot.log, boot.store
	// Initialize builtin module templates
	if err := module.InitBuiltinTemplatesContext(ctx, store); err != nil {
		log.Error("Failed to initialize builtin module templates: %v", err)
	}
	// Grandfather modules that were already provisioned with the named
	// host-extension profile before the persisted approval gate existed. This
	// writes system-attributed markers only; it never creates a container.
	if err := module.MigrateHostExtensionApprovals(ctx, store, log); err != nil {
		log.Error("Failed to migrate host-extension module approvals: %v", err)
	}

	// Initialize builtin server blueprints (MINE-143)
	if err := blueprint.InitBuiltinBlueprints(ctx, store); err != nil {
		log.Error("Failed to initialize builtin server blueprints: %v", err)
	}
	if err := moduleManager.StartContext(ctx); err != nil {
		log.Error("Failed to start module manager: %v", err)
	}
}
