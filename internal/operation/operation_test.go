// SPDX-License-Identifier: MPL-2.0
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.

package operation

import (
	"context"
	"errors"
	"testing"

	"carbonmine.dev/panel/internal/db"
	"carbonmine.dev/panel/internal/platform/logger"
)

type fakeStore struct {
	ops        []db.ServerOperation
	listErr    error
	advanceErr error
	noteErr    error
	advances   []struct{ id, from, to, detail string }
	notes      []struct{ id, detail string }
}

func (f *fakeStore) ListActiveServerOperations(context.Context) ([]db.ServerOperation, error) {
	return f.ops, f.listErr
}

func (f *fakeStore) AdvanceServerOperation(_ context.Context, id, from, to, detail string) error {
	f.advances = append(f.advances, struct{ id, from, to, detail string }{id, from, to, detail})
	return f.advanceErr
}

func (f *fakeStore) NoteActiveServerOperation(_ context.Context, id, detail string) error {
	f.notes = append(f.notes, struct{ id, detail string }{id, detail})
	return f.noteErr
}

type fakeObserver struct {
	observed map[string]Observed
	err      error
}

func (f *fakeObserver) Observe(_ context.Context, serverID, _ string) (Observed, error) {
	if f.err != nil {
		return Observed{}, f.err
	}
	return f.observed[serverID], nil
}

func TestRecoverInterruptedLeavesStagedPublicationForIdentityRecovery(t *testing.T) {
	store := &fakeStore{ops: []db.ServerOperation{{
		ID: "op-apply", ServerID: "srv-1", Kind: "apply-batch", Phase: db.ServerOperationExecuting,
		LastError: UncertainOutcomeMarker,
	}}}
	observer := &fakeObserver{observed: map[string]Observed{
		"srv-1": {Exists: true, Running: true, ContainerID: "replacement"},
	}}
	summary, err := RecoverInterrupted(context.Background(), store, observer, logger.New())
	if err != nil {
		t.Fatalf("RecoverInterrupted: %v", err)
	}
	if summary.NeedsReview != 1 || summary.Recovered != 0 {
		t.Fatalf("summary = %+v, want one review and no release", summary)
	}
	if len(store.advances) != 0 || len(store.notes) != 0 {
		t.Fatalf("staged publication was released or rewritten: advances=%v notes=%v", store.advances, store.notes)
	}
}

func TestRecoverInterruptedLeavesStagedDiscardForBatchReconciliation(t *testing.T) {
	store := &fakeStore{ops: []db.ServerOperation{{
		ID: "op-discard", ServerID: "srv-1", Kind: KindDiscardBatch, Phase: db.ServerOperationExecuting,
		PayloadHash: DiscardBatchPayload("batch-1"),
	}}}
	// Container observation says nothing about staged batch rows. If recovery
	// observed this row it would release the lease before the discard was
	// reconciled.
	observer := &fakeObserver{observed: map[string]Observed{
		"srv-1": {Exists: true, Running: true, ContainerID: "abcdef1234567890"},
	}}

	summary, err := RecoverInterrupted(context.Background(), store, observer, logger.New())
	if err != nil {
		t.Fatalf("RecoverInterrupted: %v", err)
	}
	if summary.NeedsReview != 1 || summary.Recovered != 0 {
		t.Fatalf("summary = %+v, want one review and no release", summary)
	}
	if len(store.advances) != 0 || len(store.notes) != 0 {
		t.Fatalf("staged discard was released or rewritten: advances=%v notes=%v", store.advances, store.notes)
	}
	if !keepsWorldLock(KindDiscardBatch) {
		t.Fatal("a staged discard must keep its lock until batch reconciliation")
	}
}

