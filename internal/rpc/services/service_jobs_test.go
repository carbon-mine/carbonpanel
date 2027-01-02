// SPDX-License-Identifier: MPL-2.0
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.

package services

import (
	"context"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	v1 "carbonmine.dev/panel/gen/go/carbonpanel/v1"
	"carbonmine.dev/panel/internal/auth"
	"carbonmine.dev/panel/internal/config"
	storage "carbonmine.dev/panel/internal/db"
	"carbonmine.dev/panel/internal/docker"
	"carbonmine.dev/panel/internal/module"
	"carbonmine.dev/panel/internal/nodestorage"
	"carbonmine.dev/panel/internal/platform/logger"
	"connectrpc.com/connect"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

// Pause the detached worker's first config/module read, not the authenticated
// RPC that hands it the lifecycle claim. Check the join while the worker is
// blocked and again after it can settle and release its claim.
func pauseJobRead(t *testing.T, store *storage.Store) func(func(), time.Duration) {
	t.Helper()
	var once sync.Once
	var jobCtx context.Context
	release := make(chan struct{})
	if err := store.DB().Callback().Query().Before("gorm:query").Register("test:pause_job", func(tx *gorm.DB) {
		ctx := tx.Statement.Context
		if auth.GetUserFromContext(ctx) != nil {
			return
		}
		switch tx.Statement.Dest.(type) {
		case *storage.Module, *storage.ServerConfig:
			once.Do(func() {
				jobCtx = ctx
				<-release
			})
		}
	}); err != nil {
		t.Fatal(err)
	}
	return func(wait func(), budget time.Duration) {
		t.Helper()
		joined := false
		go func() {
			wait()
			joined = true
		}()
		synctest.Wait()
		if joined {
			t.Error("WaitForJobs returned while the worker was blocked")
		}
		if jobCtx == nil {
			t.Error("worker did not reach the store")
		} else if deadline, ok := jobCtx.Deadline(); !ok || time.Until(deadline) != budget || jobCtx.Err() != nil {
			t.Errorf("worker deadline = %v, err = %v; want an independent %v budget", deadline, jobCtx.Err(), budget)
		}
		close(release)
		synctest.Wait()
		if !joined {
			t.Error("WaitForJobs did not return after worker cleanup")
		}
	}
}

func TestServerServiceWaitForJobs(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		svc := &ServerService{store: setupTestStore(t), log: logger.New()}
		server := &storage.Server{ID: uuid.NewString(), Name: "provisioning", NodeID: "default", Status: storage.StatusCreating}
		if err := svc.store.CreateServer(t.Context(), server); err != nil {
			t.Fatal(err)
		}
		transition, err := docker.TryBeginServerTransition(server.ID)
		if err != nil {
			t.Fatal(err)
		}
		check := pauseJobRead(t, svc.store)
		svc.startContainerCreation(server, &storage.ServerConfig{ServerID: server.ID}, true, transition, "")
		check(svc.WaitForJobs, 15*time.Minute)

		// With no Docker client the worker must settle its failure before join.
		stored, err := svc.store.GetServer(t.Context(), server.ID)
		if err != nil || stored.Status != storage.StatusError {
			t.Fatalf("server after join = %+v, %v; want settled error", stored, err)
		}
		transition, err = docker.TryBeginServerTransition(server.ID)
		if err != nil {
			t.Fatalf("transition still held after join: %v", err)
		}
		transition.Release()
	})
}

func TestModuleServiceWaitForJobs(t *testing.T) {
	for _, job := range []struct {
		name              string
		recreate, managed bool
	}{
		{name: "create"},
		{name: "recreate", recreate: true},
		{name: "managed BlueMap create", managed: true},
		{name: "managed BlueMap recreate", managed: true, recreate: true},
	} {
		t.Run(job.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				serverID := uuid.NewString()
				store, _ := blueMapFixtureStore(t, t.Context(), serverID, "default", "world")
				log := logger.New()
				svc := &ModuleService{
					store: store, log: log, moduleManager: module.NewManager(store, nil, nil, &config.Config{}, nil, log),
					storageResolver: nodestorage.NewResolver(nil), enforcer: fakeModuleAuthorizer{allowCreate: true},
				}
				ctx, cancel := context.WithCancel(ctxWithRole("operator"))
				defer cancel()
				check := pauseJobRead(t, store)
				budget := 15 * time.Minute
				var metadata map[string]string
				if job.managed {
					metadata = map[string]string{blueMapManagedSignalKey: "true", blueMapConsentSignalKey: "true"}
					budget = defaultBlueMapStartupTimeout
				}
				if job.recreate {
					mod := &storage.Module{ID: "existing", Name: "map", ServerID: serverID, TemplateID: blueMapTemplateID,
						NodeID: "default", Status: storage.ModuleStatusStopped, ContainerID: "existing-container", Memory: 512, Metadata: metadata}
					if err := store.CreateModule(ctx, mod); err != nil {
						t.Fatal(err)
					}
					if _, err := svc.UpdateModule(ctx, connect.NewRequest(&v1.UpdateModuleRequest{Id: mod.ID, Memory: int32Ptr(1024)})); err != nil {
						t.Fatal(err)
					}
				} else {
					req := &v1.CreateModuleRequest{Name: "map", ServerId: serverID, TemplateId: blueMapTemplateID,
						Ports: []*v1.ModulePort{{ContainerPort: 8100, HostPort: -1}}, Metadata: metadata}
					if _, err := svc.CreateModule(ctx, connect.NewRequest(req)); err != nil {
						t.Fatal(err)
					}
				}
				cancel()
				check(svc.WaitForJobs, budget)
				// Docker is unavailable. A create records failure, while a recreate
				// refused before mutation retains the existing container and edit.
				mods, err := store.ListServerModules(t.Context(), serverID)
				if err != nil || len(mods) != 1 {
					t.Fatalf("modules after join = %v, %v", mods, err)
				}
				if job.recreate {
					if mods[0].ContainerID != "existing-container" || mods[0].Memory != 1024 {
						t.Error("recreate lost the existing container or acknowledged edit")
					}
				} else if mods[0].Status != storage.ModuleStatusError {
					t.Errorf("module status after join = %v, want error", mods[0].Status)
				}
				fence, err := module.TryBeginServerModuleArchive(serverID)
				if err != nil {
					t.Fatalf("module reservation still held after join: %v", err)
				}
				fence.Release()
				if job.managed {
					if len(svc.blueMapStarting) != 0 {
						t.Error("managed install still registered after join")
					}
					transition, err := docker.TryBeginServerTransition(serverID)
					if err != nil {
						t.Fatalf("managed transition still held after join: %v", err)
					}
					transition.Release()
				}
			})
		})
	}
}
