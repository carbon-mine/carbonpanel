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

	storage "carbonmine.dev/panel/internal/db"
	"carbonmine.dev/panel/internal/rpc"
)

// shouldAutoStartOnBoot reports whether a persisted server should be started
// when the panel boots.
//
// A deeply-asleep server is excluded here even though it also looks "stopped":
// its container is stopped on purpose to release RAM, and auto-start would
// resurrect it on every panel restart, silently undoing deep sleep. The
// DeepSleepManager, not auto-start, owns that lifecycle (MINE-172).
func shouldAutoStartOnBoot(server *storage.Server) bool {
	if server == nil {
		return false
	}
	if server.Status == storage.StatusDeepSleep {
		return false
	}
	// A create still in progress has no container yet. Boot must not treat
	// that row as a failed start.
	if server.Status == storage.StatusCreating {
		return false
	}
	return server.AutoStart && !server.Detached
}

func startBootServers(ctx context.Context, life *lifecycle, b *bootstrap, rt *runtimeComponents, rpcServer *rpc.Server) {
	store, log := b.store, b.log
	taskScheduler, proxyManager := rt.taskScheduler, rt.proxyManager
	// Auto-start servers that have auto_start enabled
	log.Info("Checking for servers with auto-start enabled...")
	autoStartServers, err := store.ListServersForStartup(ctx)
	if err != nil {
		log.Warn("Failed to auto-start server instances due to error: %v\n", err)
	}

	for i := range autoStartServers {
		if autoStartServers[i].Status == storage.StatusDeepSleep {
			log.Info("Skipping auto-start for deeply-asleep server: %s", autoStartServers[i].Name)
			continue
		}
		if shouldAutoStartOnBoot(autoStartServers[i]) {
			server := autoStartServers[i]
			log.Info("Auto-starting server: %s", server.Name)
			life.worker(ctx, func(ctx context.Context) {
				// Wait a moment for everything to initialize
				select {
				case <-ctx.Done():
					return
				case <-time.After(2 * time.Second):
				}

				if err := taskScheduler.StartServerForBoot(ctx, server); err != nil {
					log.Error("Failed to auto-start server %s: %v", server.Name, err)
					return
				}

				// Start log streaming for this container (whether it was just started or already running)
				if err := rpcServer.StartLogStreaming(server.ContainerID); err != nil {
					log.Error("Failed to start log streaming for auto-started server %s: %v", server.Name, err)
				}

				// Update proxy route if enabled
				if server.ProxyHostname != "" {
					if err := proxyManager.UpdateServerRoute(server); err != nil {
						log.Error("Failed to update proxy route for auto-started server %s: %v", server.Name, err)
					}
				}

				log.Info("Successfully auto-started server: %s", server.Name)
			})
		}
	}
}

func startSessionCleanup(ctx context.Context, life *lifecycle, b *bootstrap) {
	store, log := b.store, b.log
	// Clean expired sessions on startup, then periodically
	if err := store.CleanExpiredSessions(ctx); err != nil {
		log.Error("Failed to clean expired sessions on startup: %v", err)
	}
	life.worker(ctx, func(ctx context.Context) {
		ticker := time.NewTicker(1 * time.Hour)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				if err := store.CleanExpiredSessions(ctx); err != nil {
					log.Error("Failed to clean expired sessions: %v", err)
				}
			case <-ctx.Done():
				return
			}
		}
	})
}