func TestDiscardPayloadRoundTrips(t *testing.T) {
	for _, tc := range []struct {
		payload, scope, id string
	}{
		{DiscardBatchPayload("batch-1"), DiscardTargetBatch, "batch-1"},
		{DiscardItemPayload("item-1"), DiscardTargetItem, "item-1"},
	} {
		scope, id, ok := ParseDiscardPayload(tc.payload)
		if !ok || scope != tc.scope || id != tc.id {
			t.Fatalf("ParseDiscardPayload(%q) = %q, %q, %v", tc.payload, scope, id, ok)
		}
	}
	for _, payload := range []string{"", "batch-1", "unknown:batch-1", "batch:"} {
		if scope, id, ok := ParseDiscardPayload(payload); ok {
			t.Fatalf("ParseDiscardPayload(%q) = %q, %q, true; want false", payload, scope, id)
		}
	}
}

func TestRecoverInterruptedReleasesObservedOperations(t *testing.T) {
	store := &fakeStore{ops: []db.ServerOperation{
		{ID: "op-1", ServerID: "srv-running", Kind: "start", Phase: db.ServerOperationExecuting},
		{ID: "op-2", ServerID: "srv-absent", Kind: "stop", Phase: db.ServerOperationPrepared},
	}}
	observer := &fakeObserver{observed: map[string]Observed{
		"srv-running": {Exists: true, Running: true, ContainerID: "abcdef1234567890"},
		"srv-absent":  {Exists: false},
	}}

	summary, err := RecoverInterrupted(context.Background(), store, observer, logger.New())
	if err != nil {
		t.Fatalf("RecoverInterrupted: %v", err)
	}
	if summary.Scanned != 2 || summary.Recovered != 2 || summary.NeedsReview != 0 {
		t.Fatalf("summary = %+v, want 2 scanned, 2 recovered", summary)
	}
	if len(store.advances) != 2 {
		t.Fatalf("advances = %d, want 2", len(store.advances))
	}
	for _, advance := range store.advances {
		if advance.to != db.ServerOperationRecovered {
			t.Errorf("advance target = %q, want %q", advance.to, db.ServerOperationRecovered)
		}
	}
	if want := "running"; !contains(store.advances[0].detail, want) {
		t.Errorf("running detail %q does not mention %q", store.advances[0].detail, want)
	}
	if want := "absent"; !contains(store.advances[1].detail, want) {
		t.Errorf("absent detail %q does not mention %q", store.advances[1].detail, want)
	}
}

func TestRecoverInterruptedWorldBindKeepsLockWhenStopped(t *testing.T) {
	store := &fakeStore{ops: []db.ServerOperation{
		{ID: "op-bind", ServerID: "srv-1", Kind: "world-bind", Phase: db.ServerOperationExecuting},
	}}
	// A stopped container is common after a swap: the JVM was stopped before
	// the family was promoted. It does not prove which family is live.
	observer := &fakeObserver{observed: map[string]Observed{
		"srv-1": {Exists: true, Running: false, ContainerID: "abcdef1234567890"},
	}}

	summary, err := RecoverInterrupted(context.Background(), store, observer, logger.New())
	if err != nil {
		t.Fatalf("RecoverInterrupted: %v", err)
	}
	if summary.Recovered != 0 || summary.NeedsReview != 1 || len(store.advances) != 0 {
		t.Fatalf("summary = %+v, advances = %+v; world-bind must keep its lock", summary, store.advances)
	}
	if len(store.notes) != 1 || !contains(store.notes[0].detail, "live level family") {
		t.Fatalf("notes = %+v, want a filesystem resolution note", store.notes)
	}
	if !keepsWorldLock("world-bind") || !contains(nextAction("world-bind"), "live level family") {
		t.Fatal("world-bind must be a lock-keeping kind with an explicit next action")
	}
}

func TestRecoverInterruptedBackupNamesTheNextAction(t *testing.T) {
	store := &fakeStore{ops: []db.ServerOperation{
		{ID: "op-backup", ServerID: "srv-1", Kind: "backup", Phase: db.ServerOperationExecuting},
	}}
	observer := &fakeObserver{observed: map[string]Observed{
		"srv-1": {Exists: true, Running: false},
	}}

	summary, err := RecoverInterrupted(context.Background(), store, observer, logger.New())
	if err != nil {
		t.Fatalf("RecoverInterrupted: %v", err)
	}
	if summary.Recovered != 1 || len(store.advances) != 1 {
		t.Fatalf("summary = %+v, advances = %+v", summary, store.advances)
	}
	detail := store.advances[0].detail
	if !contains(detail, "run the backup again") || !contains(detail, "container stopped") {
		t.Fatalf("backup recovery detail = %q", detail)
	}
}

