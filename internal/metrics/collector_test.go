// SPDX-License-Identifier: MPL-2.0
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.

package metrics

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	v1 "carbonmine.dev/panel/gen/go/carbonpanel/v1"
	"carbonmine.dev/panel/internal/command"
	"carbonmine.dev/panel/internal/config"
	"carbonmine.dev/panel/internal/db"
	"carbonmine.dev/panel/internal/docker"
	"carbonmine.dev/panel/internal/events"
	"carbonmine.dev/panel/internal/platform/logger"
)

func TestDefaultConfig(t *testing.T) {
	c := DefaultConfig()
	if c.StatsInterval != 5*time.Second || c.RCONInterval != 10*time.Second ||
		c.DiskInterval != 60*time.Second || c.SLPInterval != 15*time.Second ||
		c.SLPTimeout != 5*time.Second || !c.SLPEnabled {
		t.Fatalf("config=%+v", c)
	}
}

func TestNewCollectorWiring(t *testing.T) {
	// All-nil construction must not panic; defaults apply.
	c := NewCollectorWithPool(nil, nil, nil, nil, nil, nil, nil)
	if c == nil || c.metrics == nil || c.lifecycle == nil {
		t.Fatal("collector maps must be initialized")
	}
	if got := c.collectorConfig; got != DefaultConfig() {
		t.Fatalf("config=%+v", got)
	}
	if cli, err := c.resolveDocker("any"); cli != nil || err == nil {
		t.Fatalf("no docker source: cli=%v err=%v, want nil error", cli, err)
	}

	custom := CollectorConfig{StatsInterval: time.Second}
	c2 := NewCollectorWithPool(nil, nil, nil, nil, nil, nil, nil, custom)
	if c2.collectorConfig.StatsInterval != time.Second {
		t.Fatalf("custom config not honored: %+v", c2.collectorConfig)
	}

	c3 := NewCollector(nil, nil, nil, nil, nil, nil)
	if c3 == nil {
		t.Fatal("NewCollector must delegate")
	}
}

func TestUpdateGetRemoveMetrics(t *testing.T) {
	c := NewCollectorWithPool(nil, nil, nil, nil, nil, nil, nil)

	if got := c.GetMetrics("missing"); got != nil {
		t.Fatalf("missing=%v", got)
	}

	c.updateMetrics("s1", func(m *ServerMetrics) { m.PlayersOnline = 3 })
	if got := c.GetMetrics("s1"); got == nil || got.PlayersOnline != 3 || got.ServerID != "s1" {
		t.Fatalf("metrics=%+v", got)
	}
	c.updateMetrics("s1", func(m *ServerMetrics) { m.PlayersOnline = 5 })
	if got := c.GetMetrics("s1"); got.PlayersOnline != 5 {
		t.Fatalf("update not applied: %+v", got)
	}

	// GetAll returns a copy: mutating it must not affect the registry.
	all := c.GetAllMetrics()
	if len(all) != 1 {
		t.Fatalf("all=%v", all)
	}
	delete(all, "s1")
	if got := c.GetMetrics("s1"); got == nil {
		t.Fatal("registry mutated through copy")
	}

	c.RemoveMetrics("s1")
	if got := c.GetMetrics("s1"); got != nil {
		t.Fatalf("removed=%v", got)
	}
	c.RemoveMetrics("missing") // no-op, must not panic
}

func TestPruneStaleEntries(t *testing.T) {
	c := NewCollectorWithPool(nil, nil, nil, nil, nil, nil, nil)

	c.updateMetrics("fresh", func(m *ServerMetrics) { m.LastUpdated = time.Now() })
	c.updateMetrics("stale", func(m *ServerMetrics) { m.LastUpdated = time.Now().Add(-time.Hour) })
	c.mu.Lock()
	c.metrics["nilentry"] = nil
	c.mu.Unlock()

	if n := c.PruneStale(time.Minute); n != 2 {
		t.Fatalf("evicted=%d want 2", n)
	}
	if got := c.GetMetrics("fresh"); got == nil {
		t.Fatal("fresh entry must survive")
	}
	if got := c.GetMetrics("stale"); got != nil {
		t.Fatal("stale entry must go")
	}
	if n := c.PruneStale(time.Minute); n != 0 {
		t.Fatalf("second prune=%d want 0", n)
	}
}

