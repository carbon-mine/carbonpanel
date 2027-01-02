// SPDX-License-Identifier: MPL-2.0
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.

package services

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"carbonmine.dev/panel/internal/db"
	"carbonmine.dev/panel/internal/docker"
	"carbonmine.dev/panel/internal/module"
	"carbonmine.dev/panel/internal/platform/logger"
)

func TestResumeUnsettledDispositionCancellationDuringChildStopDoesNotKillOrRemove(t *testing.T) {
	svc, _ := newDockerPrivilegeTestService(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var mu sync.Mutex
	stops, kills, removes := 0, 0, 0
	dockerAPI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/containers/sidecar-recovery/stop"):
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
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/containers/sidecar-recovery/kill"):
			mu.Lock()
			kills++
			mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodDelete && strings.Contains(r.URL.Path, "/containers/sidecar-recovery"):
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
	t.Cleanup(dockerAPI.Close)
	cli, err := docker.NewClient("tcp://"+strings.TrimPrefix(dockerAPI.URL, "http://"), logger.New())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cli.Close() })
	if svc.docker != nil {
		_ = svc.docker.Close()
	}
	svc.docker = cli
	svc.pool = docker.NewClientPool(svc.store, cli, logger.New())
	svc.moduleManager = module.NewManager(svc.store, cli, nil, nil, nil, logger.New())

	dataPath := filepath.Join(t.TempDir(), "world")
	_ = writeServerMarker(t, dataPath)
	server := &db.Server{
		ID: "recovery-child-stop-cancel", Name: "Recovery Child Stop Cancel", NodeID: "test-node",
		MCVersion: "1.20.1", ModLoader: db.ModLoaderVanilla,
		Port: 25632, Memory: 2048, Status: db.StatusStopped, DataPath: dataPath,
	}
	if err := svc.store.CreateServer(context.Background(), server); err != nil {
		t.Fatal(err)
	}
	if err := svc.store.DB().Create(&db.Module{
		ID: "mod-recovery-stop", Name: "map", ServerID: server.ID, TemplateID: "tpl",
		NodeID: server.NodeID, ContainerID: "sidecar-recovery", Status: db.ModuleStatusRunning,
	}).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := svc.store.BeginServerDisposition(context.Background(), &db.ServerDisposition{
		ServerID: server.ID, Name: server.Name, NodeID: server.NodeID,
		DataPath: server.DataPath, Port: server.Port, Mode: db.DispositionDelete,
	}); err != nil {
		t.Fatal(err)
	}

	finished, err := svc.ResumeUnsettledDispositions(ctx)
	if !errors.Is(err, context.Canceled) || finished != 0 {
		t.Fatalf("resume after child cancellation = (%d, %v), want zero completions and context.Canceled", finished, err)
	}
	mu.Lock()
	gotStops, gotKills, gotRemoves := stops, kills, removes
	mu.Unlock()
	if gotStops != 1 {
		t.Fatalf("child stop calls = %d, want 1", gotStops)
	}
	if gotKills != 0 {
		t.Fatalf("startup cancellation sent child /kill %d time(s)", gotKills)
	}
	if gotRemoves != 0 {
		t.Fatalf("cancelled recovery force-removed the child container %d time(s)", gotRemoves)
	}
	requireDisposition(t, svc, server.ID, db.DispositionDelete, db.DispositionPending, dataPath)
	if _, err := svc.store.GetModule(context.Background(), "mod-recovery-stop"); err != nil {
		t.Fatalf("cancelled recovery removed module row: %v", err)
	}
}

func TestResumeUnsettledDispositionCancellationDuringStopDoesNotKillOrRemove(t *testing.T) {
	svc, _ := newDockerPrivilegeTestService(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var mu sync.Mutex
	stops, kills, removes := 0, 0, 0
	dockerAPI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/containers/recovery-cid/stop"):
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
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/containers/recovery-cid/kill"):
			mu.Lock()
			kills++
			mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodDelete && strings.Contains(r.URL.Path, "/containers/recovery-cid"):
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
	t.Cleanup(dockerAPI.Close)
	cli, err := docker.NewClient("tcp://"+strings.TrimPrefix(dockerAPI.URL, "http://"), logger.New())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cli.Close() })
	if svc.docker != nil {
		_ = svc.docker.Close()
	}
	svc.docker = cli
	svc.pool = docker.NewClientPool(svc.store, cli, logger.New())

	dataPath := filepath.Join(t.TempDir(), "world")
	_ = writeServerMarker(t, dataPath)
	server := &db.Server{
		ID: "recovery-stop-cancel", Name: "Recovery Stop Cancel", NodeID: "test-node",
		MCVersion: "1.20.1", ModLoader: db.ModLoaderVanilla,
		Port: 25631, Memory: 2048, Status: db.StatusRunning, DataPath: dataPath, ContainerID: "recovery-cid",
	}
	if err := svc.store.CreateServer(context.Background(), server); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.store.BeginServerDisposition(context.Background(), &db.ServerDisposition{
		ServerID: server.ID, Name: server.Name, NodeID: server.NodeID,
		ContainerID: server.ContainerID, DataPath: server.DataPath, Port: server.Port,
		Mode: db.DispositionKeepData,
	}); err != nil {
		t.Fatal(err)
	}

	finished, err := svc.ResumeUnsettledDispositions(ctx)
	if !errors.Is(err, context.Canceled) || finished != 0 {
		t.Fatalf("resume after cancellation = (%d, %v), want zero completions and context.Canceled", finished, err)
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
		t.Fatalf("cancelled recovery force-removed the container %d time(s)", gotRemoves)
	}
	requireDisposition(t, svc, server.ID, db.DispositionKeepData, db.DispositionPending, dataPath)
}