type fakeSaver struct {
	err error
	ids []string
}

func (f *fakeSaver) ResumeWorldSaves(_ context.Context, serverID string) error {
	f.ids = append(f.ids, serverID)
	return f.err
}

func TestRecoverInterruptedBackupHoldsARunningServerUntilSaveOn(t *testing.T) {
	store := &fakeStore{ops: []db.ServerOperation{
		{ID: "op-backup", ServerID: "srv-1", Kind: "backup", Phase: db.ServerOperationExecuting},
	}}
	observer := &fakeObserver{observed: map[string]Observed{
		"srv-1": {Exists: true, Running: true},
	}}

	summary, err := RecoverInterrupted(context.Background(), store, observer, logger.New())
	if err != nil {
		t.Fatalf("RecoverInterrupted: %v", err)
	}
	if summary.Recovered != 0 || summary.NeedsReview != 1 || len(store.advances) != 0 {
		t.Fatalf("summary = %+v, advances = %+v, want the running backup held", summary, store.advances)
	}
	if len(store.notes) != 1 || !contains(store.notes[0].detail, "save-on") {
		t.Fatalf("note = %+v, want save-on named", store.notes)
	}
}

func TestResumeInterruptedBackupEnablesSavesBeforeRelease(t *testing.T) {
	store := &fakeStore{ops: []db.ServerOperation{
		{ID: "op-backup", ServerID: "srv-1", Kind: "backup", Phase: db.ServerOperationExecuting},
		{ID: "op-delete", ServerID: "srv-delete", Kind: "delete", Phase: db.ServerOperationExecuting},
	}}
	observer := &fakeObserver{observed: map[string]Observed{
		"srv-1":      {Exists: true, Running: true},
		"srv-delete": {Exists: false},
	}}
	saver := &fakeSaver{}

	summary, err := ResumeInterruptedBackups(context.Background(), store, observer, saver, logger.New())
	if err != nil {
		t.Fatalf("ResumeInterruptedBackups: %v", err)
	}
	if summary.Scanned != 1 || summary.Recovered != 1 || len(saver.ids) != 1 || saver.ids[0] != "srv-1" {
		t.Fatalf("summary = %+v, saves = %v", summary, saver.ids)
	}
	if len(store.advances) != 1 || store.advances[0].id != "op-backup" || store.advances[0].to != db.ServerOperationRecovered {
		t.Fatalf("advances = %+v, want only the backup released", store.advances)
	}
	if !contains(store.advances[0].detail, "run the backup again") {
		t.Fatalf("detail = %q", store.advances[0].detail)
	}
}

func TestResumeInterruptedBackupKeepsTheLockWhenSaveOnFails(t *testing.T) {
	store := &fakeStore{ops: []db.ServerOperation{
		{ID: "op-backup", ServerID: "srv-1", Kind: "backup", Phase: db.ServerOperationExecuting},
	}}
	observer := &fakeObserver{observed: map[string]Observed{
		"srv-1": {Exists: true, Running: true},
	}}
	saver := &fakeSaver{err: errors.New("rcon refused")}

	summary, err := ResumeInterruptedBackups(context.Background(), store, observer, saver, logger.New())
	if err != nil {
		t.Fatalf("ResumeInterruptedBackups: %v", err)
	}
	if summary.Recovered != 0 || summary.NeedsReview != 1 || len(store.advances) != 0 {
		t.Fatalf("summary = %+v, advances = %+v, want the lock kept", summary, store.advances)
	}
	if len(store.notes) != 1 || !contains(store.notes[0].detail, "save-on") {
		t.Fatalf("note = %+v", store.notes)
	}
}