func TestLifecycleRoundTrip(t *testing.T) {
	c := NewCollectorWithPool(nil, nil, nil, nil, nil, nil, nil)
	if _, ok := c.getLifecycle("s1"); ok {
		t.Fatal("must be absent")
	}
	c.setLifecycle("s1", lifecycleState{healthy: true, players: map[string]bool{"a": true}})
	st, ok := c.getLifecycle("s1")
	if !ok || !st.healthy || !st.players["a"] {
		t.Fatalf("st=%+v ok=%v", st, ok)
	}
	c.clearLifecycle("s1")
	if _, ok := c.getLifecycle("s1"); ok {
		t.Fatal("must be cleared")
	}
}

func TestCurrentRoster(t *testing.T) {
	c := NewCollectorWithPool(nil, nil, nil, nil, nil, nil, nil)
	if got := c.currentRoster("missing"); got != nil {
		t.Fatalf("missing=%v", got)
	}
	c.updateMetrics("s1", func(m *ServerMetrics) { m.PlayersOnline = 3; m.PlayerSample = []string{"a"} })
	if got := c.currentRoster("s1"); got != nil {
		t.Fatalf("short sample=%v", got)
	}
	c.updateMetrics("s1", func(m *ServerMetrics) { m.PlayersOnline = 2; m.PlayerSample = []string{"a", "b", ""} })
	got := c.currentRoster("s1")
	if len(got) != 2 || !got["a"] || !got["b"] {
		t.Fatalf("roster=%v", got)
	}
}

func TestEmit(t *testing.T) {
	c := NewCollectorWithPool(nil, nil, nil, nil, nil, nil, nil)
	// Nil bus: no-op, must not panic.
	c.emit(context.Background(), v1.TriggeredEventType_TRIGGERED_EVENT_TYPE_SERVER_HEALTHY, "s1", nil)

	bus := events.NewBus(logger.New())
	c2 := NewCollectorWithPool(nil, nil, nil, nil, nil, bus, logger.New())
	var got []events.Event
	bus.Subscribe(func(_ context.Context, e events.Event) { got = append(got, e) })
	c2.emit(context.Background(), v1.TriggeredEventType_TRIGGERED_EVENT_TYPE_PLAYER_JOIN, "s9", map[string]any{"player": "z"})
	if len(got) != 1 || got[0].ServerID != "s9" {
		t.Fatalf("events=%+v", got)
	}
}

// lifecycleHarness drives detectLifecycleEvents against a real store and a
// scripted Docker daemon. Its event list is appended synchronously by the bus.
type lifecycleHarness struct {
	collector *Collector
	store     *db.Store
	inspect   atomic.Value
	events    []events.Event
}

func newLifecycleHarness(t *testing.T, storedStatus db.ServerStatus, inspectBody string) *lifecycleHarness {
	t.Helper()

	h := &lifecycleHarness{}
	h.inspect.Store(inspectBody)

	dockerServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(r.URL.Path, "/containers/") && strings.HasSuffix(r.URL.Path, "/json") {
			_, _ = w.Write([]byte(h.inspect.Load().(string)))
			return
		}
		_, _ = w.Write([]byte(`{"ApiVersion":"1.41","Version":"test"}`))
	}))
	t.Cleanup(dockerServer.Close)

	dockerCli, err := docker.NewClient(dockerServer.URL, logger.New())
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	t.Cleanup(func() { _ = dockerCli.Close() })

	store, err := db.NewSQLiteStore(&config.Config{
		Database: config.DatabaseConfig{
			Path:           filepath.Join(t.TempDir(), "metrics-lifecycle.db"),
			AutoMigrate:    true,
			MaxConnections: 5,
		},
	})
	if err != nil {
		t.Fatalf("store: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := store.Migrate(); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if err := store.DB().Create(&db.Server{
		ID: "s1", Name: "Survival", ContainerID: "c1", Status: storedStatus, DataPath: t.TempDir(),
	}).Error; err != nil {
		t.Fatalf("create server: %v", err)
	}
	h.store = store

	bus := events.NewBus(logger.New())
	h.collector = NewCollectorWithPool(store, dockerCli, nil, nil, &config.Config{}, bus, logger.New())
	bus.Subscribe(func(_ context.Context, e events.Event) { h.events = append(h.events, e) })
	return h
}

func (h *lifecycleHarness) setInspect(body string) {
	h.inspect.Store(body)
}

func (h *lifecycleHarness) setStoredStatus(t *testing.T, status db.ServerStatus) {
	t.Helper()
	if err := h.store.UpdateServerStatus(context.Background(), "s1", status); err != nil {
		t.Fatalf("update stored status: %v", err)
	}
}

func (h *lifecycleHarness) eventTypes() []v1.TriggeredEventType {
	out := make([]v1.TriggeredEventType, 0, len(h.events))
	for _, e := range h.events {
		out = append(out, e.Type)
	}
	return out
}

