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

	"connectrpc.com/connect"

	v1 "carbonmine.dev/panel/gen/go/carbonpanel/v1"
	"carbonmine.dev/panel/gen/go/carbonpanel/v1/carbonpanelv1connect"
	"carbonmine.dev/panel/internal/config"
	storage "carbonmine.dev/panel/internal/db"
	"carbonmine.dev/panel/internal/platform/logger"
	"carbonmine.dev/panel/internal/rpc/services"
	"carbonmine.dev/panel/internal/serverruntime"
)

// TestMCPUpdateServerConfigIsScheduleOnlyWhileActive covers both MCP surfaces
// over a real Connect handler: an immediate tool call is refused while the
// instance is active, and the staged call remains the available path without
// writing the live config.
func TestMCPUpdateServerConfigIsScheduleOnlyWhileActive(t *testing.T) {
	for _, surface := range []string{"family_server", "family_admin"} {
		t.Run(surface, func(t *testing.T) {
			ctx := context.Background()
			store := newTestStore(t)
			const serverID = "srv-mcp-active"
			live := "live"
			if err := store.CreateServer(ctx, &storage.Server{
				ID: serverID, Name: serverID, NodeID: "local", Port: 28110,
				Memory: 1024, ContainerID: "cont-mcp-active", Status: storage.StatusRunning,
			}); err != nil {
				t.Fatalf("CreateServer: %v", err)
			}
			cfg, err := store.GetServerConfig(ctx, serverID)
			if err != nil {
				t.Fatalf("GetServerConfig: %v", err)
			}
			cfg.MOTD = &live
			if err := store.SaveServerConfig(ctx, cfg); err != nil {
				t.Fatalf("SaveServerConfig: %v", err)
			}
			if cfg, err = store.GetServerConfig(ctx, serverID); err != nil || cfg.MOTD == nil {
				t.Fatalf("seed MOTD: cfg=%+v err=%v", cfg, err)
			}

			svc := services.NewConfigService(store, &config.Config{}, nil, nil, logger.New(), serverruntime.NewAdmissionCoordinator())
			path, handler := carbonpanelv1connect.NewConfigServiceHandler(svc)
			mux := http.NewServeMux()
			mux.Handle(path, handler)
			ts := httptest.NewServer(mux)
			t.Cleanup(ts.Close)
			session := newMCPStageSession(t, surface, ts.URL)

			out := callTool(t, session, "update_server_config", map[string]any{
				"server_id": serverID,
				"updates":   map[string]string{"motd": "applied-now"},
				"confirm":   true,
			})
			te := assertStructuredError(t, out, "update_server_config", ErrKindUpstream)
			if te.Code != connect.CodeFailedPrecondition.String() {
				t.Fatalf("immediate apply code = %q, want %q (%s)", te.Code, connect.CodeFailedPrecondition.String(), te.Message)
			}
			if !strings.Contains(te.Message, "Schedule these changes instead") {
				t.Fatalf("immediate refusal = %q, want the schedule-only reason", te.Message)
			}

			stored, err := store.GetServerConfig(ctx, serverID)
			if err != nil || stored.MOTD == nil || *stored.MOTD != "live" {
				t.Fatalf("live config changed after refusal: cfg=%+v err=%v", stored, err)
			}

			out = callTool(t, session, "update_server_config", map[string]any{
				"server_id": serverID,
				"updates":   map[string]string{"motd": "scheduled"},
				"stage":     true,
				"confirm":   true,
			})
			assertSuccess(t, out, "update_server_config")

			stored, err = store.GetServerConfig(ctx, serverID)
			if err != nil || stored.MOTD == nil || *stored.MOTD != "live" {
				t.Fatalf("staging wrote the live config: cfg=%+v err=%v", stored, err)
			}
			batch, err := svc.GetUpdateBatch(ctx, connect.NewRequest(&v1.GetUpdateBatchRequest{ServerId: serverID}))
			if err != nil {
				t.Fatalf("GetUpdateBatch: %v", err)
			}
			if !batch.Msg.GetOpen() || len(batch.Msg.GetItems()) != 1 {
				t.Fatalf("staged batch = %+v, want one open item", batch.Msg)
			}
		})
	}
}
