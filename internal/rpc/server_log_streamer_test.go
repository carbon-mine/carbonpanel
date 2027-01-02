// SPDX-License-Identifier: MPL-2.0
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.

package rpc

import (
	"context"
	"sync"
	"testing"
	"testing/synctest"

	"carbonmine.dev/panel/internal/platform/logger"
	"github.com/moby/moby/client"
)

type heldLogResolver struct {
	entered chan context.Context
	release chan struct{}
}

func (r heldLogResolver) ResolveLogClient(ctx context.Context, id string) (*client.Client, error) {
	if id != "game" {
		return nil, context.Canceled
	}
	r.entered <- ctx
	<-r.release
	return nil, ctx.Err()
}

func TestServerCloseJoinsLogFollowers(t *testing.T) {
	for _, state := range []string{"active", "removed"} {
		t.Run(state, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				resolver := heldLogResolver{make(chan context.Context, 1), make(chan struct{})}
				release := sync.OnceFunc(func() { close(resolver.release) })
				defer release()
				s := &Server{logStreamer: logger.NewLogStreamer(nil, nil, 10)}
				s.logStreamer.SetClientResolver(resolver)
				defer s.logStreamer.StopStreaming("game")
				if err := s.StartLogStreaming("game"); err != nil {
					t.Fatal(err)
				}
				ctx := <-resolver.entered
				s.Shutdown()
				if ctx.Err() != nil {
					t.Fatal("early RPC shutdown stopped the follower before HTTP drain")
				}
				if state == "removed" {
					// Per-container stop cancels and forgets the stream, but
					// its resolver can still be unwinding a pool acquisition.
					s.logStreamer.StopStreaming("game")
				}
				closed := make(chan struct{})
				go func() {
					s.Close()
					close(closed)
				}()
				synctest.Wait()
				if ctx.Err() != context.Canceled {
					t.Error("Close did not cancel the log resolver")
				}
				select {
				case <-closed:
					t.Error("Close returned while the resolver still held the pool")
				default:
				}
				if err := s.StartLogStreaming("game"); err == nil {
					t.Fatal("accepted a log follower while closing")
				}
				release()
				<-closed
				s.Close()
				if err := s.StartLogStreaming("late"); err == nil {
					s.logStreamer.StopStreaming("late")
					t.Fatal("accepted a log follower after Close")
				}
			})
		})
	}
}
