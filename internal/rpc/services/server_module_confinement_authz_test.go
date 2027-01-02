// SPDX-License-Identifier: MPL-2.0
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.

package services

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	v1 "carbonmine.dev/panel/gen/go/carbonpanel/v1"
	"carbonmine.dev/panel/internal/auth"
	"carbonmine.dev/panel/internal/config"
	storage "carbonmine.dev/panel/internal/db"
	"carbonmine.dev/panel/internal/docker"
	"carbonmine.dev/panel/internal/module"
	"carbonmine.dev/panel/internal/platform/logger"
	"carbonmine.dev/panel/internal/serverruntime"
	"carbonmine.dev/panel/internal/staging"
	"connectrpc.com/connect"
)

type stagedModuleConfinementFixture struct {
	svc            *ServerService
	store          *storage.Store
	server         *storage.Server
	mod            *storage.Module
	containerCalls *atomic.Int32
}

// newStagedModuleConfinementFixture stages a module spec change for the next
// restart and points the module manager at a Docker endpoint that counts every
// container call. A denied start/restart must not reach that endpoint.
func newStagedModuleConfinementFixture(t *testing.T, hostExtension bool) *stagedModuleConfinementFixture {
	t.Helper()
	ctx := context.Background()
	svc, _ := newDockerPrivilegeTestService(t)
	store := svc.store

	calls := &atomic.Int32{}
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/containers") {
			calls.Add(1)
		}
		http.Error(w, `{"message":"container work was not expected"}`, http.StatusInternalServerError)
	}))
	t.Cleanup(api.Close)
	_ = svc.docker.Close()
	client, err := docker.NewClient(strings.Replace(api.URL, "http://", "tcp://", 1), svc.log)
	if err != nil {
		t.Fatalf("docker client: %v", err)
	}
	t.Cleanup(func() { _ = client.Close() })
	svc.docker, svc.pool = client, nil
	ensureLocalTestNode(t, store, "test-node")

	server := &storage.Server{
		ID: "staged-module-server", Name: "Staged module", NodeID: "test-node",
		Status: storage.StatusStopped, DataPath: t.TempDir(),
	}
	if err := store.CreateServer(ctx, server); err != nil {
		t.Fatalf("CreateServer: %v", err)
	}
	if err := store.SaveServerConfig(ctx, store.CreateDefaultServerConfig(server.ID)); err != nil {
		t.Fatalf("SaveServerConfig: %v", err)
	}
	var metadata map[string]string
	if hostExtension {
		metadata = hostExtensionMetadata()
	}
	template := &storage.ModuleTemplate{
		ID: "staged-module-template", Name: "Staged template", DockerImage: "alpine:latest",
		Metadata: metadata,
	}
	if err := store.CreateModuleTemplate(ctx, template); err != nil {
		t.Fatalf("CreateModuleTemplate: %v", err)
	}
	mod := &storage.Module{
		ID: "staged-module", Name: "extension", ServerID: server.ID, TemplateID: template.ID,
		NodeID: server.NodeID, Status: storage.ModuleStatusStopped,
		ContainerID: "module-container", Memory: 256,
	}
	if err := store.CreateModule(ctx, mod); err != nil {
		t.Fatalf("CreateModule: %v", err)
	}
	if _, err := staging.StageModuleChange(ctx, store, server, mod.ID, "module extension", true,
		map[string]staging.ModuleField{"memory": {Base: 256, Value: 512}}, nil); err != nil {
		t.Fatalf("StageModuleChange: %v", err)
	}

	svc.moduleManager = module.NewManager(store, client, nil, svc.config, nil, svc.log)
	return &stagedModuleConfinementFixture{svc: svc, store: store, server: server, mod: mod, containerCalls: calls}
}

// NewServerService is the production constructor for the staged-recreate gate.
// A missing enforcer must leave the seam genuinely nil so the gate fails closed,
// and a supplied enforcer must be the object that decides.
func TestNewServerServiceWiresModuleAuthorizerFailClosed(t *testing.T) {
	ctx := context.Background()
	user := auth.WithUser(ctx, &auth.AuthenticatedUser{
		ID: "u-1", Username: "user", Roles: []string{"operator"},
	})

	t.Run("nil enforcer stays nil", func(t *testing.T) {
		store := setupTestStore(t)
		svc := NewServerService(store, nil, nil, &config.Config{}, nil, nil, nil, nil, nil, logger.New(), nil, nil, nil, serverruntime.NewAdmissionCoordinator())
		if svc.moduleAuthorizer != nil {
			t.Fatalf("nil enforcer was wired as %T", svc.moduleAuthorizer)
		}
		seedHostExtensionModule(t, ctx, store, "wiring-nil")
		err := svc.checkStagedModuleConfinement(user, "wiring-nil")
		if got := connect.CodeOf(err); got != connect.CodePermissionDenied {
			t.Fatalf("missing enforcer code = %v, want permission_denied (%v)", got, err)
		}
	})

	t.Run("real enforcer decides", func(t *testing.T) {
		svc, _ := newDockerPrivilegeTestService(t)
		if svc.moduleAuthorizer == nil {
			t.Fatal("NewServerService did not wire the supplied enforcer")
		}
		seedHostExtensionModule(t, ctx, svc.store, "wiring-real")
		if err := svc.checkStagedModuleConfinement(ctxWithRole("operator"), "wiring-real"); connect.CodeOf(err) != connect.CodePermissionDenied {
			t.Fatalf("operator code = %v, want permission_denied (%v)", connect.CodeOf(err), err)
		}
		if err := svc.checkStagedModuleConfinement(ctxWithRole("docker-admin"), "wiring-real"); err != nil {
			t.Fatalf("docker-admin was refused: %v", err)
		}
	})
}

