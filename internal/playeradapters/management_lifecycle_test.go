// SPDX-License-Identifier: MPL-2.0
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.

package playeradapters

import (
	"context"
	"errors"
	"net"
	"sync/atomic"
	"testing"
	"testing/synctest"

	"github.com/gorilla/websocket"
)

type trackedManagementConn struct {
	net.Conn
	closed atomic.Bool
}

func (c *trackedManagementConn) Close() error {
	c.closed.Store(true)
	return c.Conn.Close()
}

func TestManagementAdapterOwnsOverlappingDialsAndFailedGeneration(t *testing.T) {
	fixture := newManagementFixture(t, fixtureManagementSecret, func(rpcRequest, *websocket.Conn, func(any) error) (any, *rpcErrorPayload) {
		return []managementPlayer{{Name: "Steve"}}, nil
	}, nil)
	m := newManagementAdapter(fixtureServerInfo(fixture.url))
	t.Cleanup(func() { _ = m.Close() })
	// Hold the first dial until a concurrent request has established its reader.
	firstDial := make(chan struct{})
	release := make(chan struct{})
	var dialing atomic.Bool
	var first, second *trackedManagementConn
	m.dialer.NetDialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		isFirst := !dialing.Swap(true)
		if isFirst {
			close(firstDial)
			select {
			case <-release:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		conn, err := (&net.Dialer{}).DialContext(ctx, network, addr)
		if err != nil {
			return nil, err
		}
		tracked := &trackedManagementConn{Conn: conn}
		t.Cleanup(func() { _ = tracked.Close() })
		if isFirst {
			first = tracked
		} else {
			second = tracked
		}
		return tracked, nil
	}
	result := make(chan error, 1)
	go func() {
		_, err := m.ensureConnected(t.Context())
		result <- err
	}()
	select {
	case <-firstDial:
	case err := <-result:
		t.Fatalf("first connection finished without dialing: %v", err)
	}
	gen, err := m.ensureConnected(t.Context())
	close(release)
	if firstErr := <-result; firstErr != nil || err != nil {
		t.Fatalf("overlapping dials: %v, %v", firstErr, err)
	}
	if !first.closed.Load() || second.closed.Load() {
		t.Fatal("late dial did not discard its socket and preserve the active reader")
	}
	if _, err := m.List(t.Context()); err != nil {
		t.Fatal(err)
	}
	m.failConnection(gen, errors.New("write failed"))
	if !second.closed.Load() {
		t.Fatal("failed generation stranded a reader on an open socket")
	}
}

func TestManagementAdapterCloseJoinsReaders(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := newManagementAdapter(fixtureServerInfo(""))
		release := make(chan struct{})
		m.readers.Go(func() { <-release })
		closed := make(chan error, 2)
		for range 2 {
			go func() { closed <- m.Close() }()
		}
		synctest.Wait()
		if len(closed) != 0 {
			t.Error("Close returned while a reader was still active")
		}
		if _, err := m.ensureConnected(t.Context()); err == nil || !m.lastDial.IsZero() {
			t.Error("shutdown allowed a new connection")
		}
		close(release)
		for range 2 {
			if err := <-closed; err != nil {
				t.Fatalf("Close: %v", err)
			}
		}
	})
}
