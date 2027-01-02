// SPDX-License-Identifier: MPL-2.0
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.

package services

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"strings"
	"testing"
	"time"

	v1 "carbonmine.dev/panel/gen/go/carbonpanel/v1"
	"carbonmine.dev/panel/internal/config"
	storage "carbonmine.dev/panel/internal/db"
	"carbonmine.dev/panel/internal/health"
	"carbonmine.dev/panel/internal/metrics"
	"carbonmine.dev/panel/internal/operation"
	"carbonmine.dev/panel/internal/platform/logger"
	"connectrpc.com/connect"
)

// TestAddOperationsToBundleRecordsAnUncertainOutcome is the regression for the
// property that matters: a mutation whose external effect was never recorded
// appears in the bundle as "unknown", not as a success or a failure, and the
// bundle names the safe next step.
func TestAddOperationsToBundleRecordsAnUncertainOutcome(t *testing.T) {
	ctx := context.Background()
	svc := newSupportOperationsService(t)

	server := &storage.Server{
		ID: "bundle-op-server", Name: "Bundle Op", NodeID: "test-node",
		Port: 25590, Memory: 1024, Status: storage.StatusStopped,
		DataPath: t.TempDir(),
	}
	if err := svc.store.CreateServer(ctx, server); err != nil {
		t.Fatalf("CreateServer: %v", err)
	}
	log := svc.log
	op, _, err := svc.store.BeginServerOperation(ctx, server.ID, server.NodeID, "container-1", "key-1", "start", operation.Digest("start", server))
	if err != nil {
		t.Fatalf("BeginServerOperation: %v", err)
	}
	if err := svc.store.AdvanceServerOperation(ctx, op.ID, storage.ServerOperationPrepared, storage.ServerOperationExecuting, ""); err != nil {
		t.Fatalf("AdvanceServerOperation: %v", err)
	}
	_ = log
	// Leave the row executing and stale: this is the "the effect may have
	// happened, and nothing is going to advance it" case. A row advanced a
	// moment ago is still in flight and reports "running" instead.
	if err := svc.store.DB().Model(&storage.ServerOperation{}).
		Where("id = ?", op.ID).
		Update("updated_at", time.Now().Add(-time.Hour).UTC()).Error; err != nil {
		t.Fatalf("backdate operation: %v", err)
	}

	var buf strings.Builder
	bw := newStringTarWriter(&buf)
	tw := tar.NewWriter(bw)

	if err := svc.addOperationsToBundle(ctx, tw); err != nil {
		t.Fatalf("addOperationsToBundle: %v", err)
	}
	if err := tw.Close(); err != nil {
		t.Fatalf("close tar: %v", err)
	}

	data := readTarEntry(t, strings.NewReader(buf.String()), "operations.json")
	var payload struct {
		Summary    map[string]int `json:"summary"`
		Operations []struct {
			ID         string `json:"id"`
			Kind       string `json:"kind"`
			Outcome    string `json:"outcome"`
			NextAction string `json:"nextAction"`
			Reason     string `json:"reason"`
		} `json:"operations"`
	}
	if err := json.Unmarshal(data, &payload); err != nil {
		t.Fatalf("operations.json is not valid JSON: %v\n%s", err, data)
	}

	var found bool
	for _, entry := range payload.Operations {
		if entry.ID != op.ID {
			continue
		}
		found = true
		if entry.Outcome != string(operation.OutcomeUnknown) {
			t.Errorf("outcome = %q, want unknown for an executing row", entry.Outcome)
		}
		if entry.NextAction != string(operation.ActionResolve) {
			t.Errorf("next action = %q, want resolve_operation", entry.NextAction)
		}
		if entry.Reason == "" {
			t.Error("reason is empty")
		}
	}
	if !found {
		t.Fatalf("operation %s missing from the bundle: %+v", op.ID, payload.Operations)
	}
	if payload.Summary[string(operation.OutcomeUnknown)] != 1 {
		t.Errorf("summary = %+v, want one unknown operation", payload.Summary)
	}
}

