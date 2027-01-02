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
	"time"

	"carbonmine.dev/panel/internal/config"
	storage "carbonmine.dev/panel/internal/db"
	"carbonmine.dev/panel/internal/docker"
	"carbonmine.dev/panel/internal/hostmount"
	"carbonmine.dev/panel/internal/platform/logger"
)

func storageDirs(cfg *config.Config) hostmount.Dirs {
	return hostmount.Dirs{
		DataDir:   cfg.Storage.DataDir,
		BackupDir: cfg.Storage.BackupDir,
		TempDir:   cfg.Storage.TempDir,
	}
}

func prepareStorage(dirs hostmount.Dirs, log *logger.Logger) error {
	for _, dir := range []string{dirs.DataDir, dirs.BackupDir, dirs.TempDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return fmt.Errorf("failed to create directory %s: %w", dir, err)
		}
	}
	// Reject unwritable paths and missing data mounts before creating the
	// database. The daemon-backed check later covers mounts we can't see here.
	if err := hostmount.ValidateDirs(dirs); err != nil {
		return fmt.Errorf("storage directory check failed: %w", err)
	}
	if err := hostmount.CheckMounted(dirs); err != nil {
		return fmt.Errorf("volume mapping check failed: %w", err)
	}
	// Backups and scratch space are allowed to live outside a volume (an
	// S3-only deployment keeps a local scratch directory), but the operator
	// should know when their contents will not survive a recreate.
	for _, warning := range hostmount.UnmountedWarnings(dirs) {
		log.Warn("%s is not on a volume mount, so its contents are lost when this container is recreated", warning)
	}
	if err := hostmount.CheckOverride(); err != nil {
		return fmt.Errorf("volume mapping check failed: %w", err)
	}
	return nil
}

func (b *bootstrap) openResources(ctx context.Context, life *lifecycle, opts commandOptions) error {
	store, err := storage.NewSQLiteStore(b.cfg)
	if err != nil {
		return fmt.Errorf("failed to initialize storage: %w", err)
	}
	life.deferClose(func() { _ = store.Close() })
	b.store = store
	warnWeakRCONPasswords(ctx, store, b.log)

	if opts.operationsCommand != "" {
		return runOperationsCommand(ctx, store, opts.operationsCommand, opts.operationID, opts.operationNote, opts.serverID, opts.operationsForce, os.Stdout)
	}

	if pruned, pruneErr := store.PruneServerOperations(ctx, time.Now().UTC().Add(-storage.ServerOperationRetention)); pruneErr != nil {
		b.log.Error("Failed to prune terminal server operations: %v", pruneErr)
	} else if pruned > 0 {
		b.log.Info("Pruned %d terminal server operations older than 30 days", pruned)
	}
	return b.openDocker(ctx, life)
}

func warnWeakRCONPasswords(ctx context.Context, store *storage.Store, log *logger.Logger) {
	// Report legacy deterministic/blank RCON passwords. Existing values are
	// deliberately not rewritten: a blank password means RCON is disabled in
	// Minecraft, and rotating a live server's credential silently would break
	// operators and automation. Operators rotate through server configuration.
	if servers, listErr := store.ListServers(ctx); listErr == nil {
		for _, srv := range servers {
			serverCfg, cfgErr := store.GetServerConfig(ctx, srv.ID)
			if cfgErr != nil || serverCfg == nil || serverCfg.RCONPassword == nil {
				continue
			}
			if serverCfg.EnableRCON != nil && !*serverCfg.EnableRCON {
				continue
			}
			if !storage.IsWeakRCONPassword(*serverCfg.RCONPassword) {
				continue
			}
			if *serverCfg.RCONPassword == "" {
				log.Warn("Server %s has an empty RCON password; RCON is disabled by Minecraft. Set a password in server configuration to enable it.", srv.ID)
			} else {
				log.Warn("Server %s still uses a predictable default RCON password; set a new password in server configuration.", srv.ID)
			}
		}
	}
}

func (b *bootstrap) openDocker(ctx context.Context, life *lifecycle) error {
	cfg, log := b.cfg, b.log
	// Load or create this controller installation's stable identity. It scopes
	// container ownership: another panel sharing the same Docker daemon is
	// recognised as foreign and never adopted or purged, while restarts and
	// database restores of this installation keep ownership of their containers.
	installationID, err := docker.LoadOrCreateInstallationID(cfg.Storage.DataDir)
	if err != nil {
		return fmt.Errorf("failed to initialize controller installation identity: %w", err)
	}
	log.Info("Controller installation identity: %s", installationID)

	// Initialize Docker client with configuration
	dockerClient, err := docker.NewClient(cfg.Docker.Host, log, docker.ClientConfig{
		APIVersion:      cfg.Docker.Version,
		NetworkName:     cfg.Docker.NetworkName,
		NetworkMTU:      cfg.Docker.NetworkMTU,
		RegistryURL:     cfg.Docker.RegistryURL,
		DNS:             cfg.Docker.DNS,
		Labels:          cfg.Docker.Labels,
		EnableRateLimit: cfg.Docker.EnableRateLimit,
		RateLimitPerMin: cfg.Docker.RateLimitPerMin,
		RateLimitBurst:  cfg.Docker.RateLimitBurst,
		ProxyEnabled:    cfg.Proxy.Enabled,
		InstallationID:  installationID,
		// A writable-layer cap only helps a writable root; the container
		// constructor decides whether it applies.
		ContainerWritableMB: cfg.Storage.ContainerWritableMB,
		WorldQuotaMB:        cfg.Storage.WorldQuotaMB,
		// B-09: opt-in strict image provenance. Off by default so existing
		// tag-based version selection keeps working.
		RequirePinnedImages: cfg.Docker.RequirePinnedDigests,
	})
	if err != nil {
		return fmt.Errorf("failed to initialize Docker client: %w", err)
	}
	life.deferClose(func() {
		if !b.poolOwnsClient {
			_ = dockerClient.Close()
		}
	})
	b.dockerClient = dockerClient

	mapping, err := hostmount.Resolve(ctx, dockerClient, storageDirs(cfg))
	if err != nil {
		return fmt.Errorf("volume mapping check failed: %w", err)
	}
	hostmount.Configure(mapping)
	life.deferClose(func() { hostmount.Configure(hostmount.Mapping{}) })
	if mapping.Translated {
		log.Info("Server data directory %s maps to %s on the Docker host (%s)", mapping.ContainerDir, mapping.HostDir, mapping.Origin)
	} else {
		log.Info("Server data directory %s is used as-is by the Docker host (%s)", mapping.ContainerDir, mapping.Origin)
	}
	if mapping.Mismatch {
		log.Warn("CARBONPANEL_HOST_DATA_PATH=%s disagrees with the volume the daemon reports (%s); the mount is used and the variable can be removed",
			mapping.OverrideDir, mapping.HostDir)
	}
	return nil
}
