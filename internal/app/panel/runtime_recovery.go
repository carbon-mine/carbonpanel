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
	"fmt"

	"carbonmine.dev/panel/internal/docker"
	"carbonmine.dev/panel/internal/operation"
	"carbonmine.dev/panel/internal/snapshot"
	"carbonmine.dev/panel/internal/staging"
)

// commandSaver sends save-on through the panel command path. It does not
// start a stopped server.
type commandSaver struct {
	sender snapshot.CommandSender
}

func (c commandSaver) ResumeWorldSaves(ctx context.Context, serverID string) error {
	return snapshot.ResumeWorldSaves(ctx, c.sender, serverID)
}

// Recovery must observe a server on its own node. The local daemon would
// report a remote container absent and could incorrectly release its lock.
func recoverOperations(ctx context.Context, boot *bootstrap, nodeLocator *docker.Locator) (operation.Observer, []string, error) {
	store, log := boot.store, boot.log
	nodeObserver := operation.NewNodeDockerObserver(func(ctx context.Context, serverID string) (*docker.Client, error) {
		server, err := store.GetServer(ctx, serverID)
		if err != nil {
			return nil, fmt.Errorf("load server %s for operation recovery: %w", serverID, err)
		}
		if server == nil {
			return nil, fmt.Errorf("server %s is not configured", serverID)
		}
		return nodeLocator.For(ctx, server.NodeID)
	})
	summary, err := operation.RecoverInterrupted(ctx, store, nodeObserver, log)
	if err != nil {
		return nil, nil, err
	}
	if summary.Scanned > 0 {
		log.Warn("Interrupted server operations: %d scanned, %d recovered, %d require review", summary.Scanned, summary.Recovered, summary.NeedsReview)
	}
	return nodeObserver, summary.ReviewIDs, ctx.Err()
}

func reconcileContainers(ctx context.Context, boot *bootstrap) error {
	cfg, log, store, dockerClient := boot.cfg, boot.log, boot.store, boot.dockerClient
	// Ensure Docker network exists
	if err := dockerClient.EnsureNetworkContext(ctx); err != nil {
		log.Error("Failed to ensure Docker network: %v", err)
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	// Adopt before purging. Only this installation's orphans are eligible,
	// and a database read failure aborts reconciliation before any deletion.
	log.Info("Reconciling containers with database state...")
	if err := docker.ReconcileAndCleanupContainers(ctx, store, dockerClient, log, docker.ReconcileOptions{
		PurgeOrphans: cfg.Docker.ReconcilePurgeOrphans,
	}); err != nil {
		// An offline daemon is recoverable; an incomplete ownership scan is not.
		var scanErr *docker.ReconcileScanError
		if errors.As(err, &scanErr) {
			return err
		}
		log.Error("Failed to reconcile/cleanup containers: %v", err)
	}
	return ctx.Err()
}

func recoverStagingAndBackups(ctx context.Context, boot *bootstrap, rt *runtimeComponents) error {
	store, log, storageResolver := boot.store, boot.log, rt.storageResolver
	// A staged discard replaces its batch rows before it deletes staged bytes.
	// Operation recovery above kept the lock because container observation
	// cannot prove the batch state; finish the idempotent discard now so a
	// discarded DELETE item is never left staged for a later apply.
	if summary, recErr := staging.RecoverInterruptedDiscards(ctx, store, log, storageResolver); recErr != nil {
		return recErr
	} else if summary.Scanned > 0 {
		log.Warn("Interrupted staged discards: %d scanned, %d reconciled, %d still locked", summary.Scanned, summary.Reconciled, summary.NeedsReview)
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	// A byte removal that failed after the batch rows were replaced leaves a
	// discarded row with its stage_path and no journal row to retry it. The row
	// is the durable marker, so sweep what it recorded now.
	if _, sweepErr := staging.SweepDiscardedStageBytes(ctx, store, log, storageResolver); sweepErr != nil {
		return sweepErr
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	// A backup interrupted while its JVM is still running may have left saves
	// off. Turn them back on before idle managers or boot can use that world,
	// and keep the lock when the command fails. This does not start a stopped
	// server.
	if summary, recErr := operation.ResumeInterruptedBackups(ctx, store, rt.nodeObserver, commandSaver{rt.sender}, log); recErr != nil {
		return fmt.Errorf("resume saves after interrupted backups: %w", recErr)
	} else if summary.Scanned > 0 {
		log.Warn("Interrupted backups: %d scanned, %d recovered after save-on, %d still locked", summary.Scanned, summary.Recovered, summary.NeedsReview)
	}
	return ctx.Err()
}
