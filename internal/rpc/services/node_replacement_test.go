// SPDX-License-Identifier: MPL-2.0
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.

package services

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	v1 "carbonmine.dev/panel/gen/go/carbonpanel/v1"
	"carbonmine.dev/panel/internal/auth"
	"carbonmine.dev/panel/internal/db"
	"carbonmine.dev/panel/internal/docker"
	"carbonmine.dev/panel/internal/platform/logger"
	"connectrpc.com/connect"
)

func replacementFixture(t *testing.T) (context.Context, *NodeService, *connect.Request[v1.ReplaceNodeDaemonRequest]) {
	t.Helper()
	store := setupTestStore(t)
	ctx := auth.WithUser(context.Background(), &auth.AuthenticatedUser{ID: "operator", Username: "Alice"})
	now := time.Now()
	node := &db.Node{ID: "edge", Name: "Edge", Host: "tcp://192.0.2.1:2376", DaemonID: "old", LastHeartbeat: &now, Status: db.NodeStatusOnline}
	if err := store.CreateNode(ctx, node); err != nil {
		t.Fatal(err)
	}
	if err := store.DB().Model(node).Update("enabled", false).Error; err != nil {
		t.Fatal(err)
	}
	pool := docker.NewClientPool(store, nil, logger.New())
	t.Cleanup(func() { _ = pool.Close() })
	svc := NewNodeService(store, pool, logger.New())
	svc.inspectReplacement = func(context.Context, *db.Node) (string, error) { return "new", nil }
	return ctx, svc, connect.NewRequest(&v1.ReplaceNodeDaemonRequest{Id: node.ID})
}

func TestReplaceNodeDaemon(t *testing.T) {
	ctx, s, req := replacementFixture(t)
	if _, err := s.ReplaceNodeDaemon(context.Background(), req); connect.CodeOf(err) != connect.CodeUnauthenticated {
		t.Fatalf("anonymous: %v", err)
	}
	preview, err := s.ReplaceNodeDaemon(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	if preview.Msg.Preview.AcceptedId != "old" || preview.Msg.Preview.ObservedId != "new" || preview.Msg.Replaced {
		t.Fatal(preview.Msg)
	}
	req.Msg.Confirmation = preview.Msg.Preview
	s.inspectReplacement = func(context.Context, *db.Node) (string, error) { return "different", nil }
	if _, err := s.ReplaceNodeDaemon(ctx, req); connect.CodeOf(err) != connect.CodeAborted {
		t.Fatalf("stale: %v", err)
	}
	s.inspectReplacement = func(context.Context, *db.Node) (string, error) { return "new", nil }
	if err := s.store.DB().Exec("CREATE TRIGGER reject_audit BEFORE INSERT ON activity_logs BEGIN SELECT RAISE(ABORT, 'audit unavailable'); END").Error; err != nil {
		t.Fatal(err)
	}
	if _, err := s.ReplaceNodeDaemon(ctx, req); connect.CodeOf(err) != connect.CodeInternal {
		t.Fatalf("audit refusal: %v", err)
	}
	current, err := s.store.GetNode(ctx, "edge")
	if err != nil || current.DaemonID != "old" || current.EndpointGeneration != 1 {
		t.Fatalf("failed audit committed: %v %v", current, err)
	}
	if err := s.store.DB().Exec("DROP TRIGGER reject_audit").Error; err != nil {
		t.Fatal(err)
	}
	result, err := s.ReplaceNodeDaemon(ctx, req)
	if err != nil || !result.Msg.Replaced {
		t.Fatalf("replace: %v %v", result, err)
	}
	current, err = s.store.GetNode(ctx, "edge")
	if err != nil || current.DaemonID != "new" || current.EndpointGeneration != 2 || current.Enabled || current.LastHeartbeat != nil || current.Status != db.NodeStatusOffline {
		t.Fatalf("wrong binding: %v %v", current, err)
	}
	if _, err := s.ReplaceNodeDaemon(ctx, req); err == nil {
		t.Fatal("confirmation replayed")
	}
	var entries []db.ActivityLog
	if err := s.store.DB().Find(&entries).Error; err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].ActorID != "operator" || entries[0].SubjectID != "edge" || entries[0].Event != "node.daemon_replaced" || !strings.Contains(entries[0].Properties, "old") || !strings.Contains(entries[0].Properties, "new") {
		t.Fatal(entries)
	}
}

