// SPDX-License-Identifier: MPL-2.0
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.

package docker

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"carbonmine.dev/panel/internal/db"
)

type drainingIdleStore struct {
	entered chan struct{}
	release chan struct{}
}

func (s *drainingIdleStore) ListServers(ctx context.Context) ([]*db.Server, error) {
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case s.entered <- struct{}{}:
	}
	<-ctx.Done()
	<-s.release
	return nil, ctx.Err()
}

func TestIdleRunnerStopJoinsActiveSweep(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := &drainingIdleStore{make(chan struct{}), make(chan struct{})}
		runner := newIdleRunner(store, newIdleTracker(), idleRunnerTestMode(), nil)
		for range 2 {
			runner.Start(t.Context(), time.Second)
			<-store.entered
			done := make(chan struct{})
			go func() { runner.Stop(); close(done) }()
			synctest.Wait()
			select {
			case <-done:
				t.Error("Stop returned while the store was still in use")
			default:
			}
			store.release <- struct{}{}
			<-done
			runner.Stop()
		}
	})
}
