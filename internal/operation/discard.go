// SPDX-License-Identifier: MPL-2.0
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.

package operation

import (
	"errors"
	"fmt"
	"strings"

	"carbonmine.dev/panel/internal/db"
)

// KindDiscardBatch journals a staged update-batch discard. A discard only
// replaces batch rows and deletes staged bytes; it never writes the live
// server tree. A crash can still leave those two steps disagreeing, and
// container observation cannot prove which batch rows are safe to leave
// behind. Generic startup recovery therefore keeps this kind's lock, and
// staging.RecoverInterruptedDiscards finishes the idempotent discard before
// advancing the row. The target is recorded in PayloadHash as "batch:<id>" or
// "item:<id>" so recovery finishes exactly the unit the caller discarded.
const KindDiscardBatch = "discard-update-batch"

// Discard target scopes recorded in a KindDiscardBatch payload hash.
const (
	DiscardTargetBatch = "batch"
	DiscardTargetItem  = "item"
)

// ErrActiveDiscardResolve marks a resolve surface refusing to release an active
// staged discard. Its batch rows and staged bytes still need reconciliation.
var ErrActiveDiscardResolve = errors.New("active staged discard may not be resolved without reconciliation")

// DiscardResolveRefusal is returned by CheckResolvable for an active staged
// discard. It carries the identifiers the operator needs to finish recovery.
type DiscardResolveRefusal struct {
	OperationID string
	ServerID    string
}

func (e *DiscardResolveRefusal) Error() string {
	return fmt.Sprintf(
		"operation %s on server %s is an active staged discard that may not be reconciled by resolve: restart the panel so startup reconciliation runs, or use the CLI `-operations resolve -operation-id %s -force` to release it without reconciliation",
		e.OperationID, e.ServerID, e.OperationID)
}

// Unwrap lets callers classify the refusal with errors.Is.
func (e *DiscardResolveRefusal) Unwrap() error { return ErrActiveDiscardResolve }

// CheckResolvable reports whether a resolve surface may release op. An active
// staged discard is refused unless force is set: releasing its lock cannot
// reconcile the batch or sweep the staged bytes, so the caller must restart for
// startup reconciliation or use the CLI-only force override. A row that no
// longer holds a lock is already released and needs no guard.
func CheckResolvable(op db.ServerOperation, force bool) error {
	if force || op.ActiveServer == nil || op.Kind != KindDiscardBatch {
		return nil
	}
	return &DiscardResolveRefusal{OperationID: op.ID, ServerID: op.ServerID}
}

// DiscardBatchPayload records the batch a whole-batch discard owns.
func DiscardBatchPayload(batchID string) string {
	return DiscardTargetBatch + ":" + batchID
}

// DiscardItemPayload records the staged row an item discard owns.
func DiscardItemPayload(itemID string) string {
	return DiscardTargetItem + ":" + itemID
}

// ParseDiscardPayload reads the target recorded by a discard journal row. A
// row written before the target was recorded reports false; recovery then
// releases the lock only when the server has no staged content or config left.
func ParseDiscardPayload(payload string) (scope, id string, ok bool) {
	scope, id, found := strings.Cut(strings.TrimSpace(payload), ":")
	if !found || id == "" {
		return "", "", false
	}
	switch scope {
	case DiscardTargetBatch, DiscardTargetItem:
		return scope, id, true
	default:
		return "", "", false
	}
}

// DiscardTarget identifies the unit a discard journal row owns.
func DiscardTarget(op db.ServerOperation) (scope, id string, ok bool) {
	if op.Kind != KindDiscardBatch {
		return "", "", false
	}
	return ParseDiscardPayload(op.PayloadHash)
}
