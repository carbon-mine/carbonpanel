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
	"testing/synctest"
	"time"

	v1 "carbonmine.dev/panel/gen/go/carbonpanel/v1"
	storage "carbonmine.dev/panel/internal/db"
	"carbonmine.dev/panel/internal/docker"
	"carbonmine.dev/panel/internal/events"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func newSchedulerWithOrphan(t *testing.T) (*Scheduler, *storage.Store) {
	t.Helper()
	s, store := newTriggerTestScheduler(t)
	pool := docker.NewClientPool(store, nil, s.log)
	t.Cleanup(func() { _ = pool.Close() })
	s.SetClientPool(pool)
	require.NoError(t, store.CreateTaskExecution(t.Context(), &storage.TaskExecution{
		ID: "orphan", TaskID: "task", ServerID: "srv",
		Status: storage.ExecutionStatusRunning, StartedAt: time.Now(),
	}))
	return s, store
}

func TestSchedulerStartContextCancelsRecoveryBeforeDispatch(t *testing.T) {
	for _, phase := range []string{"before", "orphan", "after orphan", "publication"} {
		t.Run(phase, func(t *testing.T) {
			s, store := newSchedulerWithOrphan(t)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var orphanAttempted, scanned bool
			require.NoError(t, store.DB().Callback().Update().Before("*").Register("test:cancel-orphan", func(tx *gorm.DB) {
				if tx.Statement.Table == "task_executions" {
					orphanAttempted = true
					if phase == "orphan" {
						cancel()
					}
				}
			}))
			if phase == "after orphan" {
				require.NoError(t, store.DB().Callback().Update().After("*").Register("test:cancel-after-commit", func(tx *gorm.DB) {
					if tx.Statement.Table == "task_executions" {
						cancel()
					}
				}))
			}
			// Even a successful last query can race the startup interrupt.
			require.NoError(t, store.DB().Callback().Query().After("gorm:query").Register("test:cancel-publication", func(tx *gorm.DB) {
				if tx.Statement.Table == "server_operations" {
					scanned = true
					cancel()
					if tx.Statement.Context.Err() == nil {
						t.Error("publication recovery ignored startup cancellation")
					}
				}
			}))
			if phase == "before" {
				cancel()
			}
			err := s.StartContext(ctx)
			running := s.IsRunning()
			require.NoError(t, s.Stop())
			require.NoError(t, s.Stop())
			require.ErrorIs(t, err, context.Canceled)
			require.False(t, running)
			require.True(t, s.lastCheck.IsZero())
			require.Equal(t, phase != "before", orphanAttempted)
			require.Equal(t, phase == "publication", scanned)
			got, err := store.GetTaskExecution(t.Context(), "orphan")
			require.NoError(t, err)
			if phase == "after orphan" || phase == "publication" {
				require.Equal(t, storage.ExecutionStatusFailed, got.Status)
			} else {
				require.Equal(t, storage.ExecutionStatusRunning, got.Status)
			}
		})
	}
}

func TestSchedulerStartContextRequiresOrphanRecoveryButRetriesLockedPublications(t *testing.T) {
	ctx := t.Context()
	s, store := newSchedulerWithOrphan(t)
	op, _, err := store.BeginServerOperation(ctx, "srv", "", "original", "key", "apply-batch", "digest")
	require.NoError(t, err)
	require.NoError(t, store.DB().Exec(`CREATE TRIGGER refuse_orphans BEFORE UPDATE ON task_executions
		BEGIN SELECT RAISE(ABORT, 'task_executions update refused'); END`).Error)
	defer func() { _ = s.Stop() }()
	require.ErrorContains(t, s.StartContext(ctx), "task_executions update refused")
	require.NoError(t, ctx.Err())
	require.False(t, s.IsRunning())
	require.Zero(t, s.publicationRecoveryRetries)

	// After the table is available again, an unresolved publication still
	// holds its own journal lock and can be retried by the scheduler.
	require.NoError(t, store.DB().Exec("DROP TRIGGER refuse_orphans").Error)
	require.NoError(t, s.Start())
	require.NoError(t, s.Stop())
	got, err := store.GetTaskExecution(ctx, "orphan")
	require.NoError(t, err)
	require.Equal(t, storage.ExecutionStatusFailed, got.Status)
	require.Equal(t, publicationRecoveryMaxRetries, s.publicationRecoveryRetries)
	active, err := store.ListActiveServerOperations(ctx)
	require.NoError(t, err)
	require.Len(t, active, 1)
	require.Equal(t, op.ID, active[0].ID)
}