type stringTarWriter struct {
	buf *strings.Builder
}

func newStringTarWriter(buf *strings.Builder) io.Writer { return &stringTarWriter{buf: buf} }

func (w *stringTarWriter) Write(p []byte) (int, error) { return w.buf.Write(p) }

func readTarEntry(t *testing.T, r io.Reader, name string) []byte {
	t.Helper()
	tr := tar.NewReader(r)
	for {
		header, err := tr.Next()
		if err == io.EOF {
			t.Fatalf("%s not found in the bundle", name)
		}
		if err != nil {
			t.Fatalf("read tar: %v", err)
		}
		if header.Name != name {
			continue
		}
		body, err := io.ReadAll(tr)
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		return body
	}
}

// TestOperationBundleKeepsRedactedErrors proves the bundle path uses the same
// redaction as the projection.
func TestOperationBundleKeepsRedactedErrors(t *testing.T) {
	ctx := context.Background()
	svc := newSupportOperationsService(t)

	server := &storage.Server{
		ID: "bundle-redact-server", Name: "Bundle Redact", NodeID: "test-node",
		Port: 25591, Memory: 1024, Status: storage.StatusStopped,
		DataPath: t.TempDir(),
	}
	if err := svc.store.CreateServer(ctx, server); err != nil {
		t.Fatalf("CreateServer: %v", err)
	}
	op, _, err := svc.store.BeginServerOperation(ctx, server.ID, server.NodeID, "", "key-2", "backup", operation.Digest("backup", server))
	if err != nil {
		t.Fatalf("BeginServerOperation: %v", err)
	}
	if err := svc.store.AdvanceServerOperation(ctx, op.ID, storage.ServerOperationPrepared, storage.ServerOperationExecuting, ""); err != nil {
		t.Fatalf("advance: %v", err)
	}
	if err := svc.store.AdvanceServerOperation(ctx, op.ID, storage.ServerOperationExecuting, storage.ServerOperationFailed,
		"dial tcp://admin:secret@node.example:2376: connection refused"); err != nil {
		t.Fatalf("advance to failed: %v", err)
	}

	var buf strings.Builder
	tw := tar.NewWriter(newStringTarWriter(&buf))
	if err := svc.addOperationsToBundle(ctx, tw); err != nil {
		t.Fatalf("addOperationsToBundle: %v", err)
	}
	if err := tw.Close(); err != nil {
		t.Fatalf("close tar: %v", err)
	}

	data := readTarEntry(t, strings.NewReader(buf.String()), "operations.json")
	if strings.Contains(string(data), "secret") {
		t.Fatalf("bundle leaked a credential:\n%s", data)
	}
	if !strings.Contains(string(data), "node.example") {
		t.Errorf("bundle dropped the host, which is the evidence:\n%s", data)
	}
	var payload struct {
		Operations []struct {
			ID string `json:"id"`
		} `json:"operations"`
	}
	if err := json.Unmarshal(data, &payload); err != nil {
		t.Fatalf("invalid JSON: %v", err)
	}
	if len(payload.Operations) != 1 || payload.Operations[0].ID != op.ID {
		t.Fatalf("operations = %+v, want the failed row", payload.Operations)
	}
}

// newSupportOperationsService builds a SupportService over a fresh store.
func newSupportOperationsService(t *testing.T) *SupportService {
	t.Helper()
	store := setupTestStore(t)
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Errorf("close store: %v", err)
		}
	})
	cfg := &config.Config{Storage: config.StorageConfig{DataDir: t.TempDir(), TempDir: t.TempDir()}}
	return NewSupportService(store, nil, cfg, logger.New())
}

