// SPDX-License-Identifier: MPL-2.0
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.

package module

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	storage "carbonmine.dev/panel/internal/db"
	"carbonmine.dev/panel/internal/docker"
	"carbonmine.dev/panel/internal/platform/logger"
)

func TestDeleteModule_DockerRemovalFailurePreservesDatabaseRow(t *testing.T) {
	dockerAPI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete && strings.Contains(r.URL.Path, "/containers/container-module") {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"message":"daemon unavailable"}`))
			return
		}
		http.NotFound(w, r)
	}))
	defer dockerAPI.Close()

	store := setupTestStore(t)
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Errorf("close store: %v", err)
		}
	})
	dockerClient, err := docker.NewClient(strings.Replace(dockerAPI.URL, "http://", "tcp://", 1), logger.New())
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	t.Cleanup(func() {
		if err := dockerClient.Close(); err != nil {
			t.Errorf("close Docker client: %v", err)
		}
	})
	manager := NewManager(store, dockerClient, nil, nil, nil, logger.New())
	module := &storage.Module{
		ID: "module-delete-failure", Name: "delete-failure", ServerID: "server-delete-failure",
		NodeID: "local", ContainerID: "container-module", Status: storage.ModuleStatusStopped,
	}
	if err := store.DB().Create(module).Error; err != nil {
		t.Fatalf("create module fixture: %v", err)
	}

	if err := manager.DeleteModule(context.Background(), module.ID); err == nil {
		t.Fatal("DeleteModule error = nil when Docker removal failed")
	}
	var persisted storage.Module
	if err := store.DB().First(&persisted, "id = ?", module.ID).Error; err != nil {
		t.Fatalf("module row was deleted despite Docker removal failure: %v", err)
	}
}

func TestDeleteModuleRemovesAReplacedContainerByModuleLabel(t *testing.T) {
	var mu sync.Mutex
	removed := ""
	dockerAPI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/containers/json"):
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`[{"Id":"live-replacement","Names":["/carbon-panel-module-module-delete-stale"],"State":"running","Labels":{"carbon-panel.module.id":"module-delete-stale"}}]`))
		case r.Method == http.MethodDelete && strings.Contains(r.URL.Path, "/containers/live-replacement"):
			mu.Lock()
			removed = "live-replacement"
			mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodDelete && strings.Contains(r.URL.Path, "/containers/stale-container"):
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"message":"no such container"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer dockerAPI.Close()

	store := setupTestStore(t)
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Errorf("close store: %v", err)
		}
	})
	dockerClient, err := docker.NewClient(strings.Replace(dockerAPI.URL, "http://", "tcp://", 1), logger.New())
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	t.Cleanup(func() {
		if err := dockerClient.Close(); err != nil {
			t.Errorf("close Docker client: %v", err)
		}
	})
	manager := NewManager(store, dockerClient, nil, nil, nil, logger.New())
	module := &storage.Module{
		ID: "module-delete-stale", Name: "delete-stale", ServerID: "server-delete-stale",
		NodeID: "local", ContainerID: "stale-container", Status: storage.ModuleStatusStopped,
	}
	if err := store.DB().Create(module).Error; err != nil {
		t.Fatalf("create module fixture: %v", err)
	}

	if err := manager.DeleteModule(context.Background(), module.ID); err != nil {
		t.Fatalf("DeleteModule: %v", err)
	}
	mu.Lock()
	got := removed
	mu.Unlock()
	if got != "live-replacement" {
		t.Fatalf("removed container = %q, want the live replacement", got)
	}
	if _, err := store.GetModule(context.Background(), module.ID); err == nil {
		t.Fatal("module row still exists after delete")
	}
}

func TestDeleteModuleRemovesEveryContainerOwnedByTheModule(t *testing.T) {
	type fixtureContainer struct {
		id             string
		moduleID       string
		installationID string
	}
	var mu sync.Mutex
	containers := []fixtureContainer{
		{id: "recorded-live", moduleID: "module-delete-multi", installationID: "installation-a"},
		{id: "second-live", moduleID: "module-delete-multi", installationID: "installation-a"},
		{id: "foreign-module-live", moduleID: "someone-elses-module", installationID: "installation-a"},
		{id: "foreign-installation-live", moduleID: "module-delete-multi", installationID: "installation-b"},
	}
	removed := map[string]bool{}
	dockerAPI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/containers/json"):
			filters := r.URL.Query().Get("filters")
			mu.Lock()
			list := make([]map[string]any, 0, len(containers))
			for _, c := range containers {
				if !strings.Contains(filters, "carbon-panel.module.id="+c.moduleID) {
					continue
				}
				if !strings.Contains(filters, "carbon-panel.installation="+c.installationID) {
					continue
				}
				list = append(list, map[string]any{
					"Id": c.id, "Names": []string{"/" + c.id}, "State": "exited",
					"Labels": map[string]string{
						"carbon-panel.module.id":    c.moduleID,
						"carbon-panel.installation": c.installationID,
					},
				})
			}
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(list)
		case r.Method == http.MethodDelete && strings.Contains(r.URL.Path, "/containers/"):
			id := containerIDFromPath(r.URL.Path)
			mu.Lock()
			removed[id] = true
			kept := containers[:0]
			for _, c := range containers {
				if c.id != id {
					kept = append(kept, c)
				}
			}
			containers = kept
			mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	}))
	defer dockerAPI.Close()

	store := setupTestStore(t)
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Errorf("close store: %v", err)
		}
	})
	dockerClient, err := docker.NewClient(
		strings.Replace(dockerAPI.URL, "http://", "tcp://", 1),
		logger.New(),
		docker.ClientConfig{InstallationID: "installation-a"},
	)
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	t.Cleanup(func() {
		if err := dockerClient.Close(); err != nil {
			t.Errorf("close Docker client: %v", err)
		}
	})
	manager := NewManager(store, dockerClient, nil, nil, nil, logger.New())
	module := &storage.Module{
		ID: "module-delete-multi", Name: "delete-multi", ServerID: "server-delete-multi",
		NodeID: "local", ContainerID: "recorded-live", Status: storage.ModuleStatusStopped,
	}
	if err := store.DB().Create(module).Error; err != nil {
		t.Fatalf("create module fixture: %v", err)
	}

	if err := manager.DeleteModule(context.Background(), module.ID); err != nil {
		t.Fatalf("DeleteModule: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	for _, id := range []string{"recorded-live", "second-live"} {
		if !removed[id] {
			t.Errorf("container %q owned by the module was not removed", id)
		}
	}
	for _, id := range []string{"foreign-module-live", "foreign-installation-live"} {
		if removed[id] {
			t.Errorf("DeleteModule removed foreign container %q", id)
		}
	}
}

func TestDeleteModuleForRecoveryRequiresConsistentAbsence(t *testing.T) {
	for _, status := range []int{http.StatusNotFound, http.StatusOK, http.StatusServiceUnavailable} {
		for _, moduleStatus := range []storage.ModuleStatus{storage.ModuleStatusRunning, storage.ModuleStatusStopping, storage.ModuleStatusStopped} {
			t.Run(http.StatusText(status)+"/"+string(moduleStatus), func(t *testing.T) {
				var mu sync.Mutex
				removed := false
				forced := false
				dockerAPI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					switch {
					case r.Method == http.MethodDelete:
						mu.Lock()
						removed = true
						forced = forced || r.URL.Query().Get("force") == "1"
						mu.Unlock()
					case strings.HasSuffix(r.URL.Path, "/containers/recovery-module/json"):
						w.WriteHeader(status)
						_, _ = w.Write([]byte(`{"Id":"recovery-module","State":{"Status":"running","Running":true}}`))
						return
					case strings.HasSuffix(r.URL.Path, "/containers/json"):
						_, _ = w.Write([]byte("[]"))
						return
					}
					w.WriteHeader(http.StatusNotFound)
					_, _ = w.Write([]byte(`{"message":"no such container"}`))
				}))
				defer dockerAPI.Close()

				store := setupTestStore(t)
				t.Cleanup(func() {
					if err := store.Close(); err != nil {
						t.Errorf("close store: %v", err)
					}
				})
				dockerClient, err := docker.NewClient(strings.Replace(dockerAPI.URL, "http://", "tcp://", 1), logger.New())
				if err != nil {
					t.Fatalf("NewClient: %v", err)
				}
				t.Cleanup(func() {
					if err := dockerClient.Close(); err != nil {
						t.Errorf("close Docker client: %v", err)
					}
				})
				manager := NewManager(store, dockerClient, nil, nil, nil, logger.New())
				module := &storage.Module{
					ID: "module-recovery-stop", Name: "recovery-stop", ServerID: "server-recovery-stop",
					NodeID: "local", ContainerID: "recovery-module", Status: moduleStatus,
				}
				if err := store.DB().Create(module).Error; err != nil {
					t.Fatalf("create module fixture: %v", err)
				}
				err = manager.DeleteModuleForRecovery(t.Context(), module.ID)
				mu.Lock()
				defer mu.Unlock()
				wantGone := status == http.StatusNotFound
				if (err == nil) != wantGone || removed != wantGone {
					t.Fatalf("inspect %d from %s: removed=%v, err=%v", status, moduleStatus, removed, err)
				}
				if forced {
					t.Fatalf("inspect %d from %s used forced removal during recovery", status, moduleStatus)
				}
			})
		}
	}
}

func TestDeleteModuleForRecoveryRepeatsUnconfirmedStopOnSecondPass(t *testing.T) {
	var mu sync.Mutex
	stops, removes := 0, 0
	dockerAPI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/containers/recovery-module/stop"):
			mu.Lock()
			stops++
			mu.Unlock()
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"message":"no such container"}`))
		case strings.HasSuffix(r.URL.Path, "/containers/recovery-module/json"):
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"Id":"recovery-module","State":{"Status":"running","Running":true}}`))
		case r.Method == http.MethodDelete && strings.Contains(r.URL.Path, "/containers/recovery-module"):
			mu.Lock()
			removes++
			mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
		case strings.HasSuffix(r.URL.Path, "/containers/json"):
			_, _ = w.Write([]byte("[]"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer dockerAPI.Close()

	store := setupTestStore(t)
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Errorf("close store: %v", err)
		}
	})
	dockerClient, err := docker.NewClient(strings.Replace(dockerAPI.URL, "http://", "tcp://", 1), logger.New())
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	t.Cleanup(func() {
		if err := dockerClient.Close(); err != nil {
			t.Errorf("close Docker client: %v", err)
		}
	})
	manager := NewManager(store, dockerClient, nil, nil, nil, logger.New())
	module := &storage.Module{
		ID: "module-recovery-stop", Name: "recovery-stop", ServerID: "server-recovery-stop",
		NodeID: "local", ContainerID: "recovery-module", Status: storage.ModuleStatusRunning,
	}
	if err := store.DB().Create(module).Error; err != nil {
		t.Fatalf("create module fixture: %v", err)
	}

	if err := manager.DeleteModuleForRecovery(t.Context(), module.ID); err == nil {
		t.Fatal("first DeleteModuleForRecovery error = nil, want unconfirmed stop")
	}
	persisted, err := store.GetModule(t.Context(), module.ID)
	if err != nil {
		t.Fatalf("get module after first pass: %v", err)
	}
	if persisted.Status != storage.ModuleStatusStopping {
		t.Fatalf("module status after first pass = %s, want stopping", persisted.Status)
	}
	if err := manager.DeleteModuleForRecovery(t.Context(), module.ID); err == nil {
		t.Fatal("second DeleteModuleForRecovery error = nil, want repeated unconfirmed stop")
	}
	mu.Lock()
	defer mu.Unlock()
	if stops != 2 {
		t.Fatalf("stop calls = %d, want 2", stops)
	}
	if removes != 0 {
		t.Fatalf("unconfirmed recovery stop removed the container %d time(s)", removes)
	}
}

func TestDeleteModuleForRecoveryConfirmsSweptOwnedContainerBeforeRemoval(t *testing.T) {
	var mu sync.Mutex
	removedReplacement := false
	dockerAPI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/containers/stale-container/stop"):
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"message":"no such container"}`))
		case strings.HasSuffix(r.URL.Path, "/containers/stale-container/json"):
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"message":"no such container"}`))
		case r.Method == http.MethodDelete && strings.Contains(r.URL.Path, "/containers/stale-container"):
			if r.URL.Query().Get("force") == "1" {
				t.Error("recorded recovery removal used force=1")
			}
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"message":"no such container"}`))
		case strings.HasSuffix(r.URL.Path, "/containers/json"):
			_, _ = w.Write([]byte(`[{"Id":"live-replacement","Names":["/carbon-panel-module-module-recovery-sweep"],"State":"running","Labels":{"carbon-panel.module.id":"module-recovery-sweep"}}]`))
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/containers/live-replacement/stop"):
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"message":"no such container"}`))
		case strings.HasSuffix(r.URL.Path, "/containers/live-replacement/json"):
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"Id":"live-replacement","State":{"Status":"running","Running":true}}`))
		case r.Method == http.MethodDelete && strings.Contains(r.URL.Path, "/containers/live-replacement"):
			mu.Lock()
			removedReplacement = true
			mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	}))
	defer dockerAPI.Close()

	store := setupTestStore(t)
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Errorf("close store: %v", err)
		}
	})
	dockerClient, err := docker.NewClient(strings.Replace(dockerAPI.URL, "http://", "tcp://", 1), logger.New())
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	t.Cleanup(func() {
		if err := dockerClient.Close(); err != nil {
			t.Errorf("close Docker client: %v", err)
		}
	})
	manager := NewManager(store, dockerClient, nil, nil, nil, logger.New())
	module := &storage.Module{
		ID: "module-recovery-sweep", Name: "recovery-sweep", ServerID: "server-recovery-sweep",
		NodeID: "local", ContainerID: "stale-container", Status: storage.ModuleStatusStopped,
	}
	if err := store.DB().Create(module).Error; err != nil {
		t.Fatalf("create module fixture: %v", err)
	}

	if err := manager.DeleteModuleForRecovery(t.Context(), module.ID); err == nil {
		t.Fatal("DeleteModuleForRecovery error = nil, want unconfirmed swept replacement stop")
	}
	mu.Lock()
	gotRemoved := removedReplacement
	mu.Unlock()
	if gotRemoved {
		t.Fatal("recovery removed the swept replacement without confirming it stopped")
	}
	if _, err := store.GetModule(t.Context(), module.ID); err != nil {
		t.Fatalf("module row was removed despite unconfirmed swept replacement: %v", err)
	}
}