func TestSchedulerStartContextDoesNotOwnAdmittedWork(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, store := newTriggerTestScheduler(t)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		server := &storage.Server{ID: "srv", Name: "srv", Status: storage.StatusRunning, ContainerID: "container"}
		require.NoError(t, store.CreateServer(t.Context(), server))
		task := mkTask(server.ID, "due", storage.TaskTypeCommand)
		past := time.Now().Add(-time.Minute)
		task.NextRun, task.Config = &past, `{"command":"say hi"}`
		require.NoError(t, store.CreateScheduledTask(t.Context(), task))
		s.sender = &leavingSender{leave: cancel}
		require.NoError(t, s.StartContext(ctx))
		defer func() { _ = s.Stop() }()
		synctest.Wait()
		require.ErrorIs(t, ctx.Err(), context.Canceled)
		runs, err := store.ListTaskExecutions(t.Context(), task.ID, 10)
		require.NoError(t, err)
		require.Len(t, runs, 1)
		require.Equal(t, storage.ExecutionStatusCompleted, runs[0].Status)
		first := s.GetStatus().LastCheck
		time.Sleep(s.checkInterval)
		synctest.Wait()
		require.True(t, s.GetStatus().LastCheck.After(first), "loop stopped with startup context")
	})
}

func TestSchedulerBeginShutdownFencesDueStart(t *testing.T) {
	for _, phase := range []string{"normal", "selected", "claimed"} {
		t.Run(phase, func(t *testing.T) {
			ctx := t.Context()
			var starts atomic.Int32
			s, store := newLifecycleClaimScheduler(t, &lifecycleClaimAPI{onStart: func() { starts.Add(1) }})
			t.Cleanup(func() { _ = s.docker.Close() })
			server := newLifecycleClaimServer(t, store, "due-start")
			task := mkTask(server.ID, "start", storage.TaskTypeStart)
			past := time.Now().Add(-time.Minute)
			task.NextRun, task.RequireOnline = &past, false
			require.NoError(t, store.CreateScheduledTask(ctx, task))

			// Stop either as the tick reads the due row or after consuming
			// its slot, while the worker is recording the pending execution.
			switch phase {
			case "selected":
				leaveOn(t, store, "scheduled_tasks", s.BeginShutdown)
			case "claimed":
				require.NoError(t, store.DB().Callback().Create().After("gorm:create").Register("test:shutdown-after-claim", func(tx *gorm.DB) {
					if tx.Statement.Table == "task_executions" {
						s.BeginShutdown()
					}
				}))
			}
			s.checkAndRunDueTasks()
			s.wg.Wait()
			runs, err := store.ListTaskExecutions(ctx, task.ID, 10)
			require.NoError(t, err)
			require.False(t, s.IsTaskRunning(task.ID))
			if phase == "normal" {
				require.EqualValues(t, 1, starts.Load())
				require.Len(t, runs, 1)
				require.Equal(t, storage.ExecutionStatusCompleted, runs[0].Status)
				return
			}
			require.Zero(t, starts.Load())
			if phase == "selected" {
				require.Empty(t, runs)
				got, err := store.GetScheduledTask(ctx, task.ID)
				require.NoError(t, err)
				require.NotNil(t, got.NextRun)
				require.True(t, got.NextRun.Equal(past))
			} else {
				require.Len(t, runs, 1)
				require.Equal(t, storage.ExecutionStatusCancelled, runs[0].Status)
			}
		})
	}
}