func TestRecoverInterruptedDeleteAndMigrationNameTheNextAction(t *testing.T) {
	store := &fakeStore{ops: []db.ServerOperation{
		{ID: "op-delete", ServerID: "srv-delete", Kind: "delete", Phase: db.ServerOperationExecuting},
		{ID: "op-migrate", ServerID: "srv-migrate", Kind: "migrate", Phase: db.ServerOperationExecuting},
		{ID: "op-restore", ServerID: "srv-restore", Kind: "restore", Phase: db.ServerOperationExecuting},
	}}
	observer := &fakeObserver{observed: map[string]Observed{
		"srv-delete":  {Exists: false},
		"srv-migrate": {Exists: true, Running: false},
		"srv-restore": {Exists: true, Running: false},
	}}

	summary, err := RecoverInterrupted(context.Background(), store, observer, logger.New())
	if err != nil {
		t.Fatalf("RecoverInterrupted: %v", err)
	}
	if summary.Recovered != 0 || summary.NeedsReview != 3 || len(store.advances) != 0 {
		t.Fatalf("summary = %+v, advances = %+v, want the world locks kept", summary, store.advances)
	}
	if len(summary.ReviewIDs) != 0 {
		t.Fatalf("review ids = %v, want none; a later retry must not release these locks", summary.ReviewIDs)
	}
	if len(store.notes) != 3 {
		t.Fatalf("notes = %+v, want one next action per held lock", store.notes)
	}
	if !contains(store.notes[0].detail, "confirm the container and the world") {
		t.Fatalf("delete recovery detail = %q", store.notes[0].detail)
	}
	if !contains(store.notes[1].detail, "confirm which node holds the world") {
		t.Fatalf("migration recovery detail = %q", store.notes[1].detail)
	}
	if !contains(store.notes[2].detail, "confirm the world before starting") {
		t.Fatalf("restore recovery detail = %q", store.notes[2].detail)
	}
}

func TestRecoverInterruptedKeepsLockWhenObservationFails(t *testing.T) {
	store := &fakeStore{ops: []db.ServerOperation{
		{ID: "op-1", ServerID: "srv-1", Kind: "start", Phase: db.ServerOperationExecuting},
	}}
	observer := &fakeObserver{err: errors.New("node unreachable")}

	summary, err := RecoverInterrupted(context.Background(), store, observer, logger.New())
	if err != nil {
		t.Fatalf("RecoverInterrupted: %v", err)
	}
	if summary.NeedsReview != 1 || summary.Recovered != 0 {
		t.Fatalf("summary = %+v, want one operation needing review", summary)
	}
	if len(store.advances) != 0 {
		t.Fatalf("observed-state failure must not release the lock, advances = %+v", store.advances)
	}
}

func TestRecoverInterruptedKeepsLockWhenFinalizeFails(t *testing.T) {
	store := &fakeStore{
		ops:        []db.ServerOperation{{ID: "op-1", ServerID: "srv-1", Kind: "start", Phase: db.ServerOperationExecuting}},
		advanceErr: errors.New("phase changed"),
	}
	observer := &fakeObserver{observed: map[string]Observed{"srv-1": {Exists: true}}}

	summary, err := RecoverInterrupted(context.Background(), store, observer, logger.New())
	if err != nil {
		t.Fatalf("RecoverInterrupted: %v", err)
	}
	if summary.NeedsReview != 1 || summary.Recovered != 0 {
		t.Fatalf("summary = %+v, want one operation needing review", summary)
	}
}

func TestRecoverInterruptedListError(t *testing.T) {
	store := &fakeStore{listErr: errors.New("database unavailable")}
	if _, err := RecoverInterrupted(context.Background(), store, &fakeObserver{}, logger.New()); err == nil {
		t.Fatal("expected a list failure to be returned")
	}
}

func contains(haystack, needle string) bool {
	for i := 0; i+len(needle) <= len(haystack); i++ {
		if haystack[i:i+len(needle)] == needle {
			return true
		}
	}
	return false
}