func seedHostExtensionModule(t *testing.T, ctx context.Context, store *storage.Store, moduleID string) {
	t.Helper()
	if err := store.CreateModuleTemplate(ctx, &storage.ModuleTemplate{
		ID: moduleID + "-template", Name: "Host extension", DockerImage: "alpine:latest",
		Metadata: hostExtensionMetadata(),
	}); err != nil {
		t.Fatalf("CreateModuleTemplate: %v", err)
	}
	if err := store.CreateModule(ctx, &storage.Module{
		ID: moduleID, Name: "extension", ServerID: "staged-module-server",
		TemplateID: moduleID + "-template", NodeID: "test-node", Status: storage.ModuleStatusRunning,
	}); err != nil {
		t.Fatalf("CreateModule: %v", err)
	}
}

// The preflight is wired into both user-initiated entrypoints before the commit
// path runs. A staged recreate for a module that no longer exists is refused as
// not_found by the preflight; without it the commit path would fail later as an
// internal error, after writing live rows.
func TestServerStagedModulePreflightRunsBeforeCommit(t *testing.T) {
	for _, operation := range []string{"start", "restart"} {
		t.Run(operation, func(t *testing.T) {
			fixture := newStagedModuleConfinementFixture(t, true)
			fixture.svc.moduleAuthorizer = profileAuthorizer{allow: true}
			if err := fixture.store.DB().Delete(&storage.Module{}, "id = ?", fixture.mod.ID).Error; err != nil {
				t.Fatalf("delete module: %v", err)
			}
			var err error
			if operation == "start" {
				_, err = fixture.svc.StartServer(context.Background(), connect.NewRequest(&v1.StartServerRequest{Id: fixture.server.ID}))
			} else {
				_, err = fixture.svc.RestartServer(context.Background(), connect.NewRequest(&v1.RestartServerRequest{Id: fixture.server.ID}))
			}
			if got := connect.CodeOf(err); got != connect.CodeNotFound {
				t.Fatalf("%s code = %v, want the preflight's not_found (%v)", operation, got, err)
			}
			if got := fixture.containerCalls.Load(); got != 0 {
				t.Fatalf("preflight refusal performed %d container API calls", got)
			}
			rows, listErr := fixture.store.ListStagedContent(context.Background(), fixture.server.ID)
			if listErr != nil {
				t.Fatalf("ListStagedContent: %v", listErr)
			}
			if len(rows) != 1 {
				t.Fatalf("preflight refusal left %d staged rows, want the original 1", len(rows))
			}
		})
	}
}

// StartServer and RestartServer publish a staged module change through the
// same recreate callback. A host-extension module must re-authorize before the
// callback mutates any container, and denial must leave the stage row, the
// live module fields and the Docker daemon untouched.
func TestServerStagedModuleRecreateRequiresHostExtensionPermission(t *testing.T) {
	user := auth.WithUser(context.Background(), &auth.AuthenticatedUser{
		ID: "u-1", Username: "user", Roles: []string{"operator"},
	})

	cases := []struct {
		name          string
		ctx           context.Context
		enforcer      ModuleAuthorizer
		hostExtension bool
		grant         bool
	}{
		{"no identity", context.Background(), nil, true, false},
		{"no enforcer", user, nil, true, false},
		{"denied", user, profileAuthorizer{allow: false}, true, false},
		{"enforcer error", user, profileAuthorizer{allow: true, err: context.DeadlineExceeded}, true, false},
		{"granted", user, profileAuthorizer{allow: true}, true, true},
		{"non-host-extension control", context.Background(), nil, false, true},
	}

	for _, operation := range []string{"start", "restart"} {
		for _, tc := range cases {
			t.Run(operation+"/"+tc.name, func(t *testing.T) {
				fixture := newStagedModuleConfinementFixture(t, tc.hostExtension)
				fixture.svc.moduleAuthorizer = tc.enforcer

				var err error
				if operation == "start" {
					_, err = fixture.svc.StartServer(tc.ctx, connect.NewRequest(&v1.StartServerRequest{Id: fixture.server.ID}))
				} else {
					_, err = fixture.svc.RestartServer(tc.ctx, connect.NewRequest(&v1.RestartServerRequest{Id: fixture.server.ID}))
				}

				if tc.grant {
					if connect.CodeOf(err) == connect.CodePermissionDenied {
						t.Fatalf("granted %s was refused as permission_denied: %v", operation, err)
					}
					if fixture.containerCalls.Load() == 0 {
						t.Fatalf("granted %s never reached the module manager: %v", operation, err)
					}
					return
				}

				if got := connect.CodeOf(err); got != connect.CodePermissionDenied {
					t.Fatalf("%s code = %v, want permission_denied (%v)", operation, got, err)
				}
				if got := fixture.containerCalls.Load(); got != 0 {
					t.Fatalf("denied %s performed %d container API calls", operation, got)
				}
				persisted, getErr := fixture.store.GetModule(context.Background(), fixture.mod.ID)
				if getErr != nil {
					t.Fatalf("GetModule: %v", getErr)
				}
				if persisted.Memory != 256 || persisted.ContainerID != "module-container" {
					t.Fatalf("denied %s mutated the live module: memory=%d container=%q",
						operation, persisted.Memory, persisted.ContainerID)
				}
				rows, listErr := fixture.store.ListStagedContent(context.Background(), fixture.server.ID)
				if listErr != nil {
					t.Fatalf("ListStagedContent: %v", listErr)
				}
				if len(rows) != 1 {
					t.Fatalf("denied %s left %d staged rows, want the original 1", operation, len(rows))
				}
			})
		}
	}
}
