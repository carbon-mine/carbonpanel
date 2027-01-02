// SPDX-License-Identifier: MPL-2.0
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.

package scheduler

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"carbonmine.dev/panel/internal/db"
	"carbonmine.dev/panel/internal/docker"
	"carbonmine.dev/panel/internal/serverruntime"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

// After the scheduled start's journal check, its next Done call is the
// coordinator's select, after registering the waiter under the node key.
type bootAdmissionWaiter struct {
	context.Context
	journalRead atomic.Bool
	queued      chan struct{}
}

func (w *bootAdmissionWaiter) Done() <-chan struct{} {
	if w.journalRead.CompareAndSwap(true, false) {
		close(w.queued)
	}
	return w.Context.Done()
}

func TestStartServerForBootSettlesBeforeQueuedStartOnCancellation(t *testing.T) {
	for _, status := range []db.ServerStatus{db.StatusStopped, db.StatusPaused} {
		t.Run(string(status), func(t *testing.T) {
			var starts, unpauses atomic.Int32
			api := &lifecycleClaimAPI{
				inspectPaused: status == db.StatusPaused,
				onStart:       func() { starts.Add(1) },
				onUnpause:     func() { unpauses.Add(1) },
			}
			s, store := newLifecycleClaimScheduler(t, api)
			t.Cleanup(func() { _ = s.docker.Close() })
			ctx := t.Context()
			boot := &db.Server{ID: "boot", Name: "Boot", NodeID: "node", ContainerID: "boot-container", Status: status, Memory: 3072}
			next := &db.Server{ID: "next", Name: "Next", NodeID: "node", ContainerID: "next-container", Status: db.StatusStopped, Memory: 3072}
			require.NoError(t, store.CreateServer(ctx, boot))
			require.NoError(t, store.CreateServer(ctx, next))

			bootCtx, cancelBoot := context.WithCancel(ctx)
			defer cancelBoot()
			waitCtx, cancelWait := context.WithTimeout(ctx, 10*time.Second)
			defer cancelWait()
			waiter := &bootAdmissionWaiter{Context: waitCtx, queued: make(chan struct{})}
			require.NoError(t, store.DB().Callback().Query().After("gorm:query").Register("test:journal_read", func(tx *gorm.DB) {
				if _, ok := tx.Statement.Model.(*db.ServerOperation); ok && tx.Statement.Context == waiter {
					waiter.journalRead.Store(true)
				}
			}))

			// Block before the transaction so SQLite's single connection cannot
			// serialize the two starts in place of the admission coordinator.
			nextDone := make(chan error, 1)
			var once sync.Once
			require.NoError(t, store.DB().Callback().Update().Before("gorm:begin_transaction").Register("test:boot_write", func(tx *gorm.DB) {
				fields, ok := tx.Statement.Dest.(map[string]interface{})
				if !ok || fields["status"] != db.StatusStarting {
					return
				}
				once.Do(func() {
					// A gate released just before the write must not pass by
					// winning a race against the scheduled start's first read.
					probe, stop := context.WithTimeout(ctx, 50*time.Millisecond)
					release, err := s.acquireNodeAdmission(probe, next)
					stop()
					if err == nil {
						release()
						t.Fatal("boot released admission before persisting its start")
					}
					require.ErrorIs(t, err, context.DeadlineExceeded)
					go func() {
						_, err := s.executeStartTask(waiter, next, nil)
						nextDone <- err
					}()
					select {
					case <-waiter.queued:
					case <-waitCtx.Done():
						t.Fatal("second start never reached admission")
					}
					cancelBoot()
					deadline, bounded := tx.Statement.Context.Deadline()
					assert.True(t, bounded && time.Until(deadline) <= 5*time.Second, "boot persistence must be bounded")
					assert.NoError(t, tx.Statement.Context.Err(), "boot cancellation reached persistence")
				})
			}))

			// Batch follow-up still observes cancellation, not the save context.
			err := s.StartServerForBoot(bootCtx, boot)
			require.ErrorIs(t, err, context.Canceled)
			select {
			case err := <-nextDone:
				var refusal *serverruntime.AdmissionError
				require.ErrorAs(t, err, &refusal)
				require.Equal(t, serverruntime.CapacityExceeded, refusal.Kind)
			case <-waitCtx.Done():
				t.Fatal("second start never settled")
			}
			got, err := store.GetServer(ctx, boot.ID)
			require.NoError(t, err)
			require.Equal(t, db.StatusStarting, got.Status)
			if status == db.StatusPaused {
				require.Nil(t, got.LastStarted)
				require.Equal(t, int32(1), unpauses.Load())
				require.Zero(t, starts.Load())
			} else {
				require.NotNil(t, got.LastStarted)
				require.Equal(t, int32(1), starts.Load())
			}
		})
	}
}

func TestStagedBootSettlesAcceptedReplacementOnCancellation(t *testing.T) {
	ctx := t.Context()
	store := setupTestStore(t)
	t.Cleanup(func() { _ = store.Close() })
	server := newLifecycleClaimServer(t, store, "staged-boot")
	config, err := store.GetServerConfig(ctx, server.ID)
	require.NoError(t, err)
	force := true
	config.CFForceReinstallModloader = &force
	require.NoError(t, store.SaveServerConfig(ctx, config))
	_, err = store.StageConfigChange(ctx, server.ID, map[string]any{"motd": "replacement"}, db.StagedApplyOnRestart, "")
	require.NoError(t, err)
	bootCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	client := &fakeLifecycleDocker{
		result:  &docker.RecreateContainerResult{NewContainerID: "replacement"},
		onStart: cancel,
	}
	handled, err := recreateForPendingStagedConfig(bootCtx, store, client, nil, server, true, true, nil, nil)
	require.True(t, handled)
	require.ErrorIs(t, err, context.Canceled, "publication follow-up must still use the caller context")
	require.Equal(t, []string{"replacement"}, client.starts)
	got, err := store.GetServer(ctx, server.ID)
	require.NoError(t, err)
	require.Equal(t, "replacement", got.ContainerID)
	require.Equal(t, db.StatusStarting, got.Status)
	require.NotNil(t, got.LastStarted)
	config, err = store.GetServerConfig(ctx, server.ID)
	require.NoError(t, err)
	require.Nil(t, config.CFForceReinstallModloader)
}
