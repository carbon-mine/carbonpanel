// SPDX-License-Identifier: MPL-2.0
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.

package rpc

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"time"

	"carbonmine.dev/panel/internal/activity"
	"sync/atomic"
	"testing"

	"carbonmine.dev/panel/internal/db"
	"carbonmine.dev/panel/internal/serverruntime"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func TestMountDoesNotRecoverOrReplaceServices(t *testing.T) {
	store := newTestStore(t)
	srv, err := newRPCServerFixture(t, store, http.NotFoundHandler(), serverruntime.NewAdmissionCoordinator())
	require.NoError(t, err)
	require.NoError(t, store.CreateBackupRecord(t.Context(), &db.BackupRecord{ID: "wedged", ServerID: "world", Path: "missing.zip", Status: db.BackupStatusRestoring}))
	var writes atomic.Int32
	count := func(*gorm.DB) { writes.Add(1) }
	callbacks := store.DB().Callback()
	require.NoError(t, callbacks.Update().Before("gorm:update").Register("test:count", count))
	require.NoError(t, callbacks.Create().Before("gorm:create").Register("test:count", count))
	require.NoError(t, callbacks.Delete().Before("gorm:delete").Register("test:count", count))
	files, player, servers := srv.fileService, srv.playerService, srv.serverService
	for range 2 {
		mux := &recordingMux{inner: http.NewServeMux()}
		srv.registerServices(mux, nil)
		require.Len(t, mux.patterns, len(RegisteredConnectServices))
	}
	require.Zero(t, writes.Load(), "mounting must not replay a backup restore")
	require.Same(t, files, srv.fileService)
	require.Same(t, player, srv.playerService)
	require.Same(t, servers, srv.serverService)
	require.Nil(t, srv.startup.done)
	require.False(t, srv.startup.ready.Load())
}

func TestStartupRecoversOnceBeforeAdmission(t *testing.T) {
	store := newTestStore(t)
	ctx := t.Context()
	require.NoError(t, store.CreateBackupRecord(ctx, &db.BackupRecord{ID: "wedged", ServerID: "world", Path: "missing.zip", Status: db.BackupStatusRestoring}))
	require.NoError(t, store.DB().Create(&db.ServerDisposition{ID: "removed", ServerID: "removed", Phase: db.DispositionDataSettled, Mode: db.DispositionKeepData}).Error)
	srv, err := newRPCServerFixture(t, store, http.NotFoundHandler(), serverruntime.NewAdmissionCoordinator())
	require.NoError(t, err)
	check := func(code int) {
		w := httptest.NewRecorder()
		srv.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/readyz", nil))
		require.Equal(t, code, w.Code)
	}
	check(503)
	rec, err := store.GetBackupRecord(ctx, "wedged")
	require.NoError(t, err)
	require.Equal(t, db.BackupStatusRestoring, rec.Status)
	var scans atomic.Int32
	bound := srv.startup.recovery.bindings
	srv.startup.recovery.bindings = func(ctx context.Context) error {
		scans.Add(1)
		return bound(ctx)
	}
	results := make(chan error, 8)
	for range cap(results) {
		go func() { results <- srv.Start(ctx) }()
	}
	for range cap(results) {
		require.NoError(t, <-results)
	}
	check(200)
	require.EqualValues(t, 1, scans.Load())
	rec, err = store.GetBackupRecord(ctx, "wedged")
	require.NoError(t, err)
	require.Equal(t, "failed", rec.Status)
	disp, err := store.LatestServerDisposition(ctx, "removed")
	require.NoError(t, err)
	require.Equal(t, db.DispositionSettled, disp.Phase)
	var audits int64
	require.NoError(t, store.DB().Model(&db.ActivityLog{}).Where("event = ?", activity.EventBackupRestoreInterrupted).Count(&audits).Error)
	require.EqualValues(t, 1, audits)
	srv.Close()
	check(503)
	require.ErrorIs(t, srv.Start(ctx), context.Canceled)
}

func TestStartupDatabaseFailureDoesNotOpenAdmission(t *testing.T) {
	for _, phase := range []string{"database", "server_dispositions", "backup_records", "servers"} {
		t.Run(phase, func(t *testing.T) {
			store := newTestStore(t)
			srv, err := newRPCServerFixture(t, store, http.NotFoundHandler(), serverruntime.NewAdmissionCoordinator())
			require.NoError(t, err)
			fault := errors.New("scan unavailable")
			if phase == "database" {
				sqlDB, err := store.DB().DB()
				require.NoError(t, err)
				require.NoError(t, sqlDB.Close())
			} else {
				require.NoError(t, store.DB().Callback().Query().After("gorm:query").Register("test:fault", func(tx *gorm.DB) {
					if tx.Statement.Table == phase {
						_ = tx.AddError(fault)
					}
				}))
			}
			err = srv.Start(t.Context())
			require.Error(t, err)
			if phase != "database" {
				require.ErrorIs(t, err, fault)
			}
			require.EqualError(t, srv.Start(t.Context()), err.Error())
			require.False(t, srv.startup.ready.Load())
		})
	}
}

func TestStartupShutdownCancelsRecovery(t *testing.T) {
	store := newTestStore(t)
	srv, err := newRPCServerFixture(t, store, http.NotFoundHandler(), serverruntime.NewAdmissionCoordinator())
	require.NoError(t, err)
	entered := make(chan struct{})
	srv.startup.recovery.deletions = func(ctx context.Context) (int, error) {
		close(entered)
		<-ctx.Done()
		return 0, ctx.Err()
	}
	started := make(chan error, 1)
	go func() { started <- srv.Start(t.Context()) }()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("recovery never entered")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	require.ErrorIs(t, srv.Start(ctx), context.Canceled)
	done := make(chan struct{})
	go func() { srv.Close(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("shutdown did not join recovery")
	}
	require.ErrorIs(t, <-started, context.Canceled)
	require.False(t, srv.startup.ready.Load())
}