func TestAddObservationsToBundleMarksStaleWithoutPrivateData(t *testing.T) {
	ctx := context.Background()
	svc := newSupportOperationsService(t)

	lastGood := time.Now().Add(-6 * time.Hour).UTC().Truncate(time.Second)
	server := &storage.Server{
		ID: "obs-stale-server", Name: "Secret World", NodeID: "test-node",
		Port: 25592, Memory: 1024, Status: storage.StatusRunning,
		DataPath: t.TempDir(), UpdatedAt: lastGood,
	}
	if err := svc.store.CreateServer(ctx, server); err != nil {
		t.Fatalf("CreateServer: %v", err)
	}
	if err := svc.store.DB().Model(&storage.Server{}).
		Where("id = ?", server.ID).
		Update("updated_at", lastGood).Error; err != nil {
		t.Fatalf("backdate server: %v", err)
	}

	staleHB := time.Now().Add(-time.Hour).UTC()
	if err := svc.store.CreateNode(ctx, &storage.Node{
		ID: "obs-stale-node", Name: "secret-node-name",
		Host: "tcp://secret.example:2376", Enabled: true,
		LastHeartbeat: &staleHB, EndpointGeneration: 4,
	}); err != nil {
		t.Fatalf("CreateNode: %v", err)
	}

	collector := metrics.NewCollectorWithPool(nil, nil, nil, nil, nil, nil, nil)
	collector.SeedMetrics(metrics.ServerMetrics{
		ServerID:       server.ID,
		SLPAvailable:   true,
		MOTD:           "private motd with player data",
		PlayerSample:   []string{"Notch", "jeb_"},
		SLPLastUpdated: lastGood,
	})
	svc.SetMetricsCollector(collector)

	var buf strings.Builder
	tw := tar.NewWriter(newStringTarWriter(&buf))
	if err := svc.addObservationsToBundle(ctx, tw); err != nil {
		t.Fatalf("addObservationsToBundle: %v", err)
	}
	if err := tw.Close(); err != nil {
		t.Fatalf("close tar: %v", err)
	}

	data := readTarEntry(t, strings.NewReader(buf.String()), "observations.json")
	body := string(data)
	for _, leaked := range []string{"Secret World", "private motd", "Notch", "jeb_", "secret-node-name", "secret.example"} {
		if strings.Contains(body, leaked) {
			t.Errorf("observations.json leaked %q:\n%s", leaked, body)
		}
	}

	var payload struct {
		Summary map[string]int `json:"summary"`
		Servers []struct {
			ID               string `json:"id"`
			Kind             string `json:"kind"`
			StatusObservedAt string `json:"statusObservedAt"`
			LastGoodAt       string `json:"lastGoodAt"`
			Recovery         string `json:"recovery"`
			Detail           string `json:"detail"`
		} `json:"servers"`
		Nodes []struct {
			ID            string `json:"id"`
			Kind          string `json:"kind"`
			LastHeartbeat string `json:"lastHeartbeat"`
			Recovery      string `json:"recovery"`
		} `json:"nodes"`
	}
	if err := json.Unmarshal(data, &payload); err != nil {
		t.Fatalf("observations.json is not valid JSON: %v\n%s", err, data)
	}
	if payload.Summary[string(health.ReadingStale)] != 1 {
		t.Errorf("summary = %+v, want one stale server", payload.Summary)
	}
	if len(payload.Servers) != 1 || payload.Servers[0].ID != server.ID {
		t.Fatalf("servers = %+v, want the stale server", payload.Servers)
	}
	if payload.Servers[0].Kind != string(health.ReadingStale) {
		t.Errorf("server kind = %q, want stale", payload.Servers[0].Kind)
	}
	if payload.Servers[0].StatusObservedAt == "" {
		t.Error("status observation timestamp missing on a stale server reading")
	}
	if payload.Servers[0].LastGoodAt == "" {
		t.Error("last-good timestamp missing on a stale reading")
	}
	assertBundleRecovery(t, "server", payload.Servers[0].Kind, payload.Servers[0].Recovery)
	var foundNode bool
	for _, n := range payload.Nodes {
		if n.ID != "obs-stale-node" {
			continue
		}
		foundNode = true
		if n.Kind != "stale" {
			t.Errorf("node kind = %q, want stale", n.Kind)
		}
		if n.LastHeartbeat == "" {
			t.Error("stale node evidence missing last heartbeat timestamp")
		}
		assertBundleRecovery(t, "node", n.Kind, n.Recovery)
	}
	if !foundNode {
		t.Fatalf("stale node missing from observations: %+v", payload.Nodes)
	}
}

