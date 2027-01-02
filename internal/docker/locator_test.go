// SPDX-License-Identifier: MPL-2.0
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.

package docker

import (
	"context"
	"errors"
	"testing"

	models "carbonmine.dev/panel/internal/db"
)

type locatorStore struct {
	nodes map[string]*models.Node
	err   error
	reads int
}

func (s *locatorStore) GetNode(_ context.Context, id string) (*models.Node, error) {
	s.reads++
	if s.err != nil {
		return nil, s.err
	}
	node, ok := s.nodes[id]
	if !ok {
		return nil, errors.New("not found")
	}
	return node, nil
}

func (s *locatorStore) ListNodes(context.Context) ([]*models.Node, error)   { return nil, nil }
func (s *locatorStore) RecordNodeCheck(context.Context, *models.Node) error { return nil }
func (s *locatorStore) RecordNodeTimeout(context.Context, *models.Node) error {
	return nil
}

type locatorExecutor struct{ calls int }

func (e *locatorExecutor) ExecCommand(context.Context, string, string) (string, error) {
	e.calls++
	return "", nil
}

func TestLocatorFor(t *testing.T) {
	ctx := context.Background()
	local := &Client{}
	remote := &Client{}
	store := &locatorStore{nodes: map[string]*models.Node{
		"local-id":  {ID: "local-id", IsLocal: true},
		"remote-id": {ID: "remote-id", Host: "tcp://10.0.0.5:2376"},
	}}
	pool := NewClientPool(store, local, nil)
	pool.RegisterClient("remote-id", remote)

	tests := []struct {
		name    string
		locator *Locator
		nodeID  string
		want    *Client
		wantErr error
	}{
		{name: "empty alias", locator: NewLocator(pool, local, store), nodeID: ""},
		{name: "local alias", locator: NewLocator(pool, local, store), nodeID: "local"},
		{name: "default alias", locator: NewLocator(pool, local, store), nodeID: "default"},
		{name: "stored local node", locator: NewLocator(pool, local, store), nodeID: "local-id"},
		{name: "registered remote node", locator: NewLocator(pool, local, store), nodeID: "remote-id", want: remote},
		{name: "missing remote node", locator: NewLocator(pool, local, store), nodeID: "missing", wantErr: ErrUnknownNode},
		{name: "remote without pool", locator: NewLocator(nil, local, store), nodeID: "remote-id", wantErr: ErrUnknownNode},
		{name: "local without client", locator: NewLocator(nil, nil, store), nodeID: "local", wantErr: ErrNoClient},
		{name: "typed nil store does not panic", locator: NewLocator(nil, local, (*locatorStore)(nil)), nodeID: "remote-id", wantErr: ErrUnknownNode},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := tt.locator.For(ctx, tt.nodeID)
			if tt.wantErr != nil {
				if !errors.Is(err, tt.wantErr) {
					t.Fatalf("error = %v, want %v", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("For(%q) error = %v", tt.nodeID, err)
			}
			if tt.want != nil && got != tt.want {
				t.Fatalf("For(%q) = %p, want %p", tt.nodeID, got, tt.want)
			}
			if tt.want == nil && got != local {
				t.Fatalf("For(%q) = %p, want local %p", tt.nodeID, got, local)
			}
		})
	}
}

func TestLocatorExecutorFor(t *testing.T) {
	ctx := context.Background()
	local := &locatorExecutor{}
	loc := NewExecutorLocator(nil, local, nil)
	got, err := loc.ExecutorFor(ctx, "default")
	if err != nil {
		t.Fatalf("ExecutorFor(default) error = %v", err)
	}
	if got != local {
		t.Fatalf("ExecutorFor(default) = %T, want local executor", got)
	}

	if _, err := loc.ExecutorFor(ctx, "remote"); !errors.Is(err, ErrUnknownNode) {
		t.Fatalf("ExecutorFor(remote) error = %v, want ErrUnknownNode", err)
	}
}

