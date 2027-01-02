// SPDX-License-Identifier: MPL-2.0
package services

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	v1 "carbonmine.dev/panel/gen/go/carbonpanel/v1"
	"carbonmine.dev/panel/internal/auth"
	appconfig "carbonmine.dev/panel/internal/config"
	storage "carbonmine.dev/panel/internal/db"
	"carbonmine.dev/panel/internal/docker"
	"carbonmine.dev/panel/internal/platform/files"
	"carbonmine.dev/panel/internal/platform/logger"
	"carbonmine.dev/panel/internal/rbac"
	"connectrpc.com/connect"
	"github.com/stretchr/testify/require"
)

// TestBackupRestoreRestartPreservesRoutingClaim covers the restore path that
// restarts a container it stopped for the archive: it owns only the starting
// status it established, never the whole pre-restore row.
func TestBackupRestoreRestartPreservesRoutingClaim(t *testing.T) {
	base, _ := newDockerPrivilegeTestService(t)
	store := base.store
	log := logger.New()
	svc := NewBackupService(store, nil, nil, appconfig.S3Config{}, log)
	enforcer, err := rbac.NewEnforcer(store.DB())
	require.NoError(t, err)
	require.NoError(t, enforcer.SeedDefaultPolicies(false))
	svc.SetEnforcer(enforcer)

	ctx := auth.WithUser(context.Background(), &auth.AuthenticatedUser{ID: "u-admin", Username: "admin", Roles: []string{"admin"}})
	server := createRoutingClaimServer(t, store, "restore-restart-claim")
	require.NoError(t, store.UpdateServerFields(ctx, server.ID, map[string]interface{}{
		"status": storage.StatusRunning,
	}))

	var (
		mu        sync.Mutex
		running   = true
		claimed   *storage.Server
		claimErr  error
		claimOnce sync.Once
	)
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/_ping":
			w.Header().Set("Api-Version", "1.45")
			w.Header().Set("Ostype", "linux")
		case strings.HasSuffix(r.URL.Path, "/info"):
			_, _ = w.Write([]byte(`{"MemTotal":17179869184}`))
		case strings.HasSuffix(r.URL.Path, "/containers/json"):
			_, _ = w.Write([]byte(`[]`))
		case strings.HasSuffix(r.URL.Path, "/containers/original/stop"):
			mu.Lock()
			running = false
			mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
		case strings.HasSuffix(r.URL.Path, "/containers/original/start"):
			claimOnce.Do(func() {
				claimed, claimErr = store.ClaimServerRouting(r.Context(), server.ID, "later.example.com", "secondary", "old.example.com", "primary")
			})
			mu.Lock()
			running = true
			mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
		case strings.Contains(r.URL.Path, "/containers/") && strings.HasSuffix(r.URL.Path, "/json"):
			mu.Lock()
			state := "exited"
			if running {
				state = "running"
			}
			mu.Unlock()
			_, _ = w.Write([]byte(`{"Id":"original","Name":"/original","State":{"Running":` + boolText(state == "running") + `,"Status":"` + state + `"}}`))
		case r.Method == http.MethodPost || r.Method == http.MethodDelete:
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(api.Close)

	client, err := docker.NewClient("tcp://"+strings.TrimPrefix(api.URL, "http://"), log)
	require.NoError(t, err)
	t.Cleanup(func() { _ = client.Close() })
	svc.docker, svc.pool = client, nil
	ensureLocalTestNode(t, store, "test-node")

	backupDir := t.TempDir()
	srcDir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(srcDir, "server.properties"), []byte("motd=Carbon\n"), 0644))
	archive := filepath.Join(backupDir, "restore-claim.zip")
	_, err = files.CreateZipArchive([]string{"server.properties"}, srcDir, archive, true)
	require.NoError(t, err)
	sum, err := files.SHA256File(archive)
	require.NoError(t, err)
	rec := newBackupRecord("b-restore-claim", server.ID, archive)
	rec.SHA256 = sum
	require.NoError(t, store.CreateBackupRecord(ctx, rec))

	oldTimeout := restorePlayabilityTimeout
	restorePlayabilityTimeout = 100 * time.Millisecond
	t.Cleanup(func() { restorePlayabilityTimeout = oldTimeout })

	resp, err := svc.RestoreBackup(ctx, connect.NewRequest(&v1.RestoreBackupRequest{Id: rec.ID}))
	require.NoError(t, err)
	require.True(t, resp.Msg.Success)
	require.NoError(t, claimErr)
	require.NotNil(t, claimed)

	requireRoutingClaimSurvived(t, store, server.ID, storage.StatusStarting, "original")
}
