// SPDX-License-Identifier: MPL-2.0
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.

package services

import (
	"context"
	"strings"
	"testing"

	"connectrpc.com/connect"

	v1 "carbonmine.dev/panel/gen/go/carbonpanel/v1"
	"carbonmine.dev/panel/internal/activity"
	storage "carbonmine.dev/panel/internal/db"
	"carbonmine.dev/panel/internal/operation"
)

// TestResolveWorldOperationRefusesAnActiveStagedDiscard proves the world
// surface (RPC, UI and MCP tool) has the same guard as the CLI and operation
// RPC: releasing a discard cannot reconcile the batch, so the caller must
// restart for startup reconciliation or use the CLI force override. A
// non-discard world operation keeps the existing release behavior.
func TestResolveWorldOperationRefusesAnActiveStagedDiscard(t *testing.T) {
	ctx := context.Background()
	store := newWorldRPCStore(t)
	svc := newWorldRPCService(t, store, t.TempDir(), &worldTestLifecycle{})
	discard := beginInterrupted(t, store, "srv-discard", operation.KindDiscardBatch)
	world := beginInterrupted(t, store, "srv-world", "world-bind")

	_, err := svc.ResolveWorldOperation(ctx, connect.NewRequest(&v1.ResolveWorldOperationRequest{
		ServerId:    discard.ServerID,
		OperationId: discard.ID,
		Note:        "release the discard from the world surface",
	}))
	if connect.CodeOf(err) != connect.CodeFailedPrecondition {
		t.Fatalf("code = %v, want failed_precondition for an active staged discard", connect.CodeOf(err))
	}
	for _, want := range []string{discard.ID, discard.ServerID, "active staged discard", "restart", "-force", "without reconciliation"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("refusal = %q, want %q", err.Error(), want)
		}
	}

	active, err := store.GetServerOperation(ctx, discard.ID)
	if err != nil {
		t.Fatalf("GetServerOperation: %v", err)
	}
	if active.ActiveServer == nil {
		t.Fatal("refusal released the discard's per-server lock")
	}
	if active.Phase != storage.ServerOperationExecuting {
		t.Fatalf("phase = %s, want %s", active.Phase, storage.ServerOperationExecuting)
	}
	var audits int64
	if err := store.DB().Model(&storage.ActivityLog{}).
		Where("event = ?", activity.EventServerOperationResolve).
		Count(&audits).Error; err != nil {
		t.Fatalf("count resolve audit entries: %v", err)
	}
	if audits != 0 {
		t.Fatalf("resolve audit entries = %d, want 0: the discard was not resolved", audits)
	}

	if _, err := svc.ResolveWorldOperation(ctx, connect.NewRequest(&v1.ResolveWorldOperationRequest{
		ServerId:    world.ServerID,
		OperationId: world.ID,
	})); err != nil {
		t.Fatalf("ResolveWorldOperation(world): %v", err)
	}
	resolved, err := store.GetServerOperation(ctx, world.ID)
	if err != nil {
		t.Fatalf("GetServerOperation(world): %v", err)
	}
	if resolved.ActiveServer != nil {
		t.Fatal("non-discard world operation still holds the lock after resolve")
	}
	if still, err := store.GetServerOperation(ctx, discard.ID); err != nil {
		t.Fatalf("GetServerOperation(discard): %v", err)
	} else if still.ActiveServer == nil {
		t.Fatal("resolving a world operation released the discard lock")
	}
}
