// SPDX-License-Identifier: MPL-2.0
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.

package services

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"carbonmine.dev/panel/internal/nodestorage"
)

type blockingReaperAccessor struct {
	nodestorage.Accessor
	entered chan struct{}
	release chan struct{}
}

func (a *blockingReaperAccessor) Close() error {
	close(a.entered)
	<-a.release
	return nil
}

func TestControllerStreamStopWaitsForReaperCleanup(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		svc := NewFileService(nil, nil, nil, nil, nil)
		defer svc.Stop()
		acc := &blockingReaperAccessor{entered: make(chan struct{}), release: make(chan struct{})}
		ctx, cancel := context.WithTimeout(svc.jobCtx, streamSessionTTL)
		defer cancel()
		state := svc.streamState()
		state.mu.Lock()
		state.sessions["expired"] = &controllerStreamSession{
			ctx: ctx, cancel: cancel, expires: time.Now().Add(streamSessionTTL), accessor: acc,
		}
		state.mu.Unlock()

		// Let the real ticker evict the session before the shutdown sweep.
		select {
		case <-acc.entered:
		case <-time.After(streamSessionTTL + 2*streamReapInterval):
			close(acc.release)
			t.Fatal("reaper did not close the expired accessor")
		}
		state.mu.Lock()
		remaining := len(state.sessions)
		state.mu.Unlock()
		if remaining != 0 {
			t.Error("expired session still registered during cleanup")
		}

		stopped := false
		go func() {
			svc.Stop()
			stopped = true
		}()
		synctest.Wait()
		if svc.jobCtx.Err() != context.Canceled {
			t.Error("Stop did not cancel service work before waiting for cleanup")
		}
		if stopped {
			t.Error("Stop returned while the reaper was closing the expired accessor")
		}
		close(acc.release)
		synctest.Wait()
		if !stopped {
			t.Error("Stop did not return after reaper cleanup")
		}
	})
}