func TestSchedulerStopJoinsEventWorkerAndFencesLaterEvents(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()
		s, store := newTriggerTestScheduler(t)
		server := &storage.Server{ID: "srv", Name: "srv", Status: storage.StatusRunning, ContainerID: "container"}
		require.NoError(t, store.CreateServer(ctx, server))
		event := events.Event{ServerID: server.ID, Type: v1.TriggeredEventType_TRIGGERED_EVENT_TYPE_SERVER_START}
		task := mkTask(server.ID, "event", storage.TaskTypeCommand)
		task.Schedule, task.EventTriggers = storage.ScheduleTypeEvent, []v1.TriggeredEventType{event.Type}
		task.Config = `{"command":"say hi"}`
		require.NoError(t, store.CreateScheduledTask(ctx, task))
		release := make(chan struct{})
		// Without delivered set, the sender reports any premature cancellation.
		sender := &leavingSender{leave: func() { <-release }}
		s.sender = sender
		require.NoError(t, s.Start())
		synctest.Wait()
		s.HandleServerEvent(ctx, event)
		synctest.Wait()
		require.Equal(t, 1, sender.sent)

		stopped := make(chan error, 2)
		for range 2 {
			go func() { stopped <- s.Stop() }()
		}
		synctest.Wait()
		if len(stopped) != 0 {
			t.Error("Stop returned before the admitted event worker finished")
		}
		close(release)
		for range 2 {
			require.NoError(t, <-stopped)
		}
		s.HandleServerEvent(ctx, event)
		s.wg.Wait()
		require.Equal(t, 1, sender.sent)
		runs, err := store.ListTaskExecutions(ctx, task.ID, 10)
		require.NoError(t, err)
		require.Len(t, runs, 1)
		require.Equal(t, storage.ExecutionStatusCompleted, runs[0].Status)
		require.Error(t, s.Start(), "a stopped scheduler must not reopen dispatch")
	})
}

func TestSchedulerStopJoinsEventLookupBeforeWorkerRegistration(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, store := newTriggerTestScheduler(t)
		ctx := t.Context()
		event := events.Event{ServerID: "srv", Type: v1.TriggeredEventType_TRIGGERED_EVENT_TYPE_SERVER_START}
		task := mkTask(event.ServerID, "event", storage.TaskTypeStart)
		task.Schedule, task.EventTriggers = storage.ScheduleTypeEvent, []v1.TriggeredEventType{event.Type}
		require.NoError(t, store.CreateServer(ctx, &storage.Server{ID: event.ServerID, Name: "srv", Status: storage.StatusStopped}))
		require.NoError(t, store.CreateScheduledTask(ctx, task))
		entered, release := make(chan struct{}), make(chan struct{})
		leaveOn(t, store, "scheduled_tasks", sync.OnceFunc(func() {
			close(entered)
			<-release
		}))
		go s.HandleServerEvent(ctx, event)
		<-entered
		stopped := make(chan error, 1)
		go func() { stopped <- s.Stop() }()
		synctest.Wait()
		if len(stopped) != 0 {
			t.Error("Stop returned while the event callback still used the store")
		}
		close(release)
		require.NoError(t, <-stopped)
		synctest.Wait()
		require.Zero(t, countExecutions(t, store, ctx, task.ID))
	})
}

func TestSchedulerShutdownInterruptsDispatchDelays(t *testing.T) {
	for _, delay := range []string{"retry", "chain"} {
		t.Run(delay, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx := t.Context()
				s, store := newTriggerTestScheduler(t)
				server := &storage.Server{ID: "srv", Name: "srv", Status: storage.StatusStopped}
				require.NoError(t, store.CreateServer(ctx, server))
				task := mkTask(server.ID, "parent", storage.TaskTypeStart)
				past := time.Now().Add(-time.Minute)
				task.NextRun = &past
				if delay == "retry" {
					// No container: the first attempt fails, then waits to retry.
					task.RequireOnline, task.RetryCount, task.RetryDelay = false, 1, 60
				} else {
					// The offline parent is skipped, then waits for its child.
					child := mkTask(server.ID, "child", storage.TaskTypeStart)
					child.ParentTaskID, child.TimeOffsetSecs = &task.ID, 60
					require.NoError(t, store.CreateScheduledTask(ctx, child))
				}
				require.NoError(t, store.CreateScheduledTask(ctx, task))
				require.NoError(t, s.Start())
				synctest.Wait()
				require.True(t, s.IsTaskRunning(task.ID))
				before := time.Now()
				s.BeginShutdown()
				require.NoError(t, s.Stop())
				require.Zero(t, time.Since(before), "shutdown waited out the dispatch delay")
				runs, err := store.ListServerTaskExecutions(ctx, server.ID, 10)
				require.NoError(t, err)
				require.Len(t, runs, 1)
				require.Zero(t, runs[0].RetryNum)
				require.False(t, s.IsTaskRunning(task.ID))
			})
		})
	}
}
