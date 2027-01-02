// SPDX-License-Identifier: MPL-2.0
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.

package staging

import (
	"context"
	"fmt"
	"time"

	storage "carbonmine.dev/panel/internal/db"
	"carbonmine.dev/panel/internal/nodestorage"
	"carbonmine.dev/panel/internal/platform/logger"
)

// DiscardSweepSummary reports the staged bytes a startup sweep removed, or left
// for the next startup.
type DiscardSweepSummary struct {
	Scanned     int
	Swept       int
	Failed      int
	Deferred    int
	LastFailure error
}

const (
	// discardSweepRowTimeout bounds the database work for one row so one slow
	// query cannot hold startup.
	discardSweepRowTimeout = 30 * time.Second
	// discardSweepMaxRows bounds one startup run. Leftover rows are durable and
	// the next startup continues the deterministic order.
	discardSweepMaxRows = 1000
)

// SweepDiscardedStageBytes removes staged bytes still recorded by content rows
// already marked discarded. A discard replaces its batch rows before it deletes
// bytes, so a failed removal leaves the row discarded with its stage_path but
// nothing retries it once its journal row is gone. The discarded row is the
// durable marker: the sweep removes only .carbon-panel/staged/<row> paths,
// treats a missing directory as done, clears the path after success, and leaves
// a failed row for the next startup instead of aborting the rest.
func SweepDiscardedStageBytes(ctx context.Context, store *storage.Store, log *logger.Logger, resolvers ...*nodestorage.Resolver) (DiscardSweepSummary, error) {
	var summary DiscardSweepSummary
	if store == nil {
		return summary, nil
	}
	rows, err := store.ListDiscardedContentWithStagePath(ctx)
	if err != nil {
		return summary, fmt.Errorf("list discarded staged bytes: %w", err)
	}
	summary.Scanned = len(rows)
	if len(rows) == 0 {
		return summary, nil
	}
	if len(rows) > discardSweepMaxRows {
		summary.Deferred = len(rows) - discardSweepMaxRows
		rows = rows[:discardSweepMaxRows]
	}
	resolver := firstResolver(resolvers)
	accessors := make(map[string]nodestorage.Accessor)
	defer func() {
		for _, acc := range accessors {
			_ = acc.Close()
		}
	}()
	for i := range rows {
		row := rows[i]
		acc, ok := accessors[row.ServerID]
		if !ok {
			server, err := store.GetServer(ctx, row.ServerID)
			if err != nil {
				summary.Failed++
				summary.LastFailure = err
				logDiscardSweepFailure(log, row, fmt.Errorf("load server: %w", err))
				continue
			}
			acc, err = openAccessor(ctx, store, server, resolver)
			if err != nil {
				summary.Failed++
				summary.LastFailure = err
				logDiscardSweepFailure(log, row, fmt.Errorf("open server storage: %w", err))
				continue
			}
			accessors[row.ServerID] = acc
		}
		if err := RemoveStagedBytes(acc, row.StagePath); err != nil {
			summary.Failed++
			summary.LastFailure = err
			logDiscardSweepFailure(log, row, err)
			continue
		}
		clearCtx, cancel := context.WithTimeout(ctx, discardSweepRowTimeout)
		err := store.ClearStagedContentStagePath(clearCtx, row.ID)
		cancel()
		if err != nil {
			summary.Failed++
			summary.LastFailure = err
			logDiscardSweepFailure(log, row, fmt.Errorf("clear stage path: %w", err))
			continue
		}
		summary.Swept++
	}
	if log != nil {
		log.Warn("Discarded staged bytes: %d scanned, %d swept, %d failed, %d deferred to the next startup",
			summary.Scanned, summary.Swept, summary.Failed, summary.Deferred)
	}
	return summary, nil
}

func logDiscardSweepFailure(log *logger.Logger, row storage.StagedContentChange, cause error) {
	if log == nil {
		return
	}
	log.Warn("Discarded staged bytes for content %s on server %s stay for the next startup: %v",
		row.ID, row.ServerID, cause)
}
