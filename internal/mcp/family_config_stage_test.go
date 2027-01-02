// SPDX-License-Identifier: MPL-2.0
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.

package mcp

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	v1 "carbonmine.dev/panel/gen/go/carbonpanel/v1"
	"carbonmine.dev/panel/gen/go/carbonpanel/v1/carbonpanelv1connect"
	"carbonmine.dev/panel/internal/config"
	storage "carbonmine.dev/panel/internal/db"
	"carbonmine.dev/panel/internal/platform/logger"
	"carbonmine.dev/panel/internal/rpc/services"
	"carbonmine.dev/panel/internal/serverruntime"
	"connectrpc.com/connect"
	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"
)

// These tests exercise the real ConfigService over a disposable Connect
// handler. They fill the gap between the RPC-level revision tests and the MCP
// tool handlers: the tools must read the current batch revision before they
// stage, or the store refuses every cross-surface add after revision 1.

func newMCPStageFixture(t *testing.T) (*services.ConfigService, *storage.Store, string, *httptest.Server) {
	t.Helper()
	ctx := context.Background()
	store := newTestStore(t)
	server := &storage.Server{ID: "srv-stage", Name: "srv-stage", Status: storage.StatusStopped}
	if err := store.CreateServer(ctx, server); err != nil {
		t.Fatalf("CreateServer: %v", err)
	}
	if err := store.DB().Create(&storage.ServerConfig{ID: server.ID, ServerID: server.ID}).Error; err != nil {
		t.Fatalf("create config: %v", err)
	}
	svc := services.NewConfigService(store, &config.Config{}, nil, nil, logger.New(), serverruntime.NewAdmissionCoordinator())
	path, handler := carbonpanelv1connect.NewConfigServiceHandler(svc)
	mux := http.NewServeMux()
	mux.Handle(path, handler)
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	return svc, store, server.ID, ts
}

func newMCPStageSession(t *testing.T, surface, baseURL string) *sdkmcp.ClientSession {
	t.Helper()
	ctx := context.Background()
	switch surface {
	case "family_server":
		clients, err := NewFamilyServerClients(nil, baseURL, "stage-test-token")
		if err != nil {
			t.Fatalf("NewFamilyServerClients: %v", err)
		}
		srv := sdkmcp.NewServer(&sdkmcp.Implementation{Name: "mcp-stage-server", Version: "v0"}, nil)
		RegisterFamilyServerTools(srv, clients)
		return connectStdioSession(t, srv, ctx)
	case "family_admin":
		clients, err := NewFamilyAdminClients(nil, baseURL, "stage-test-token")
		if err != nil {
			t.Fatalf("NewFamilyAdminClients: %v", err)
		}
		srv := sdkmcp.NewServer(&sdkmcp.Implementation{Name: "mcp-stage-admin", Version: "v0"}, nil)
		RegisterFamilyAdminTools(srv, clients)
		return connectStdioSession(t, srv, ctx)
	default:
		t.Fatalf("unknown surface %q", surface)
		return nil
	}
}

// seedRevisionOneBatch stages one timed config row. Setting the batch's apply
// instant is itself a window write, so an at_time batch is revision 1: exactly
// the state another surface leaves behind and the one the zero-revision MCP
// stage used to be refused on.
func seedRevisionOneBatch(t *testing.T, svc *services.ConfigService, store *storage.Store, serverID string) {
	t.Helper()
	ctx := context.Background()
	when := time.Now().UTC().Add(time.Hour).Truncate(time.Second)
	if _, err := svc.UpdateServerConfig(ctx, connect.NewRequest(&v1.UpdateServerConfigRequest{
		ServerId:              serverID,
		Updates:               map[string]string{"motd": "staged first"},
		Stage:                 true,
		Window:                v1.ConfigApplyWindow_CONFIG_APPLY_WINDOW_AT_TIME,
		ApplyAtUnix:           when.Unix(),
		ExpectedBatchId:       "",
		ExpectedBatchRevision: 0,
	})); err != nil {
		t.Fatalf("seed staged config: %v", err)
	}
	batch, err := store.OpenUpdateBatch(ctx, serverID)
	if err != nil {
		t.Fatalf("OpenUpdateBatch: %v", err)
	}
	if batch == nil || batch.Revision != 1 {
		t.Fatalf("seeded batch = %+v, want revision 1", batch)
	}
}

func openBatchIdentity(t *testing.T, store *storage.Store, serverID string) (string, int64) {
	t.Helper()
	batch, err := store.OpenUpdateBatch(context.Background(), serverID)
	if err != nil || batch == nil {
		t.Fatalf("OpenUpdateBatch: %v", err)
	}
	return batch.ID, batch.Revision
}