func TestDeleteModuleForRecoveryCancellationDuringStopDoesNotKillOrRemove(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var mu sync.Mutex
	stops, kills, removes := 0, 0, 0
	dockerAPI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/containers/recovery-module/stop"):
			mu.Lock()
			stops++
			mu.Unlock()
			cancel()
			select {
			case <-r.Context().Done():
				return
			case <-time.After(10 * time.Millisecond):
			}
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/containers/recovery-module/kill"):
			mu.Lock()
			kills++
			mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodDelete && strings.Contains(r.URL.Path, "/containers/recovery-module"):
			mu.Lock()
			removes++
			mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
		case strings.HasSuffix(r.URL.Path, "/containers/json"):
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte("[]"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer dockerAPI.Close()

	store := setupTestStore(t)
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Errorf("close store: %v", err)
		}
	})
	dockerClient, err := docker.NewClient(strings.Replace(dockerAPI.URL, "http://", "tcp://", 1), logger.New())
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	t.Cleanup(func() {
		if err := dockerClient.Close(); err != nil {
			t.Errorf("close Docker client: %v", err)
		}
	})
	manager := NewManager(store, dockerClient, nil, nil, nil, logger.New())
	module := &storage.Module{
		ID: "module-recovery-stop", Name: "recovery-stop", ServerID: "server-recovery-stop",
		NodeID: "local", ContainerID: "recovery-module", Status: storage.ModuleStatusRunning,
	}
	if err := store.DB().Create(module).Error; err != nil {
		t.Fatalf("create module fixture: %v", err)
	}

	if err := manager.DeleteModuleForRecovery(ctx, module.ID); err == nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("DeleteModuleForRecovery error = %v, want context.Canceled", err)
	}
	mu.Lock()
	gotStops, gotKills, gotRemoves := stops, kills, removes
	mu.Unlock()
	if gotStops != 1 {
		t.Fatalf("stop calls = %d, want 1", gotStops)
	}
	if gotKills != 0 {
		t.Fatalf("startup cancellation sent /kill %d time(s)", gotKills)
	}
	if gotRemoves != 0 {
		t.Fatalf("cancelled recovery force-removed the module container %d time(s)", gotRemoves)
	}
	if _, err := store.GetModule(context.Background(), module.ID); err != nil {
		t.Fatalf("cancelled recovery removed module row: %v", err)
	}
}

