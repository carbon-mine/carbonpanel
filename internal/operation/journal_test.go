// SPDX-License-Identifier: MPL-2.0
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.

package operation

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"carbonmine.dev/panel/internal/config"
	"carbonmine.dev/panel/internal/db"
	"carbonmine.dev/panel/internal/platform/logger"
	"gorm.io/gorm"
)

func openJournalStore(t *testing.T) *db.Store {
	t.Helper()
	store, err := db.NewSQLiteStore(&config.Config{
		Database: config.DatabaseConfig{
			Path:        filepath.Join(t.TempDir(), "journal.db"),
			AutoMigrate: true,
		},
		Docker: config.DockerConfig{Host: "unix:///var/run/docker.sock"},
	})
	if err != nil {
		t.Fatalf("create store: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store
}

func openJournalStores(t *testing.T) (store, competing *db.Store) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "journal.db")
	open := func(maxConnections int) *db.Store {
		opened, err := db.NewSQLiteStore(&config.Config{
			Database: config.DatabaseConfig{
				Path: path, AutoMigrate: true, MaxConnections: maxConnections,
			},
			Docker: config.DockerConfig{Host: "unix:///var/run/docker.sock"},
		})
		if err != nil {
			t.Fatalf("create store: %v", err)
		}
		t.Cleanup(func() { _ = opened.Close() })
		return opened
	}
	store = open(5)
	competing = open(1)
	if err := competing.DB().Exec("PRAGMA busy_timeout = 0").Error; err != nil {
		t.Fatalf("set busy timeout: %v", err)
	}
	return store, competing
}

func afterDeleteClaimRead(t *testing.T, store *db.Store, fn func(*gorm.DB)) *atomic.Bool {
	t.Helper()
	var armed, fired atomic.Bool
	armed.Store(true)
	if err := store.DB().Callback().Query().After("gorm:query").Register("test:after_delete_claim_read", func(tx *gorm.DB) {
		if tx.Statement.Table != "server_operations" {
			return
		}
		if _, transaction := tx.Statement.ConnPool.(gorm.TxCommitter); !transaction {
			return
		}
		if armed.CompareAndSwap(true, false) {
			fired.Store(true)
			fn(tx)
		}
	}); err != nil {
		t.Fatalf("register query callback: %v", err)
	}
	return &fired
}

func competingJournalWrite(competing *db.Store, name string) error {
	return competing.DB().Exec("UPDATE servers SET name = ? WHERE id = ?", name, "srv-other").Error
}

// A write that another connection sends while ClaimDeleteDisposition is between
// its journal read and disposition write does not fail the delete claim.
func TestClaimDeleteDispositionIsNotFailedByAWriteDuringItsLookup(t *testing.T) {
	ctx := context.Background()
	store, competing := openJournalStores(t)
	target := &db.Server{ID: "srv-delete", Name: "srv-delete", NodeID: "node-1", ModLoader: db.ModLoaderFabric, MCVersion: "1.21.1"}
	if err := store.CreateServer(ctx, target); err != nil {
		t.Fatal(err)
	}
	if err := store.CreateServer(ctx, &db.Server{ID: "srv-other", Name: "srv-other", NodeID: "node-2", ModLoader: db.ModLoaderFabric, MCVersion: "1.21.1"}); err != nil {
		t.Fatal(err)
	}
	scanned, err := store.BeginServerDisposition(ctx, &db.ServerDisposition{
		ServerID: target.ID, Name: target.Name, NodeID: target.NodeID, Mode: db.DispositionDelete,
	})
	if err != nil {
		t.Fatal(err)
	}
	operationID, _, err := store.BeginServerOperation(ctx, target.ID, target.NodeID, "", "delete-claim", "delete", Digest("delete", target))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.AdvanceServerOperation(ctx, operationID.ID, db.ServerOperationPrepared, db.ServerOperationExecuting, ""); err != nil {
		t.Fatal(err)
	}

	var competingErr error
	fired := afterDeleteClaimRead(t, store, func(*gorm.DB) {
		competingErr = competingJournalWrite(competing, "during-claim")
	})
	claimed, err := ClaimDeleteDisposition(context.WithValue(ctx, journalOwnerKey{}, operationID.ID), store, &db.ServerDisposition{
		ServerID: target.ID, Name: target.Name, NodeID: target.NodeID, Mode: db.DispositionDelete,
	}, scanned)
	if !fired.Load() {
		t.Fatal("the competing write must run inside the claim transaction")
	}
	if err != nil {
		t.Fatalf("ClaimDeleteDisposition failed while the competing write returned %v: %v", competingErr, err)
	}
	if claimed == nil || claimed.ID != scanned.ID || claimed.Phase != db.DispositionPending {
		t.Fatalf("claimed disposition = %+v, want the scanned pending row", claimed)
	}
	if competingErr == nil || !strings.Contains(competingErr.Error(), "database is locked") {
		t.Fatalf("competing write error = %v, want database is locked", competingErr)
	}
	if err := competingJournalWrite(competing, "after-claim"); err != nil {
		t.Fatalf("writer lock not released after claim: %v", err)
	}
}