func TestDetectLifecycleEventsEmitsServerHealthyOnNormalBoot(t *testing.T) {
	h := newLifecycleHarness(t, db.StatusStarting, `{"Id":"c1","State":{"Status":"running","Health":{"Status":"starting"}}}`)

	// First sighting while starting seeds the baseline without an event.
	h.collector.detectLifecycleEvents()
	if types := h.eventTypes(); len(types) != 0 {
		t.Fatalf("events at starting baseline = %v, want none", types)
	}

	h.setInspect(`{"Id":"c1","State":{"Status":"running","Health":{"Status":"healthy"}}}`)
	h.setStoredStatus(t, db.StatusRunning)
	h.collector.detectLifecycleEvents()
	types := h.eventTypes()
	if len(types) != 1 || types[0] != v1.TriggeredEventType_TRIGGERED_EVENT_TYPE_SERVER_HEALTHY {
		t.Fatalf("events after normal boot = %v, want exactly [SERVER_HEALTHY]", types)
	}

	// Staying healthy must not duplicate the event.
	h.collector.detectLifecycleEvents()
	if types := h.eventTypes(); len(types) != 1 {
		t.Fatalf("events after second healthy tick = %v, want one SERVER_HEALTHY", types)
	}
}

func TestDetectLifecycleEventsEmitsServerHealthyAfterBootProbeFailure(t *testing.T) {
	// A boot whose start-period probe fails: Docker reports Unhealthy, but the
	// reconciler keeps the stored status Starting (isBootStatus route-only) and
	// announces SERVER_START, not SERVER_HEALTHY, when the boot completes. The
	// failed probe must therefore not seed the recovery window, or the
	// collector would swallow the SERVER_HEALTHY for this ordinary boot.
	h := newLifecycleHarness(t, db.StatusStarting, `{"Id":"c1","State":{"Status":"running","Health":{"Status":"unhealthy"}}}`)

	// Baseline and the next tick both see Docker Unhealthy while stored Starting.
	h.collector.detectLifecycleEvents()
	h.collector.detectLifecycleEvents()
	if types := h.eventTypes(); len(types) != 0 {
		t.Fatalf("events during boot probe failure = %v, want none", types)
	}

	// The boot completes: Docker is healthy and the row has advanced to Running.
	h.setInspect(`{"Id":"c1","State":{"Status":"running","Health":{"Status":"healthy"}}}`)
	h.setStoredStatus(t, db.StatusRunning)
	h.collector.detectLifecycleEvents()
	types := h.eventTypes()
	if len(types) != 1 || types[0] != v1.TriggeredEventType_TRIGGERED_EVENT_TYPE_SERVER_HEALTHY {
		t.Fatalf("events after boot completes = %v, want exactly [SERVER_HEALTHY]", types)
	}

	// Staying healthy must not duplicate the event.
	h.collector.detectLifecycleEvents()
	if types := h.eventTypes(); len(types) != 1 {
		t.Fatalf("events after second healthy tick = %v, want one SERVER_HEALTHY", types)
	}
}

func TestDetectLifecycleEventsLeavesRecoveryToReconciler(t *testing.T) {
	h := newLifecycleHarness(t, db.StatusUnhealthy, `{"Id":"c1","State":{"Status":"running","Health":{"Status":"unhealthy"}}}`)

	h.collector.detectLifecycleEvents()
	if types := h.eventTypes(); len(types) != 0 {
		t.Fatalf("events at unhealthy baseline = %v, want none", types)
	}

	// Docker recovers while the stored status is still Unhealthy. The
	// reconciler owns this recovery and will announce it when it clears the row.
	h.setInspect(`{"Id":"c1","State":{"Status":"running","Health":{"Status":"healthy"}}}`)
	h.collector.detectLifecycleEvents()
	if types := h.eventTypes(); len(types) != 0 {
		t.Fatalf("events after recovery = %v, want none (SERVER_HEALTHY belongs to the reconciler)", types)
	}
}

func TestDetectLifecycleEventsSkipsRecoveryWhenStoredStatusAlreadyCleared(t *testing.T) {
	// The collector saw unhealthy while Docker reported it, but the stored row
	// is already Running. The timestamp must still suppress a duplicate.
	h := newLifecycleHarness(t, db.StatusRunning, `{"Id":"c1","State":{"Status":"running","Health":{"Status":"unhealthy"}}}`)

	h.collector.detectLifecycleEvents()
	if types := h.eventTypes(); len(types) != 0 {
		t.Fatalf("events at unhealthy baseline = %v, want none", types)
	}

	h.setInspect(`{"Id":"c1","State":{"Status":"running","Health":{"Status":"healthy"}}}`)
	h.collector.detectLifecycleEvents()
	if types := h.eventTypes(); len(types) != 0 {
		t.Fatalf("events after recovery with stored Running = %v, want none", types)
	}
}