// assertTimedBatch keeps both regression tests on the same authoritative batch
// shape after the MCP call.
func assertTimedBatch(t *testing.T, got *v1.GetUpdateBatchResponse, wantItems int) {
	t.Helper()
	if !got.GetOpen() || got.GetRevision() != 1 {
		t.Fatalf("batch = open:%v revision:%d, want open revision 1", got.GetOpen(), got.GetRevision())
	}
	if got.GetWindow() != v1.ConfigApplyWindow_CONFIG_APPLY_WINDOW_AT_TIME || got.GetApplyAtUnix() == 0 {
		t.Fatalf("batch window = %v at %d, want a timed window", got.GetWindow(), got.GetApplyAtUnix())
	}
	if len(got.GetItems()) != wantItems {
		t.Fatalf("batch items = %d, want %d", len(got.GetItems()), wantItems)
	}
}

func TestMCPStageJoinsExistingRevisionOneBatch(t *testing.T) {
	for _, surface := range []string{"family_server", "family_admin"} {
		t.Run(surface, func(t *testing.T) {
			svc, store, serverID, ts := newMCPStageFixture(t)
			seedRevisionOneBatch(t, svc, store, serverID)
			session := newMCPStageSession(t, surface, ts.URL)

			out := callTool(t, session, "update_server_config", map[string]any{
				"server_id": serverID,
				"updates":   map[string]string{"difficulty": "hard"},
				"stage":     true,
				"confirm":   true,
			})
			assertSuccess(t, out, "update_server_config")

			got, err := svc.GetUpdateBatch(context.Background(), connect.NewRequest(&v1.GetUpdateBatchRequest{ServerId: serverID}))
			if err != nil {
				t.Fatalf("GetUpdateBatch after stage: %v", err)
			}
			assertTimedBatch(t, got.Msg, 2)
		})
	}
}

func TestMCPStageRefusesStaleReviewedRevision(t *testing.T) {
	for _, surface := range []string{"family_server", "family_admin"} {
		t.Run(surface, func(t *testing.T) {
			svc, store, serverID, ts := newMCPStageFixture(t)
			seedRevisionOneBatch(t, svc, store, serverID)
			batchID, _ := openBatchIdentity(t, store, serverID)
			session := newMCPStageSession(t, surface, ts.URL)

			out := callTool(t, session, "update_server_config", map[string]any{
				"server_id":               serverID,
				"updates":                 map[string]string{"difficulty": "hard"},
				"stage":                   true,
				"expected_batch_id":       batchID,
				"expected_batch_revision": 0,
				"confirm":                 true,
			})
			te := assertStructuredError(t, out, "update_server_config", ErrKindUpstream)
			if te.Code != connect.CodeFailedPrecondition.String() {
				t.Fatalf("stale stage code = %q, want %q (%s)", te.Code, connect.CodeFailedPrecondition.String(), te.Message)
			}
			if !strings.Contains(te.Message, "changed since it was reviewed") {
				t.Fatalf("stale stage message = %q, want an explicit batch conflict", te.Message)
			}

			got, err := svc.GetUpdateBatch(context.Background(), connect.NewRequest(&v1.GetUpdateBatchRequest{ServerId: serverID}))
			if err != nil {
				t.Fatalf("GetUpdateBatch after refusal: %v", err)
			}
			assertTimedBatch(t, got.Msg, 1)
		})
	}
}

func TestMCPExplicitRevisionWithoutBatchIdentityFailsClosed(t *testing.T) {
	for _, surface := range []string{"family_server", "family_admin"} {
		t.Run(surface, func(t *testing.T) {
			svc, store, serverID, ts := newMCPStageFixture(t)
			seedRevisionOneBatch(t, svc, store, serverID)
			session := newMCPStageSession(t, surface, ts.URL)

			out := callTool(t, session, "update_server_config", map[string]any{
				"server_id":               serverID,
				"updates":                 map[string]string{"difficulty": "hard"},
				"stage":                   true,
				"expected_batch_revision": 1,
				"confirm":                 true,
			})
			te := assertStructuredError(t, out, "update_server_config", ErrKindUpstream)
			if te.Code != connect.CodeInvalidArgument.String() {
				t.Fatalf("missing identity code = %q, want %q (%s)", te.Code, connect.CodeInvalidArgument.String(), te.Message)
			}

			got, err := svc.GetUpdateBatch(context.Background(), connect.NewRequest(&v1.GetUpdateBatchRequest{ServerId: serverID}))
			if err != nil {
				t.Fatalf("GetUpdateBatch after refusal: %v", err)
			}
			assertTimedBatch(t, got.Msg, 1)
		})
	}
}