func TestRunJournaledReplaysCompletedRequest(t *testing.T) {
	store := openJournalStore(t)
	server := &db.Server{ID: "srv", NodeID: "node", ContainerID: "cont"}
	calls := 0
	mutate := func() error {
		calls++
		return nil
	}
	ctx := context.Background()
	if err := RunJournaled(ctx, store, logger.New(), server, "start", "req-1", mutate); err != nil {
		t.Fatal(err)
	}
	if err := RunJournaled(ctx, store, logger.New(), server, "start", "req-1", mutate); err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Fatalf("mutate calls = %d, want 1", calls)
	}
}

func TestRunJournaledOutcomeKeepsLockOnUncertainEffect(t *testing.T) {
	store := openJournalStore(t)
	server := &db.Server{ID: "srv", NodeID: "node", ContainerID: "cont"}
	outcome, err := RunJournaledOutcome(context.Background(), store, logger.New(), server, "world-bind", "req-uncertain", "",
		func(context.Context) (bool, error) { return true, errors.New("restart not observed") })
	if err == nil || !strings.Contains(err.Error(), "restart not observed") {
		t.Fatalf("want the original uncertainty, got %v", err)
	}
	if outcome.Outcome != string(OutcomeUnknown) || outcome.OperationID == "" {
		t.Fatalf("outcome = %+v, want unknown with an operation id", outcome)
	}
	active, err := store.ListActiveServerOperations(context.Background())
	if err != nil || len(active) != 1 {
		t.Fatalf("active = %+v, %v; uncertain operation must keep its lock", active, err)
	}
	if active[0].Phase != db.ServerOperationExecuting {
		t.Fatalf("phase = %q, want executing", active[0].Phase)
	}
	if !strings.Contains(active[0].LastError, "confirm the live world") {
		t.Fatalf("LastError = %q, want an explicit operator note", active[0].LastError)
	}
	view := DescribeAt(&active[0], time.Now())
	if view.Outcome != OutcomeUnknown || view.NextAction != ActionResolve || !view.HoldsLock {
		t.Fatalf("view = %+v, want immediate unknown with resolve action and held lock", view)
	}
	// A replayed request id must not start a second attempt.
	if _, err := RunJournaledOutcome(context.Background(), store, logger.New(), server, "world-bind", "req-uncertain", "",
		func(context.Context) (bool, error) { t.Fatal("must not retry"); return false, nil }); !errors.Is(err, ErrInProgress) {
		t.Fatalf("replay error = %v, want ErrInProgress", err)
	}
}

func TestRunJournaledOutcomeDefiniteFailureReleasesLock(t *testing.T) {
	store := openJournalStore(t)
	server := &db.Server{ID: "srv", NodeID: "node", ContainerID: "cont"}
	_, err := RunJournaledOutcome(context.Background(), store, logger.New(), server, "world-bind", "req-failed", "",
		func(context.Context) (bool, error) { return false, errors.New("archive rejected") })
	if err == nil {
		t.Fatal("want the failure")
	}
	active, err := store.ListActiveServerOperations(context.Background())
	if err != nil || len(active) != 0 {
		t.Fatalf("active = %+v, %v; definite failure must release the lock", active, err)
	}
}

