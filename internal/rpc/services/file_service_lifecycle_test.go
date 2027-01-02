// SPDX-License-Identifier: MPL-2.0
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.

package services

import (
	"context"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"connectrpc.com/connect"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

func TestFileServiceStopEndsCleanupGoroutine(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		svc := NewFileService(nil, nil, nil, nil, nil)
		svc.Stop()
		for name, done := range map[string]chan struct{}{"extractions": svc.cleanupDone, "streams": svc.reaperDone} {
			select {
			case <-done:
			default:
				t.Errorf("Stop returned before %s cleanup finished", name)
			}
		}
	})
}

func TestFileServiceStopBeforeStartIsTerminal(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		svc := NewUnstartedFileService(nil, nil, nil, nil, nil)
		svc.Stop()
		svc.Start()
		require.Nil(t, svc.cleanupDone)
		require.Nil(t, svc.reaperDone)
		require.ErrorIs(t, svc.jobCtx.Err(), context.Canceled)
	})
}

func TestFileServiceStopIsIdempotent(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		svc := NewUnstartedFileService(nil, nil, nil, nil, nil)
		serverID := uuid.NewString() // isolate module gate channels to this bubble
		var calls sync.WaitGroup
		for range 8 {
			calls.Go(svc.Start)
			calls.Go(svc.Stop)
			calls.Go(func() {
				release, err := svc.beginServerDataWrite(serverID)
				if err == nil {
					release()
				} else if connect.CodeOf(err) != connect.CodeUnavailable {
					t.Errorf("unexpected write refusal: %v", err)
				}
			})
		}
		calls.Wait()
		require.ErrorIs(t, svc.jobCtx.Err(), context.Canceled)
		release, err := svc.beginServerDataWrite(serverID)
		if err == nil {
			release()
			t.Fatal("concurrent shutdown left write admission open")
		}
		require.Equal(t, connect.CodeUnavailable, connect.CodeOf(err))
		if svc.cleanupDone != nil {
			<-svc.cleanupDone
			<-svc.reaperDone
		}
	})
}

func TestFileServiceCleanupStillRemovesExpiredOps(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		svc := NewUnstartedFileService(nil, nil, nil, nil, nil)
		defer svc.Stop()
		svc.extractions.Store("old", &extractionOp{CompletedAt: time.Now().Add(-2 * time.Hour)})
		svc.extractions.Store("fresh", &extractionOp{CompletedAt: time.Now()})
		// Exercise the real ticker, not a copy of its eviction logic.
		time.Sleep(6 * time.Minute)
		_, ok := svc.extractions.Load("old")
		require.True(t, ok, "unstarted service ran cleanup")
		require.Nil(t, svc.reaperDone)

		svc.Start()
		cleanup, reaper := svc.cleanupDone, svc.reaperDone
		svc.Start()
		require.Equal(t, cleanup, svc.cleanupDone)
		require.Equal(t, reaper, svc.reaperDone)
		time.Sleep(6 * time.Minute)
		_, ok = svc.extractions.Load("old")
		require.False(t, ok, "expired extraction op was not evicted")
		_, ok = svc.extractions.Load("fresh")
		require.True(t, ok, "recent extraction op was evicted too early")
	})
}
