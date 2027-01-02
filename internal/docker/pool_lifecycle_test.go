// SPDX-License-Identifier: MPL-2.0
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.

package docker

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	models "carbonmine.dev/panel/internal/db"
)

// The check reads the node once, then reads it again to acquire a cold client.
// Hold that second lookup even after cancellation until the test lets it exit.
type healthLookupStore struct {
	*mockNodeStore
	reads   atomic.Int32
	entered chan context.Context
	release chan struct{}
}

func (s *healthLookupStore) GetNode(ctx context.Context, id string) (*models.Node, error) {
	if s.reads.Add(1)%2 == 1 {
		return s.mockNodeStore.GetNode(ctx, id)
	}
	s.entered <- ctx
	<-s.release
	if ctx.Err() == nil {
		return nil, models.ErrNodeNotFound
	}
	return nil, ctx.Err()
}

func TestClientPoolHealthCheckerJoinsBeforeRestartAndClose(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := &healthLookupStore{
			mockNodeStore: newMockNodeStore(&models.Node{ID: "remote", Enabled: true}),
			entered:       make(chan context.Context),
			release:       make(chan struct{}),
		}
		local := &Client{}
		pool := NewClientPool(store, local, nil)
		pool.StopHealthChecker()
		const interval = 4 * time.Second
		for _, closing := range []bool{false, true} {
			pool.StartHealthChecker(interval)
			pool.StartHealthChecker(interval)
			var lookup context.Context
			select {
			case lookup = <-store.entered:
			case <-time.After(2 * interval):
				t.Fatalf("no client acquisition (after restart: %v)", closing)
			}
			if deadline, ok := lookup.Deadline(); !ok || time.Until(deadline) != interval/2 {
				t.Errorf("lookup deadline = %v, want half the interval from now", deadline)
			}

			stopped := make(chan error, 2)
			stop := func() {
				pool.StopHealthChecker()
				stopped <- nil
			}
			if closing {
				go func() { stopped <- pool.Close() }()
			} else {
				go stop()
			}
			synctest.Wait()
			go stop()
			synctest.Wait()
			if lookup.Err() != context.Canceled {
				t.Errorf("shutdown did not cancel acquisition: %v", lookup.Err())
			}
			if len(stopped) != 0 {
				t.Error("shutdown returned while the node store was still in use")
			}
			if !pool.mu.TryLock() {
				t.Error("pool lock held while waiting for the health checker")
			} else {
				if pool.clients["default"] != local {
					t.Error("client removed before the node check exited")
				}
				pool.mu.Unlock()
			}
			store.release <- struct{}{}
			for range 2 {
				if err := <-stopped; err != nil {
					t.Fatal(err)
				}
			}
			pool.StopHealthChecker()
		}
		if len(pool.clients) != 0 || pool.GetDefaultClient() != nil {
			t.Fatal("closed pool retained clients")
		}
		pool.StartHealthChecker(interval)
		select {
		case <-store.entered:
			close(store.release)
			pool.StopHealthChecker()
			t.Fatal("checker restarted after Close")
		case <-time.After(2 * interval):
		}
	})
}

func TestClientPoolCloseOwnsEachClientOnce(t *testing.T) {
	local, remote := &Client{}, &Client{}
	store := newMockNodeStore(&models.Node{ID: "local-alias", IsLocal: true})
	pool := NewClientPool(store, local, nil)
	if got, err := pool.GetClientStrict("local-alias"); err != nil || got != local {
		t.Fatalf("local alias did not resolve to default: %v", err)
	}
	pool.RegisterClient("remote", remote)
	pool.RegisterClient("other", remote)

	// The SDK's Close is idempotent, so count calls at the pool boundary.
	calls := make(map[*Client]int)
	failure := errors.New("first close failed")
	closeClient := func(cli *Client) error {
		calls[cli]++
		if len(calls) == 1 {
			return failure
		}
		return nil
	}
	if err := pool.closeWith(closeClient); !errors.Is(err, failure) {
		t.Fatalf("first close error lost: %v", err)
	}
	if err := pool.closeWith(closeClient); err != nil {
		t.Fatal(err)
	}
	if len(calls) != 2 || calls[local] != 1 || calls[remote] != 1 {
		t.Fatalf("close calls: %v", calls)
	}
}

func TestClientPoolColdCheckCancelsNetworkSetup(t *testing.T) {
	for _, key := range []string{"DOCKER_HOST", "DOCKER_API_VERSION", "DOCKER_TLS_VERIFY", "DOCKER_CERT_PATH"} {
		t.Setenv(key, "")
	}
	var identified atomic.Bool
	var setups atomic.Int32
	entered := make(chan struct{})
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/_ping":
			w.Header().Set("Api-Version", "1.45")
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/info"):
			identified.Store(true)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ID":"daemon"}`))
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/networks"):
			if !identified.Load() {
				t.Error("network setup started before the check read the daemon identity")
			}
			if setups.Add(1) == 1 {
				close(entered)
			}
			<-r.Context().Done()
		default:
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer api.Close()
	store := newMockNodeStore(&models.Node{ID: "remote", Enabled: true, Host: fakeDockerHost(t, api)})
	pool := NewClientPool(store, nil, nil)
	defer func() { _ = pool.Close() }()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan struct{})
	go func() {
		pool.checkAllNodes(ctx)
		close(done)
	}()
	select {
	case <-entered:
	case <-done:
		t.Fatal("cold check ended before network setup")
	case <-time.After(2 * time.Second):
		t.Fatal("cold check never reached network setup")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("network setup ignored check cancellation")
	}
	if got := setups.Load(); got != 1 {
		t.Fatalf("cold check started %d network setups, want one", got)
	}
}