func TestForgetModuleDoesNotRemoveTheContainer(t *testing.T) {
	removed := false
	dockerAPI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete && strings.Contains(r.URL.Path, "/containers/") {
			removed = true
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"message":"would purge volumes"}`))
			return
		}
		http.NotFound(w, r)
	}))
	defer dockerAPI.Close()

	store := setupTestStore(t)
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Errorf("close store: %v", err)
		}
	})
	dockerClient, err := docker.NewClient(strings.Replace(dockerAPI.URL, "http://", "tcp://", 1), logger.New())
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	t.Cleanup(func() {
		if err := dockerClient.Close(); err != nil {
			t.Errorf("close Docker client: %v", err)
		}
	})
	manager := NewManager(store, dockerClient, nil, nil, nil, logger.New())
	module := &storage.Module{
		ID: "module-forget", Name: "forget", ServerID: "server-forget",
		NodeID: "local", ContainerID: "container-sidecar", Status: storage.ModuleStatusRunning,
	}
	if err := store.DB().Create(module).Error; err != nil {
		t.Fatalf("create module fixture: %v", err)
	}

	if err := manager.ForgetModule(context.Background(), module.ID); err != nil {
		t.Fatalf("ForgetModule: %v", err)
	}
	if removed {
		t.Fatal("ForgetModule must not DELETE the sidecar container")
	}
	var persisted storage.Module
	if err := store.DB().First(&persisted, "id = ?", module.ID).Error; err == nil {
		t.Fatal("module row still exists after ForgetModule")
	}
}