func TestDetectLifecycleEventsPlayerJoinLeave(t *testing.T) {
	h := newLifecycleHarness(t, db.StatusRunning, `{"Id":"c1","State":{"Status":"running"}}`)

	h.collector.updateMetrics("s1", func(m *ServerMetrics) {
		m.PlayersOnline = 1
		m.PlayerSample = []string{"alice"}
	})
	h.collector.detectLifecycleEvents()
	if types := h.eventTypes(); len(types) != 0 {
		t.Fatalf("events with a newly known roster = %v, want none", types)
	}

	h.collector.updateMetrics("s1", func(m *ServerMetrics) {
		m.PlayersOnline = 2
		m.PlayerSample = []string{"alice", "bob"}
	})
	h.collector.detectLifecycleEvents()
	types := h.eventTypes()
	if len(types) != 1 || types[0] != v1.TriggeredEventType_TRIGGERED_EVENT_TYPE_PLAYER_JOIN {
		t.Fatalf("events after join = %v, want [PLAYER_JOIN]", types)
	}
	if name, _ := h.events[len(h.events)-1].Data["player"].(string); name != "bob" {
		t.Fatalf("join player = %q, want bob", name)
	}

	h.collector.updateMetrics("s1", func(m *ServerMetrics) {
		m.PlayersOnline = 1
		m.PlayerSample = []string{"bob"}
	})
	h.collector.detectLifecycleEvents()
	types = h.eventTypes()
	if len(types) != 2 || types[1] != v1.TriggeredEventType_TRIGGERED_EVENT_TYPE_PLAYER_LEAVE {
		t.Fatalf("events after leave = %v, want [PLAYER_JOIN PLAYER_LEAVE]", types)
	}
	if name, _ := h.events[len(h.events)-1].Data["player"].(string); name != "alice" {
		t.Fatalf("leave player = %q, want alice", name)
	}
}

func TestDetectLifecycleEventsSeedsBaselineWithoutEvent(t *testing.T) {
	h := newLifecycleHarness(t, db.StatusRunning, `{"Id":"c1","State":{"Status":"running"}}`)

	h.collector.detectLifecycleEvents()
	if types := h.eventTypes(); len(types) != 0 {
		t.Fatalf("events at first sighting = %v, want none", types)
	}

	h.collector.detectLifecycleEvents()
	if types := h.eventTypes(); len(types) != 0 {
		t.Fatalf("events after a second unchanged tick = %v, want none", types)
	}
}

func TestStartStopEmptyStore(t *testing.T) {
	store, err := db.NewSQLiteStore(&config.Config{
		Database: config.DatabaseConfig{
			Path:           "file:metrics-start-stop?mode=memory&cache=shared",
			AutoMigrate:    true,
			MaxConnections: 5,
		},
	})
	if err != nil {
		t.Fatalf("store: %v", err)
	}
	if err := store.Migrate(); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	cfg := CollectorConfig{
		StatsInterval: 10 * time.Millisecond,
		RCONInterval:  10 * time.Millisecond,
		DiskInterval:  10 * time.Millisecond,
		SLPInterval:   10 * time.Millisecond,
		SLPTimeout:    5 * time.Millisecond,
		SLPEnabled:    true,
	}
	c := NewCollectorWithPool(store, nil, nil, nil, &config.Config{}, nil, logger.New(), cfg)
	if err := c.Start(); err != nil {
		t.Fatalf("start: %v", err)
	}
	// Idempotent second Start.
	if err := c.Start(); err != nil {
		t.Fatalf("second start: %v", err)
	}
	time.Sleep(25 * time.Millisecond)
	c.Stop()
	// Idempotent second Stop.
	c.Stop()

	// Also exercise SLPEnabled=false branch (4 loops instead of 5).
	cfg.SLPEnabled = false
	c2 := NewCollectorWithPool(store, nil, nil, nil, &config.Config{}, nil, logger.New(), cfg)
	if err := c2.Start(); err != nil {
		t.Fatalf("start2: %v", err)
	}
	c2.Stop()
}

func TestSLPPort(t *testing.T) {
	tests := []struct {
		name   string
		server *db.Server
		want   int
	}{
		{
			name:   "nil server falls back to default",
			server: nil,
			want:   docker.DefaultMinecraftPort,
		},
		{
			name:   "zero port falls back to default",
			server: &db.Server{ProxyHostname: "play.example.com"},
			want:   docker.DefaultMinecraftPort,
		},
		{
			name:   "unproxied custom port uses server port",
			server: &db.Server{Port: 25575},
			want:   25575,
		},
		{
			name:   "proxied custom port still uses server port",
			server: &db.Server{Port: 25569, ProxyHostname: "lobby.example.com"},
			want:   25569,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := slpPort(tc.server); got != tc.want {
				t.Fatalf("slpPort(%+v) = %d, want %d", tc.server, got, tc.want)
			}
		})
	}
}