func TestDeleteDispositionSettlementRequiresActiveOwner(t *testing.T) {
	ctx := context.Background()
	store := openJournalStore(t)
	server := &db.Server{ID: "srv-owned", NodeID: "node"}

	t.Run("data outcome", func(t *testing.T) {
		disposition, err := store.BeginServerDisposition(ctx, &db.ServerDisposition{ServerID: server.ID, Mode: db.DispositionDelete})
		if err != nil {
			t.Fatal(err)
		}
		op, _, err := store.BeginServerOperation(ctx, server.ID, server.NodeID, "", "delete-outcome", "delete", Digest("delete", server))
		if err != nil {
			t.Fatal(err)
		}
		if err := store.AdvanceServerOperation(ctx, op.ID, db.ServerOperationPrepared, db.ServerOperationExecuting, ""); err != nil {
			t.Fatal(err)
		}
		if err := store.ResolveServerOperation(ctx, op.ID, "operator checked replacement world"); err != nil {
			t.Fatal(err)
		}
		disposition.WorldRemoved = true
		owned := context.WithValue(ctx, journalOwnerKey{}, op.ID)
		if err := RecordDeleteDispositionData(owned, store, disposition); err == nil {
			t.Fatal("recorded a delete outcome after ownership was released")
		}
		stored, err := store.LatestServerDisposition(ctx, server.ID)
		if err != nil || stored == nil {
			t.Fatalf("LatestServerDisposition: %+v, %v", stored, err)
		}
		if stored.Mode != db.DispositionOperatorReleased || stored.Phase != db.DispositionSettled || stored.WorldRemoved {
			t.Fatalf("disposition after stale outcome = %+v, want operator release without world removal", stored)
		}
	})

	t.Run("final settlement", func(t *testing.T) {
		other := &db.Server{ID: "srv-settle-owned", NodeID: "node"}
		disposition, err := store.BeginServerDisposition(ctx, &db.ServerDisposition{ServerID: other.ID, Mode: db.DispositionDelete})
		if err != nil {
			t.Fatal(err)
		}
		if err := store.RecordServerDispositionData(ctx, disposition.ID, true); err != nil {
			t.Fatal(err)
		}
		op, _, err := store.BeginServerOperation(ctx, other.ID, other.NodeID, "", "delete-settle", "delete", Digest("delete", other))
		if err != nil {
			t.Fatal(err)
		}
		if err := store.AdvanceServerOperation(ctx, op.ID, db.ServerOperationPrepared, db.ServerOperationExecuting, ""); err != nil {
			t.Fatal(err)
		}
		if err := store.ResolveServerOperation(ctx, op.ID, "operator checked replacement world"); err != nil {
			t.Fatal(err)
		}
		owned := context.WithValue(ctx, journalOwnerKey{}, op.ID)
		if err := SettleDeleteDisposition(owned, store, disposition); err == nil {
			t.Fatal("settled a delete disposition after ownership was released")
		}
		stored, err := store.LatestServerDisposition(ctx, other.ID)
		if err != nil || stored == nil {
			t.Fatalf("LatestServerDisposition: %+v, %v", stored, err)
		}
		if stored.Phase != db.DispositionDataSettled {
			t.Fatalf("disposition phase after stale settlement = %s, want data_settled", stored.Phase)
		}
	})
}

func TestRunJournaledDoesNotReplayFailedRequest(t *testing.T) {
	store := openJournalStore(t)
	server := &db.Server{ID: "srv", NodeID: "node", ContainerID: "cont"}
	calls := 0
	mutate := func() error {
		calls++
		return errors.New("disk full")
	}
	ctx := context.Background()
	err := RunJournaled(ctx, store, logger.New(), server, "start", "req-fail", mutate)
	if err == nil || err.Error() != "disk full" {
		t.Fatalf("first error = %v", err)
	}
	err = RunJournaled(ctx, store, logger.New(), server, "start", "req-fail", mutate)
	if !errors.Is(err, ErrAlreadyFailed) {
		t.Fatalf("replay error = %v, want ErrAlreadyFailed", err)
	}
	if calls != 1 {
		t.Fatalf("mutate calls = %d, want 1", calls)
	}
}

func TestRunJournaledInProgressDoesNotStartSecondMutation(t *testing.T) {
	store := openJournalStore(t)
	server := &db.Server{ID: "srv", NodeID: "node", ContainerID: "cont"}
	started := make(chan struct{})
	release := make(chan struct{})
	defer close(release)
	go func() {
		_ = RunJournaled(context.Background(), store, logger.New(), server, "stop", "req-live", func() error {
			close(started)
			<-release
			return nil
		})
	}()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("mutation did not start")
	}
	err := RunJournaled(context.Background(), store, logger.New(), server, "stop", "req-live", func() error {
		t.Fatal("second mutation ran")
		return nil
	})
	if !errors.Is(err, ErrInProgress) {
		t.Fatalf("second call = %v, want ErrInProgress", err)
	}
}

func TestRunJournaledEmptyRequestIDIsNotIdempotent(t *testing.T) {
	store := openJournalStore(t)
	server := &db.Server{ID: "srv", NodeID: "node", ContainerID: "cont"}
	calls := 0
	for i := 0; i < 2; i++ {
		if err := RunJournaled(context.Background(), store, logger.New(), server, "start", "", func() error {
			calls++
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	if calls != 2 {
		t.Fatalf("mutate calls = %d, want 2", calls)
	}
}

func TestRunJournaledSameRequestIDDifferentKindsBothRun(t *testing.T) {
	store := openJournalStore(t)
	server := &db.Server{ID: "srv", NodeID: "node", ContainerID: "cont"}
	var kinds []string
	for _, kind := range []string{"stop", "start"} {
		kind := kind
		if err := RunJournaled(context.Background(), store, logger.New(), server, kind, "req-shared", func() error {
			kinds = append(kinds, kind)
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	if len(kinds) != 2 || kinds[0] != "stop" || kinds[1] != "start" {
		t.Fatalf("kinds = %v", kinds)
	}
}

func TestValidateRequestIDRejectsOversizedKey(t *testing.T) {
	id := strings.Repeat("a", 129)
	if err := ValidateRequestID(id); err == nil {
		t.Fatal("expected an oversized request id to be rejected")
	}
	store := openJournalStore(t)
	err := RunJournaled(context.Background(), store, logger.New(), &db.Server{ID: "srv"}, "start", id, func() error {
		t.Fatal("mutate ran")
		return nil
	})
	if err == nil {
		t.Fatal("expected RunJournaled to reject the request id")
	}
}