func assertBundleRecovery(t *testing.T, subject, kind, recovery string) {
	t.Helper()
	if recovery == "" {
		t.Fatalf("%s recovery missing for kind %s", subject, kind)
	}
	for _, leaked := range []string{"/", "\\", "://", "C:", "tcp://", "secret", "password", "token", "Bearer ", "Basic "} {
		if strings.Contains(recovery, leaked) {
			t.Fatalf("%s recovery leaked unsafe marker %q for kind %s: %q", subject, leaked, kind, recovery)
		}
	}
}

func assertBundleRecoveryIntent(t *testing.T, subject, kind, recovery string, wantAction bool) {
	t.Helper()
	if !wantAction {
		if recovery != "" && !strings.Contains(recovery, "No recovery action required") {
			t.Fatalf("%s kind %s must not suggest recovery, got %q", subject, kind, recovery)
		}
		return
	}
	if recovery == "" {
		t.Fatalf("%s kind %s is recoverable but has no guidance", subject, kind)
	}
	if strings.Contains(recovery, "No recovery action required") {
		t.Fatalf("%s kind %s is recoverable but guidance says no action: %q", subject, kind, recovery)
	}
}

func TestObservationsBundleFreshnessEvidenceAndSafeRecoveryAcceptance(t *testing.T) {
	ctx := context.Background()
	svc := newSupportOperationsService(t)

	now := time.Now().UTC().Truncate(time.Second)
	freshJoin := now.Add(-30 * time.Second)
	staleAt := now.Add(-30 * time.Minute)
	staleHB := now.Add(-30 * time.Minute)
	freshHB := now.Add(-30 * time.Second)

	servers := []*storage.Server{
		{ID: "srv-fresh", Name: "fresh-private", NodeID: "node-fresh", Port: 25601, Memory: 1024, Status: storage.StatusRunning, DataPath: t.TempDir(), UpdatedAt: now},
		{ID: "srv-stale", Name: "stale-private", NodeID: "node-stale", Port: 25602, Memory: 1024, Status: storage.StatusRunning, DataPath: t.TempDir(), UpdatedAt: staleAt},
		{ID: "srv-unobserved", Name: "unobserved-private", NodeID: "node-fresh", Port: 25603, Memory: 1024, Status: storage.StatusRunning, DataPath: t.TempDir(), UpdatedAt: now},
	}
	for _, srv := range servers {
		if err := svc.store.CreateServer(ctx, srv); err != nil {
			t.Fatalf("CreateServer(%s): %v", srv.ID, err)
		}
		if err := svc.store.DB().Model(&storage.Server{}).Where("id = ?", srv.ID).Update("updated_at", srv.UpdatedAt).Error; err != nil {
			t.Fatalf("backdate server %s: %v", srv.ID, err)
		}
	}
	if err := svc.store.CreateNode(ctx, &storage.Node{ID: "node-fresh", Name: "fresh-node-name", Host: "tcp://fresh.example:2376", Enabled: true, LastHeartbeat: &freshHB, EndpointGeneration: 2}); err != nil {
		t.Fatalf("CreateNode(fresh): %v", err)
	}
	if err := svc.store.CreateNode(ctx, &storage.Node{ID: "node-stale", Name: "stale-node-name", Host: "tcp://stale.example:2376", Enabled: true, LastHeartbeat: &staleHB, EndpointGeneration: 3}); err != nil {
		t.Fatalf("CreateNode(stale): %v", err)
	}
	if err := svc.store.CreateNode(ctx, &storage.Node{ID: "node-never", Name: "never-node-name", Host: "tcp://never.example:2376", Enabled: true}); err != nil {
		t.Fatalf("CreateNode(never): %v", err)
	}

	collector := metrics.NewCollectorWithPool(nil, nil, nil, nil, nil, nil, nil)
	collector.SeedMetrics(metrics.ServerMetrics{ServerID: "srv-fresh", SLPAvailable: true, SLPLastUpdated: freshJoin, MOTD: "private-motd", PlayerSample: []string{"secret-player"}})
	collector.SeedMetrics(metrics.ServerMetrics{ServerID: "srv-stale", SLPAvailable: true, SLPLastUpdated: staleAt.Add(-time.Hour), MOTD: "stale-motd", PlayerSample: []string{"stale-player"}})
	svc.SetMetricsCollector(collector)

	var buf strings.Builder
	tw := tar.NewWriter(newStringTarWriter(&buf))
	if err := svc.addObservationsToBundle(ctx, tw); err != nil {
		t.Fatalf("addObservationsToBundle: %v", err)
	}
	if err := tw.Close(); err != nil {
		t.Fatalf("close tar: %v", err)
	}

	data := readTarEntry(t, strings.NewReader(buf.String()), "observations.json")
	body := string(data)
	for _, leaked := range []string{"fresh-private", "stale-private", "unobserved-private", "private-motd", "stale-motd", "secret-player", "stale-player", "fresh-node-name", "stale-node-name", "never-node-name", "fresh.example", "stale.example", "never.example", "tcp://", "/home/", "C:\\"} {
		if strings.Contains(body, leaked) {
			t.Errorf("observations.json leaked %q:\n%s", leaked, body)
		}
	}

	var payload struct {
		Servers []struct {
			ID               string `json:"id"`
			Kind             string `json:"kind"`
			StatusObservedAt string `json:"statusObservedAt"`
			JoinObservedAt   string `json:"joinObservedAt"`
			LastGoodAt       string `json:"lastGoodAt"`
			Detail           string `json:"detail"`
			Recovery         string `json:"recovery"`
		} `json:"servers"`
		Nodes []struct {
			ID            string `json:"id"`
			Kind          string `json:"kind"`
			LastHeartbeat string `json:"lastHeartbeat"`
			Recovery      string `json:"recovery"`
		} `json:"nodes"`
	}
	if err := json.Unmarshal(data, &payload); err != nil {
		t.Fatalf("observations.json invalid: %v\n%s", err, data)
	}

	serverByID := map[string]struct {
		ID               string `json:"id"`
		Kind             string `json:"kind"`
		StatusObservedAt string `json:"statusObservedAt"`
		JoinObservedAt   string `json:"joinObservedAt"`
		LastGoodAt       string `json:"lastGoodAt"`
		Detail           string `json:"detail"`
		Recovery         string `json:"recovery"`
	}{}
	for _, s := range payload.Servers {
		serverByID[s.ID] = s
	}
	for _, want := range []struct {
		id, kind   string
		needJoin   bool
		needGood   bool
		wantAction bool
	}{
		{id: "srv-fresh", kind: string(health.ReadingPlayable), needJoin: true, needGood: true, wantAction: false},
		{id: "srv-stale", kind: string(health.ReadingStale), needGood: true, wantAction: true},
		{id: "srv-unobserved", kind: string(health.ReadingUnobserved), wantAction: true},
	} {
		got, ok := serverByID[want.id]
		if !ok {
			t.Fatalf("server %s missing from observations: %+v", want.id, payload.Servers)
		}
		if got.Kind != want.kind {
			t.Fatalf("server %s kind = %q, want %q", want.id, got.Kind, want.kind)
		}
		if got.StatusObservedAt == "" || got.Detail == "" {
			t.Fatalf("server %s missing freshness evidence: %+v", want.id, got)
		}
		if want.needJoin && got.JoinObservedAt == "" {
			t.Fatalf("server %s missing join observation timestamp: %+v", want.id, got)
		}
		if want.needGood && got.LastGoodAt == "" {
			t.Fatalf("server %s missing last-good evidence timestamp: %+v", want.id, got)
		}
		assertBundleRecovery(t, "server", got.Kind, got.Recovery)
		assertBundleRecoveryIntent(t, "server", got.Kind, got.Recovery, want.wantAction)
	}

	nodeByID := map[string]struct {
		ID            string `json:"id"`
		Kind          string `json:"kind"`
		LastHeartbeat string `json:"lastHeartbeat"`
		Recovery      string `json:"recovery"`
	}{}
	for _, n := range payload.Nodes {
		nodeByID[n.ID] = n
	}
	for _, want := range []struct {
		id, kind   string
		needHB     bool
		wantAction bool
	}{
		{id: "node-fresh", kind: "fresh", needHB: true, wantAction: false},
		{id: "node-stale", kind: "stale", needHB: true, wantAction: true},
		{id: "node-never", kind: "never", wantAction: true},
	} {
		got, ok := nodeByID[want.id]
		if !ok {
			t.Fatalf("node %s missing from observations: %+v", want.id, payload.Nodes)
		}
		if got.Kind != want.kind {
			t.Fatalf("node %s kind = %q, want %q", want.id, got.Kind, want.kind)
		}
		if want.needHB && got.LastHeartbeat == "" {
			t.Fatalf("node %s missing heartbeat freshness evidence: %+v", want.id, got)
		}
		if !want.needHB && got.LastHeartbeat != "" {
			t.Fatalf("node %s should not have heartbeat timestamp: %+v", want.id, got)
		}
		assertBundleRecovery(t, "node", got.Kind, got.Recovery)
		assertBundleRecoveryIntent(t, "node", got.Kind, got.Recovery, want.wantAction)
	}
}