func TestExtractHost(t *testing.T) {
	tests := []struct {
		input string
		want  string
	}{
		{"tcp://192.168.0.130:2375", "192.168.0.130"},
		{"http://10.0.0.5:8080", "10.0.0.5"},
		{"unix:///var/run/docker.sock", ""},
		{"192.168.0.131:2375", "192.168.0.131"},
		{"192.168.0.132", "192.168.0.132"},
		{"", ""},
	}
	for _, tc := range tests {
		got := extractHost(tc.input)
		if got != tc.want {
			t.Errorf("extractHost(%q) = %q, want %q", tc.input, got, tc.want)
		}
	}
}

func TestTPSBackoffCache(t *testing.T) {
	c := NewCollectorWithPool(nil, nil, nil, nil, nil, nil, nil)
	c.tpsWorkingCmd["s1"] = "tps"
	c.tpsFailedAt["s1"] = time.Now()

	c.RemoveMetrics("s1")

	c.mu.RLock()
	defer c.mu.RUnlock()
	if _, ok := c.tpsWorkingCmd["s1"]; ok {
		t.Errorf("expected tpsWorkingCmd for s1 to be cleared")
	}
	if _, ok := c.tpsFailedAt["s1"]; ok {
		t.Errorf("expected tpsFailedAt for s1 to be cleared")
	}
}

// recordingExec counts docker-exec round-trips so tests can prove which
// servers the RCON collector actually polled.
type recordingExec struct {
	calls atomic.Int32
}

func (r *recordingExec) ExecCommand(_ context.Context, _, _ string) (string, error) {
	r.calls.Add(1)
	return "There are 0 of a max of 20 players online", nil
}

func TestCollectRCONDataSkipsFrozenAndDeepSleepServers(t *testing.T) {
	// A scripted daemon that reports every container as running: any poll
	// that got past the frozen/deep-sleep checks would reach the sender.
	dockerServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(r.URL.Path, "/containers/") && strings.HasSuffix(r.URL.Path, "/json") {
			_, _ = w.Write([]byte(`{"Id":"c1","State":{"Status":"running","Running":true}}`))
			return
		}
		_, _ = w.Write([]byte(`{"ApiVersion":"1.41","Version":"test"}`))
	}))
	defer dockerServer.Close()
	dockerCli, err := docker.NewClient(dockerServer.URL, logger.New())
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	defer func() { _ = dockerCli.Close() }()

	store, err := db.NewSQLiteStore(&config.Config{
		Database: config.DatabaseConfig{
			Path:           filepath.Join(t.TempDir(), "metrics-rcon.db"),
			AutoMigrate:    true,
			MaxConnections: 5,
		},
	})
	if err != nil {
		t.Fatalf("store: %v", err)
	}
	defer func() { _ = store.Close() }()
	if err := store.Migrate(); err != nil {
		t.Fatalf("migrate: %v", err)
	}

	for _, s := range []struct {
		id     string
		status db.ServerStatus
	}{
		{"s-running", db.StatusRunning},
		{"s-paused", db.StatusPaused},
		{"s-deepsleep", db.StatusDeepSleep},
	} {
		if err := store.DB().Create(&db.Server{
			ID: s.id, Name: s.id, ContainerID: "c1", Status: s.status, DataPath: t.TempDir(),
		}).Error; err != nil {
			t.Fatalf("create %s: %v", s.id, err)
		}
	}

	cfg := &config.Config{}
	exec := &recordingExec{}
	sender := command.NewSender(store, cfg, exec, nil)
	c := NewCollectorWithPool(store, dockerCli, nil, sender, cfg, nil, logger.New())

	// Seed last-known player counts for the frozen server: skipping the poll
	// must keep them readable (stale), not block or zero them.
	c.updateMetrics("s-paused", func(m *ServerMetrics) { m.PlayersOnline = 2 })

	c.collectRCONData()

	if got := exec.calls.Load(); got != 1 {
		t.Fatalf("docker exec calls = %d, want 1 (only the running server is polled)", got)
	}
	if m := c.GetMetrics("s-paused"); m == nil || m.PlayersOnline != 2 {
		t.Fatalf("paused server metrics = %+v, want the last-known player count preserved", m)
	}
}
