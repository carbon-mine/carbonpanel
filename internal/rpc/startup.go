// SPDX-License-Identifier: MPL-2.0
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.

package rpc

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"

	"carbonmine.dev/panel/internal/platform/logger"
)

// A scan failure blocks serving. Each service keeps responsibility for
// deciding which individual records need retry or operator review.
type recoverySteps struct {
	deletions func(context.Context) (int, error)
	restores  func(context.Context) (int, error)
	bindings  func(context.Context) error
}

func (r recoverySteps) run(ctx context.Context, log *logger.Logger) error {
	if r.deletions == nil || r.restores == nil || r.bindings == nil {
		return fmt.Errorf("incomplete recovery dependencies")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if n, err := r.deletions(ctx); err != nil {
		return fmt.Errorf("resume unfinished deletions: %w", err)
	} else if n > 0 {
		log.Warn("Resumed %d unfinished deletion(s)", n)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if n, err := r.restores(ctx); err != nil {
		return fmt.Errorf("reconcile interrupted restores: %w", err)
	} else if n > 0 {
		log.Warn("Reconciled %d interrupted backup restore(s); operator review is required", n)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := r.bindings(ctx); err != nil {
		return fmt.Errorf("recover world bindings: %w", err)
	}
	return ctx.Err()
}

type serverStartup struct {
	recovery recoverySteps
	ready    atomic.Bool
	mu       sync.Mutex
	stopped  bool
	cancel   context.CancelFunc
	done     chan struct{}
	err      error
}

// Start recovers once, before opening admission. Concurrent callers share
// the first result. After failure, close this instance and construct a new
// one; retrying a partial pass in place could repeat a committed effect.
func (s *Server) Start(ctx context.Context) error {
	st := &s.startup
	st.mu.Lock()
	if st.stopped {
		st.mu.Unlock()
		return context.Canceled
	}
	if done := st.done; done != nil {
		st.mu.Unlock()
		select {
		case <-done:
			return st.err
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	run, cancel := context.WithCancel(ctx)
	defer cancel()
	st.cancel = cancel
	st.done = make(chan struct{})
	st.mu.Unlock()

	err := s.pingDatabase(run)
	if err != nil {
		err = fmt.Errorf("RPC database readiness: %w", err)
	} else {
		err = st.recovery.run(run, s.log)
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	if err == nil {
		err = run.Err()
	}
	if err == nil {
		s.uploadManager.Start()
		s.downloadManager.Start()
		s.fileService.Start()
		s.playerService.Start()
		s.wsLoop.Go(s.wsHub.Run)
		st.ready.Store(true)
	}
	st.err = err
	close(st.done)
	return err
}

// stop fences new work, interrupts startup and waits for the owner before
// Shutdown can release any of the services used for recovery.
func (st *serverStartup) stop() {
	st.mu.Lock()
	st.stopped = true
	st.ready.Store(false)
	if st.cancel != nil {
		st.cancel()
	}
	done := st.done
	st.mu.Unlock()
	if done != nil {
		<-done
	}
}
