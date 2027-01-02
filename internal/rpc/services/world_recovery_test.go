// SPDX-License-Identifier: MPL-2.0

package services

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	storage "carbonmine.dev/panel/internal/db"
	"carbonmine.dev/panel/internal/nodestorage"
)

func seedRetainedWorld(t *testing.T, store *storage.Store, id, nodeID string) (held, live string) {
	t.Helper()
	root := t.TempDir()
	require.NoError(t, store.CreateServer(t.Context(), &storage.Server{
		ID: id, Name: id, NodeID: nodeID, DataPath: root, Status: storage.StatusStopped,
	}))
	held = filepath.Join(root, ".world-library", "old-test", "world", "level.dat")
	require.NoError(t, os.MkdirAll(filepath.Dir(held), 0o700))
	require.NoError(t, os.WriteFile(held, []byte(id), 0o600))
	return held, filepath.Join(root, "world", "level.dat")
}

func TestRecoverWorldBindingsReadFailure(t *testing.T) {
	for _, tc := range []struct {
		name, table string
		read        int
		cancel      bool
	}{
		{"inventory", "servers", 1, false},
		{"node", "nodes", 1, false},
		{"node recheck", "nodes", 2, false},
		{"journal", "server_operations", 1, false},
		{"inventory with cancellation", "servers", 1, true},
		{"node with cancellation", "nodes", 1, true},
		{"journal with cancellation", "server_operations", 1, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := newWorldRPCStore(t)
			held, live := seedRetainedWorld(t, store, "legacy", "local")
			svc := newWorldRPCService(t, store, t.TempDir(), &worldTestLifecycle{})
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			fault := errors.New("fixture read failure")
			reads := 0
			require.NoError(t, store.DB().Callback().Query().Before("gorm:query").Register("test:fail-recovery-read", func(tx *gorm.DB) {
				if tx.Statement.Table == tc.table {
					reads++
					if reads == tc.read {
						_ = tx.AddError(fault)
						if tc.cancel {
							cancel()
						}
					}
				}
			}))
			err := RecoverWorldBindings(ctx, store, svc.binder, svc.log)
			if tc.cancel {
				require.ErrorIs(t, err, context.Canceled)
			}
			require.ErrorIs(t, err, fault)
			if tc.table == "servers" {
				require.ErrorContains(t, err, "list servers for world recovery")
			} else {
				require.ErrorContains(t, err, "recover world for legacy")
			}
			require.Equal(t, tc.read, reads)
			require.Equal(t, "legacy", string(readFileBytes(t, held)))
			require.NoFileExists(t, live)
			require.NotContains(t, strings.Join(svc.log.GetRecentLogs(), "\n"), fault.Error())
			require.NoError(t, RecoverWorldBindings(t.Context(), store, svc.binder, nil))
			require.Equal(t, "legacy", string(readFileBytes(t, live)))
		})
	}
}

func TestRecoverWorldBindingsRequiresDependenciesAndLiveContext(t *testing.T) {
	store := newWorldRPCStore(t)
	svc := newWorldRPCService(t, store, t.TempDir(), &worldTestLifecycle{})
	require.Error(t, RecoverWorldBindings(t.Context(), store, nil, nil))
	require.Error(t, RecoverWorldBindings(t.Context(), nil, svc.binder, nil))
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	reads := failReadsOf(t, store, "servers", errors.New("unexpected inventory read"))
	require.ErrorIs(t, RecoverWorldBindings(ctx, store, svc.binder, nil), context.Canceled)
	require.Zero(t, reads.Load())
}

func TestRecoverWorldBindingsCancellationDuringRename(t *testing.T) {
	store := newWorldRPCStore(t)
	held, live := seedRetainedWorld(t, store, "legacy", "local")
	svc := newWorldRPCService(t, store, t.TempDir(), &worldTestLifecycle{})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	renames := 0
	svc.binder.SetAccessorDecorator(func(acc nodestorage.Accessor) nodestorage.Accessor {
		return &worldSwapObserver{Accessor: acc, rename: func(from, to string) error {
			require.Equal(t, ".world-library/old-test/world", from)
			require.Equal(t, "world", to)
			renames++
			cancel() // Already dispatched: the real rename must settle before return.
			return nil
		}}
	})
	require.ErrorIs(t, RecoverWorldBindings(ctx, store, svc.binder, nil), context.Canceled)
	require.NoFileExists(t, held)
	require.Equal(t, "legacy", string(readFileBytes(t, live)))
	require.NoError(t, RecoverWorldBindings(t.Context(), store, svc.binder, nil))
	require.Equal(t, 1, renames)
}

func TestRecoverWorldBindingsCancellationDuringFailedRename(t *testing.T) {
	store := newWorldRPCStore(t)
	held, live := seedRetainedWorld(t, store, "legacy", "local")
	svc := newWorldRPCService(t, store, t.TempDir(), &worldTestLifecycle{})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	fault := errors.New("fixture rename failure")
	svc.binder.SetAccessorDecorator(func(acc nodestorage.Accessor) nodestorage.Accessor {
		return &worldSwapObserver{Accessor: acc, rename: func(from, to string) error {
			require.Equal(t, ".world-library/old-test/world", from)
			require.Equal(t, "world", to)
			cancel()
			return fault
		}}
	})
	err := RecoverWorldBindings(ctx, store, svc.binder, nil)
	require.ErrorIs(t, err, context.Canceled)
	require.ErrorIs(t, err, fault)
	require.ErrorContains(t, err, "recover world for legacy")
	require.Equal(t, "legacy", string(readFileBytes(t, held)))
	require.NoFileExists(t, live)
}

func TestRecoverWorldBindingsPreservesUnresolvedAndRestoresOnce(t *testing.T) {
	ctx := t.Context()
	store := newWorldRPCStore(t)
	svc := newWorldRPCService(t, store, t.TempDir(), &worldTestLifecycle{})
	require.NoError(t, store.CreateNode(ctx, &storage.Node{ID: "registered", Name: "registered", IsLocal: true, EndpointGeneration: 7}))
	require.NoError(t, store.CreateNode(ctx, &storage.Node{ID: "default", Name: "default", IsLocal: true, EndpointGeneration: -1}))
	legacyHeld, legacyLive := seedRetainedWorld(t, store, "legacy", "local")
	registeredHeld, registeredLive := seedRetainedWorld(t, store, "registered", "registered")
	invalidHeld, invalidLive := seedRetainedWorld(t, store, "invalid", "default")
	missingHeld, missingLive := seedRetainedWorld(t, store, "missing", "absent-node")

	for range 2 {
		require.NoError(t, RecoverWorldBindings(ctx, store, svc.binder, svc.log))
		require.NoFileExists(t, legacyHeld)
		require.NoFileExists(t, registeredHeld)
		require.Equal(t, "legacy", string(readFileBytes(t, legacyLive)))
		require.Equal(t, "registered", string(readFileBytes(t, registeredLive)))
		require.NoFileExists(t, invalidLive)
		require.NoFileExists(t, missingLive)
		require.Equal(t, "invalid", string(readFileBytes(t, invalidHeld)))
		require.Equal(t, "missing", string(readFileBytes(t, missingHeld)))
	}
	logs := strings.Join(svc.log.GetRecentLogs(), "\n")
	require.Contains(t, logs, "invalid is unresolved")
	require.Contains(t, logs, "missing is unresolved")
	require.Equal(t, 2, strings.Count(logs, "restored 1 level families"))
	require.Equal(t, 2, strings.Count(logs, "restored 0 level families"))
}