func TestLocatorClosedPoolRejectsFallback(t *testing.T) {
	store := &locatorStore{nodes: map[string]*models.Node{
		"local-id": {ID: "local-id", IsLocal: true},
	}}
	local := &Client{}
	pool := NewClientPool(store, local, nil)
	clients := NewLocator(pool, local, nil)
	executors := NewExecutorLocator(pool, &locatorExecutor{}, nil)
	if got, err := clients.For(t.Context(), "local-id"); err != nil || got != local {
		t.Fatalf("stored local node did not resolve to the pool default: %p, %v", got, err)
	}
	if err := pool.Close(); err != nil {
		t.Fatal(err)
	}

	reads := store.reads
	for _, id := range []string{"", "local", pool.GetDefaultNodeID(), "local-id", "missing"} {
		if got, err := clients.For(t.Context(), id); got != nil || !errors.Is(err, errClientPoolClosed) {
			t.Errorf("For(%q) after Close = %p, %v; want nil, errClientPoolClosed", id, got, err)
		}
		if got, err := executors.ExecutorFor(t.Context(), id); got != nil || !errors.Is(err, errClientPoolClosed) {
			t.Errorf("ExecutorFor(%q) after Close = %T, %v; want nil, errClientPoolClosed", id, got, err)
		}
	}
	if store.reads != reads {
		t.Errorf("got %d node lookups after Close, want none", store.reads-reads)
	}
}

func TestLocatorOpenPoolLookupFailure(t *testing.T) {
	lookupErr := errors.New("lookup failed")
	pool := NewClientPool(&locatorStore{err: lookupErr}, nil, nil)
	local, executor := &Client{}, &locatorExecutor{}
	clients := NewLocator(pool, local, nil)
	executors := NewExecutorLocator(pool, executor, nil)
	if got, err := clients.For(t.Context(), "local"); err != nil || got != local {
		t.Errorf("For(local) = %p, %v; want local fallback", got, err)
	}
	if got, err := executors.ExecutorFor(t.Context(), "local"); err != nil || got != executor {
		t.Errorf("ExecutorFor(local) = %T, %v; want local fallback", got, err)
	}
	if got, err := clients.For(t.Context(), "remote"); got != nil || !errors.Is(err, ErrUnknownNode) || !errors.Is(err, lookupErr) {
		t.Errorf("For(remote) = %p, %v; want nil, ErrUnknownNode wrapping lookup error", got, err)
	}
	if got, err := executors.ExecutorFor(t.Context(), "remote"); got != nil || !errors.Is(err, ErrUnknownNode) || !errors.Is(err, lookupErr) {
		t.Errorf("ExecutorFor(remote) = %T, %v; want nil, ErrUnknownNode wrapping lookup error", got, err)
	}
	if err := pool.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestLocatorIsLocal(t *testing.T) {
	ctx := context.Background()
	store := &locatorStore{nodes: map[string]*models.Node{
		"local-id":  {ID: "local-id", IsLocal: true},
		"remote-id": {ID: "remote-id", Host: "tcp://10.0.0.5:2376"},
	}}
	loc := NewLocator(nil, &Client{}, store)

	for _, nodeID := range []string{"", "local", "default", "local-id"} {
		got, err := loc.IsLocal(ctx, nodeID)
		if err != nil || !got {
			t.Fatalf("IsLocal(%q) = %v, %v; want true, nil", nodeID, got, err)
		}
	}
	got, err := loc.IsLocal(ctx, "remote-id")
	if err != nil || got {
		t.Fatalf("IsLocal(remote-id) = %v, %v; want false, nil", got, err)
	}
	if _, err := loc.IsLocal(ctx, "missing"); !errors.Is(err, ErrUnknownNode) {
		t.Fatalf("IsLocal(missing) error = %v, want ErrUnknownNode", err)
	}
}