func TestGenerateSupportBundleIncludesJournalAndObservations(t *testing.T) {
	ctx := context.Background()
	svc := newSupportOperationsService(t)

	server := &storage.Server{
		ID: "bundle-gen-server", Name: "Bundle Gen", NodeID: "test-node",
		Port: 25593, Memory: 1024, Status: storage.StatusStopped,
		DataPath: t.TempDir(),
	}
	if err := svc.store.CreateServer(ctx, server); err != nil {
		t.Fatalf("CreateServer: %v", err)
	}
	op, _, err := svc.store.BeginServerOperation(ctx, server.ID, server.NodeID, "", "key-gen", "start", operation.Digest("start", server))
	if err != nil {
		t.Fatalf("BeginServerOperation: %v", err)
	}
	if err := svc.store.AdvanceServerOperation(ctx, op.ID, storage.ServerOperationPrepared, storage.ServerOperationExecuting, ""); err != nil {
		t.Fatalf("advance: %v", err)
	}
	if err := svc.store.DB().Model(&storage.ServerOperation{}).
		Where("id = ?", op.ID).
		Update("updated_at", time.Now().Add(-time.Hour).UTC()).Error; err != nil {
		t.Fatalf("backdate operation: %v", err)
	}

	resp, err := svc.GenerateSupportBundle(ctx, connect.NewRequest(&v1.GenerateSupportBundleRequest{
		IncludeLogs:       false,
		IncludeConfigs:    false,
		IncludeSystemInfo: true,
	}))
	if err != nil {
		t.Fatalf("GenerateSupportBundle: %v", err)
	}
	dl, err := svc.DownloadSupportBundle(ctx, connect.NewRequest(&v1.DownloadSupportBundleRequest{
		BundleId: resp.Msg.BundleId,
	}))
	if err != nil {
		t.Fatalf("DownloadSupportBundle: %v", err)
	}

	gr, err := gzip.NewReader(bytes.NewReader(dl.Msg.Content))
	if err != nil {
		t.Fatalf("gzip: %v", err)
	}
	raw, err := io.ReadAll(gr)
	if closeErr := gr.Close(); closeErr != nil && err == nil {
		err = closeErr
	}
	if err != nil {
		t.Fatalf("read gzip: %v", err)
	}
	ops := readTarEntry(t, bytes.NewReader(raw), "operations.json")
	obs := readTarEntry(t, bytes.NewReader(raw), "observations.json")
	if !strings.Contains(string(ops), `"outcome": "unknown"`) {
		t.Errorf("generated bundle omitted the unknown operation:\n%s", ops)
	}
	if !strings.Contains(string(obs), server.ID) {
		t.Errorf("generated bundle omitted the server observation:\n%s", obs)
	}
}