func TestReplaceNodeDaemonGuards(t *testing.T) {
	for _, tc := range []struct {
		name    string
		changes map[string]any
	}{
		{"enabled", map[string]any{"enabled": true}},
		{"managed", map[string]any{"transport": db.NodeTransportManagedAgent}},
		{"local", map[string]any{"is_local": true}},
		{"unbound", map[string]any{"daemon_id": ""}},
		{"insecure", map[string]any{"tls_skip_verify": true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, s, req := replacementFixture(t)
			if err := s.store.DB().Model(&db.Node{}).Where("id = ?", "edge").Updates(tc.changes).Error; err != nil {
				t.Fatal(err)
			}
			s.inspectReplacement = func(context.Context, *db.Node) (string, error) { t.Fatal("unsafe probe"); return "", nil }
			if _, err := s.ReplaceNodeDaemon(ctx, req); connect.CodeOf(err) != connect.CodeFailedPrecondition {
				t.Fatal(err)
			}
		})
	}
}

func TestReplaceNodeDaemonRechecksUnderLock(t *testing.T) {
	for _, tc := range []struct {
		name string
		race func(*db.Store) error
	}{
		{"endpoint", func(s *db.Store) error {
			return s.DB().Model(&db.Node{}).Where("id = ?", "edge").Update("endpoint_generation", 2).Error
		}},
		{"claimed", func(s *db.Store) error {
			return s.CreateNode(context.Background(), &db.Node{ID: "other", Name: "Other", Host: "tcp://192.0.2.2:2376", DaemonID: "new"})
		}},
		{"lease", func(s *db.Store) error {
			return s.DB().Create(&db.BackendPortLease{NodeID: "edge", Port: 25565, ServerID: "server"}).Error
		}},
		{"retained", func(s *db.Store) error {
			return s.DB().Create(&db.ServerDisposition{ID: "kept", NodeID: "edge", Mode: db.DispositionKeepData, Phase: db.DispositionSettled}).Error
		}},
		{"operator release", func(s *db.Store) error {
			return s.DB().Create(&db.ServerDisposition{ID: "operator-release", NodeID: "edge", Mode: db.DispositionOperatorReleased, Phase: db.DispositionSettled}).Error
		}},
		{"incoming migration", func(s *db.Store) error {
			id := "server"
			return s.DB().Create(&db.ServerOperation{ID: "op", Kind: "migrate", NodeID: "other", ServerID: id, ActiveServer: &id, PayloadHash: migrationPayloadDigest("edge", false)}).Error
		}},
		{"operation", func(s *db.Store) error {
			id := "server"
			return s.DB().Create(&db.ServerOperation{ID: "op", NodeID: "edge", ServerID: id, ActiveServer: &id}).Error
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, s, req := replacementFixture(t)
			first, err := s.ReplaceNodeDaemon(ctx, req)
			if err != nil {
				t.Fatal(err)
			}
			req.Msg.Confirmation = first.Msg.Preview
			s.inspectReplacement = func(context.Context, *db.Node) (string, error) {
				if err := tc.race(s.store); err != nil {
					t.Fatal(err)
				}
				return "new", nil
			}
			if _, err = s.ReplaceNodeDaemon(ctx, req); !errors.Is(err, db.ErrUnsafeReplacement) && connect.CodeOf(err) != connect.CodeAborted {
				t.Fatalf("race: %v", err)
			}
			current, err := s.store.GetNode(ctx, "edge")
			if err != nil || current.DaemonID != "old" {
				t.Fatal(current, err)
			}
		})
	}
}
