// SPDX-License-Identifier: MIT AND MPL-2.0
// This file includes DiscoPanel material under the MIT License,
// Copyright (c) 2025 Nicholas W. Heyer. The MIT license text is in LICENSE
// and still applies to that inherited material.
// Maintainer changes are licensed under the Mozilla Public License, v. 2.0.
// If a copy of the MPL was not distributed with this file, You can obtain
// one at https://mozilla.org/MPL/2.0/.

package metrics

import (
	"context"
	"maps"
	"net"
	"net/url"
	"strings"
	"sync"
	"time"

	v1 "carbonmine.dev/panel/gen/go/carbonpanel/v1"
	"carbonmine.dev/panel/internal/command"
	"carbonmine.dev/panel/internal/config"
	storage "carbonmine.dev/panel/internal/db"
	"carbonmine.dev/panel/internal/docker"
	"carbonmine.dev/panel/internal/events"
	"carbonmine.dev/panel/internal/minecraft"
	"carbonmine.dev/panel/internal/nodestorage"
	"carbonmine.dev/panel/internal/platform/files"
	"carbonmine.dev/panel/internal/platform/logger"
	"carbonmine.dev/panel/internal/proxy"
)

// DockerStatsSample records when a successful resource poll began and
// which container it sampled. Other collectors do not renew its deadline.
type DockerStatsSample struct {
	ContainerID string
	ObservedAt  time.Time
	ExpiresAt   time.Time
}

func (sample DockerStatsSample) CurrentFor(containerID string, lastStarted *time.Time, now time.Time) bool {
	return containerID != "" && sample.ContainerID == containerID &&
		!sample.ObservedAt.IsZero() && !now.Before(sample.ObservedAt) && now.Before(sample.ExpiresAt) &&
		(lastStarted == nil || !sample.ObservedAt.Before(*lastStarted))
}

type ServerMetrics struct {
	ServerID    string
	CPUPercent  float64
	MemoryUsage float64 // MB
	DockerStats DockerStatsSample
	DiskUsage   int64 // bytes (total server data)
	DiskTotal   int64 // bytes
	WorldSize   int64 // bytes (world directory only); storage.world_quota_mb admits against this
	// WorldLimitBytes is the configured storage.world_quota_mb cap in bytes
	// (0 when no world quota is configured). WorldQuotaExceeded compares the
	// measured bind-mounted world bytes with that configured cap, so usage is
	// observable even though storage-opt cannot bound a bind mount.
	WorldLimitBytes    int64
	WorldQuotaExceeded bool
	// Separate resource budgets (OSS-239). These are measured or explicitly
	// unknown; they are not a hard world quota and must not be inferred from
	// DiskUsage or WorldSize.
	WorldFreeInodes          Budget
	WorldFilesystemFreeBytes Budget
	BackupStagingBytes       Budget
	ImageCacheBytes          Budget
	PlayersOnline            int
	TPS                      float64
	LastUpdated              time.Time

	// SLP fields
	SLPAvailable    bool
	SLPLatencyMs    int64
	MOTD            string
	ServerVersion   string
	ProtocolVersion int
	PlayerSample    []string
	MaxPlayers      int
	Favicon         string // Base64 PNG (data:image/png;base64,...)
	SLPLastUpdated  time.Time
	// RCONLastUpdated is when a list or TPS command last succeeded. It is
	// not set on failure, so a missing timestamp stays unknown.
	RCONLastUpdated time.Time
}

// Configuration for metrics collector
type CollectorConfig struct {
	StatsInterval time.Duration // default 5s
	RCONInterval  time.Duration // default 10s
	DiskInterval  time.Duration // default 60s
	SLPInterval   time.Duration // default 15s
	SLPTimeout    time.Duration // default 5s
	SLPEnabled    bool          // default true
}

// Get default collector configuration
func DefaultConfig() CollectorConfig {
	return CollectorConfig{
		StatsInterval: 5 * time.Second,
		RCONInterval:  10 * time.Second,
		DiskInterval:  60 * time.Second,
		SLPInterval:   15 * time.Second,
		SLPTimeout:    5 * time.Second,
		SLPEnabled:    true,
	}
}

// Snapshot of a servers derived lifecycle state
type lifecycleState struct {
	healthy bool            // last observed docker health (StatusRunning)
	players map[string]bool // set of online player names - nil until first sampled
	// unhealthySeenAt is the last tick that observed the stored status
	// Unhealthy, or Docker Unhealthy while the stored status was Running. A
	// Docker Unhealthy during a Starting/Creating boot does not count: that is
	// a boot hiccup, not a recovery the reconciler will announce.
	unhealthySeenAt time.Time
}

// Collects server metrics in the background
type Collector struct {
	store  *storage.Store
	docker *docker.Client
	pool   *docker.ClientPool
	sender *command.Sender
	config *config.Config
	log    *logger.Logger
	bus    *events.Bus

	metrics map[string]*ServerMetrics
	mu      sync.RWMutex

	// Per-server lifecycle state for event derivation
	lifecycle   map[string]lifecycleState
	lifecycleMu sync.Mutex

	tpsWorkingCmd map[string]string
	tpsFailedAt   map[string]time.Time
	tpsMu         sync.Mutex

	running  bool
	stopChan chan struct{}
	wg       sync.WaitGroup

	collectorConfig CollectorConfig

	imageDiskUsage ImageDiskUsageReader

	storageResolver *nodestorage.Resolver
}

// SetStorageResolver supplies the instance-owned node storage resolver so
// world-size sampling keeps its mapped-root behaviour with a configured
// transport, and refuses a transport-only node when none is configured.
func (c *Collector) SetStorageResolver(resolver *nodestorage.Resolver) {
	if c == nil {
		return
	}
	c.storageResolver = resolver
}

// SetImageDiskUsageReader wires Docker image-store measurement for a node.
// When unset, image cache is reported as unknown with a stable reason.
func (c *Collector) SetImageDiskUsageReader(r ImageDiskUsageReader) {
	if c == nil {
		return
	}
	c.imageDiskUsage = r
}

// Creates a new metrics collector
func NewCollector(store *storage.Store, dockerCli *docker.Client, sender *command.Sender, cfg *config.Config, bus *events.Bus, log *logger.Logger, collectorCfg ...CollectorConfig) *Collector {
	return NewCollectorWithPool(store, dockerCli, nil, sender, cfg, bus, log, collectorCfg...)
}

// NewCollectorWithPool creates a new metrics collector with a multi-node ClientPool.
// If pool is nil and dockerCli is non-nil, a single-node pool wrapping dockerCli is created.
func NewCollectorWithPool(store *storage.Store, dockerCli *docker.Client, pool *docker.ClientPool, sender *command.Sender, cfg *config.Config, bus *events.Bus, log *logger.Logger, collectorCfg ...CollectorConfig) *Collector {
	cc := DefaultConfig()
	if len(collectorCfg) > 0 {
		cc = collectorCfg[0]
	}

	measureImageCache := dockerCli != nil || pool != nil
	if pool == nil && dockerCli != nil {
		pool = docker.NewClientPool(store, dockerCli, log)
	}

	c := &Collector{
		store:           store,
		docker:          dockerCli,
		pool:            pool,
		sender:          sender,
		config:          cfg,
		bus:             bus,
		log:             log,
		metrics:         make(map[string]*ServerMetrics),
		lifecycle:       make(map[string]lifecycleState),
		tpsWorkingCmd:   make(map[string]string),
		tpsFailedAt:     make(map[string]time.Time),
		collectorConfig: cc,
	}
	if measureImageCache {
		c.imageDiskUsage = newDockerImageDiskReader(c)
	}
	return c
}

// resolveDocker returns the Docker client for the given nodeID, preferring a
// strict node-specific client from the pool over the single default client so
// metrics collection for a remote node's server is not silently gathered from
// the local Docker daemon.
func (c *Collector) resolveDocker(nodeID string) (*docker.Client, error) {
	return docker.NewLocator(c.pool, c.docker, c.store).For(context.Background(), nodeID)
}

// Start background metrics collection
func (c *Collector) Start() error {
	c.mu.Lock()
	if c.running {
		c.mu.Unlock()
		return nil
	}
	c.running = true
	c.stopChan = make(chan struct{})
	// Capture the channel once while holding the lock. Each loop receives
	// this stable reference as a parameter and never reads c.stopChan in
	// its select — otherwise a concurrent Stop (which reassigns the field
	// on the next Start) races with the read and a loop can miss the stop.
	stop := c.stopChan
	c.mu.Unlock()

	c.log.Info("Starting metrics collector")

	// Start collection goroutines
	loopCount := 4 // stats, rcon, disk, lifecycle-events
	if c.collectorConfig.SLPEnabled {
		loopCount += 1
	}
	c.wg.Add(loopCount)
	go c.collectDockerStatsLoop(stop)
	go c.collectRCONDataLoop(stop)
	go c.collectDiskUsageLoop(stop)
	go c.collectLifecycleEventsLoop(stop)
	if c.collectorConfig.SLPEnabled {
		go c.collectSLPDataLoop(stop)
	}

	return nil
}

// Stop background metrics collection
func (c *Collector) Stop() {
	c.mu.Lock()
	if !c.running {
		c.mu.Unlock()
		return
	}
	c.running = false
	close(c.stopChan)
	c.mu.Unlock()

	c.wg.Wait()
	c.log.Info("Metrics collector stopped")
}

// SeedMetrics installs an already-collected metrics row. Health reads SLP and
// RCON timestamps from it and does not ping the game itself.
func (c *Collector) SeedMetrics(m ServerMetrics) {
	if c == nil || m.ServerID == "" {
		return
	}
	cp := m
	c.mu.Lock()
	if c.metrics == nil {
		c.metrics = make(map[string]*ServerMetrics)
	}
	c.metrics[m.ServerID] = &cp
	c.mu.Unlock()
}

// GetMetrics returns the current read-only snapshot for one server.
func (c *Collector) GetMetrics(serverID string) *ServerMetrics {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.metrics[serverID]
}

// GetAllMetrics returns a copy of the registry of read-only snapshots.
func (c *Collector) GetAllMetrics() map[string]*ServerMetrics {
	c.mu.RLock()
	defer c.mu.RUnlock()

	result := make(map[string]*ServerMetrics, len(c.metrics))
	maps.Copy(result, c.metrics)
	return result
}

// PruneStale evicts entries not updated within maxAge (MINE-144 retention).
// Returns evicted count.
func (c *Collector) PruneStale(maxAge time.Duration) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := 0
	for id, m := range c.metrics {
		if m == nil || time.Since(m.LastUpdated) > maxAge {
			delete(c.metrics, id)
			n++
		}
	}
	return n
}

// Collects Docker container stats periodically
func (c *Collector) collectDockerStatsLoop(stop <-chan struct{}) {
	defer c.wg.Done()

	ticker := time.NewTicker(c.collectorConfig.StatsInterval)
	defer ticker.Stop()

	// Collect immediately on start
	c.collectDockerStats()

	for {
		select {
		case <-ticker.C:
			c.collectDockerStats()
		case <-stop:
			return
		}
	}
}

// Collects RCON data (player count, TPS) periodically
func (c *Collector) collectRCONDataLoop(stop <-chan struct{}) {
	defer c.wg.Done()

	ticker := time.NewTicker(c.collectorConfig.RCONInterval)
	defer ticker.Stop()

	// Collect immediately on start
	c.collectRCONData()

	for {
		select {
		case <-ticker.C:
			c.collectRCONData()
		case <-stop:
			return
		}
	}
}

// Collects disk usage periodically
func (c *Collector) collectDiskUsageLoop(stop <-chan struct{}) {
	defer c.wg.Done()

	ticker := time.NewTicker(c.collectorConfig.DiskInterval)
	defer ticker.Stop()

	// Collect immediately on start
	c.collectDiskUsage()

	for {
		select {
		case <-ticker.C:
			c.collectDiskUsage()
		case <-stop:
			return
		}
	}
}

// rconCallTimeout bounds each RCON/exec round-trip inside a collection pass.
// The passes are sequential: without a per-call deadline, one container that
// never answers (a freeze that raced the status check, a wedged rcon-cli)
// would stall the whole pass and hang every server's player counts with it.
const rconCallTimeout = 3 * time.Second

// Collects CPU and memory stats from Docker
func (c *Collector) collectDockerStats() {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	servers, err := c.store.ListServers(ctx)
	if err != nil {
		c.log.Debug("Metrics collector: failed to list servers: %v", err)
		return
	}

	for _, server := range servers {
		if server.ContainerID == "" {
			continue
		}

		dockerCli, dockerErr := c.resolveDocker(server.NodeID)
		if dockerErr != nil {
			// A remote node must never silently fall back to the local
			// daemon. Skip this sample until that node is reachable again.
			continue
		}

		// Check if server is running
		status, err := dockerCli.GetContainerStatus(ctx, server.ContainerID)
		if err != nil || (status != storage.StatusRunning && status != storage.StatusUnhealthy) {
			continue
		}

		// Bound freshness from the start of the poll so a slow response
		// cannot renew an older observation for the full window.
		observedAt := time.Now()
		stats, err := dockerCli.GetContainerStats(ctx, server.ContainerID)
		if err != nil {
			c.log.Debug("Metrics collector: failed to get stats for %s: %v", server.ID, err)
			continue
		}

		c.updateMetrics(server.ID, func(m *ServerMetrics) {
			m.CPUPercent = stats.CPUPercent
			m.MemoryUsage = stats.MemoryUsage
			m.DockerStats = DockerStatsSample{
				ContainerID: server.ContainerID,
				ObservedAt:  observedAt,
				ExpiresAt:   observedAt.Add(2 * c.collectorConfig.StatsInterval),
			}
			m.LastUpdated = time.Now()
		})
	}
}

// Collects player count and TPS via RCON
func (c *Collector) collectRCONData() {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	servers, err := c.store.ListServers(ctx)
	if err != nil {
		c.log.Debug("Metrics collector: failed to list servers: %v", err)
		return
	}

	for _, server := range servers {
		if server.ContainerID == "" {
			continue
		}

		// A frozen (paused) or deep-sleep server cannot answer RCON: docker
		// exec into a paused container is rejected or queues on the frozen
		// cgroup, and a deep-sleep server has no live JVM. Skip the poll so
		// the last-known player counts stay readable (stale) instead of
		// hanging the collection pass.
		if server.Status == storage.StatusPaused || server.Status == storage.StatusDeepSleep {
			continue
		}

		dockerCli, dockerErr := c.resolveDocker(server.NodeID)
		if dockerErr != nil {
			continue
		}

		// Check if server is running
		status, err := dockerCli.GetContainerStatus(ctx, server.ContainerID)
		if err != nil || status != storage.StatusRunning {
			continue
		}

		existingMetrics := c.GetMetrics(server.ID)
		slpHasPlayerData := existingMetrics != nil &&
			existingMetrics.SLPAvailable &&
			time.Since(existingMetrics.SLPLastUpdated) < c.collectorConfig.SLPInterval*2

		// Get player count and roster from RCON
		if !slpHasPlayerData {
			listCtx, listCancel := context.WithTimeout(ctx, rconCallTimeout)
			output, err := c.sender.SendCommand(listCtx, server.ID, "list")
			listCancel()
			if err == nil && output != "" {
				count, players := minecraft.ParsePlayerListFromOutput(output)
				c.updateMetrics(server.ID, func(m *ServerMetrics) {
					m.PlayersOnline = count
					m.PlayerSample = players
					now := time.Now()
					m.LastUpdated = now
					m.RCONLastUpdated = now
				})
			}
		}

		// Get TPS if configured
		if server.TPSCommand != "" {
			c.tpsMu.Lock()
			workingCmd, hasWorking := c.tpsWorkingCmd[server.ID]
			failedAt, hasFailed := c.tpsFailedAt[server.ID]
			c.tpsMu.Unlock()

			// If all candidates recently failed, back off for 2 minutes to prevent log spam
			if !hasWorking && hasFailed && time.Since(failedAt) < 2*time.Minute {
				continue
			}

			candidates := []string{workingCmd}
			if !hasWorking {
				candidates = nil
				for _, cmd := range strings.Split(server.TPSCommand, " ?? ") {
					cmd = strings.TrimSpace(cmd)
					if cmd != "" {
						candidates = append(candidates, cmd)
					}
				}
			}

			foundWorking := false
			for _, cmd := range candidates {
				if cmd == "" {
					continue
				}
				tpsCtx, tpsCancel := context.WithTimeout(ctx, rconCallTimeout)
				output, err := c.sender.SendCommand(tpsCtx, server.ID, cmd)
				tpsCancel()
				if err == nil && output != "" {
					tps := minecraft.ParseTPSFromOutput(output)
					if tps > 0 {
						c.updateMetrics(server.ID, func(m *ServerMetrics) {
							m.TPS = tps
							now := time.Now()
							m.LastUpdated = now
							m.RCONLastUpdated = now
						})
						c.tpsMu.Lock()
						c.tpsWorkingCmd[server.ID] = cmd
						delete(c.tpsFailedAt, server.ID)
						c.tpsMu.Unlock()
						foundWorking = true
						break
					}
				}
			}

			if !foundWorking && !hasWorking {
				c.tpsMu.Lock()
				c.tpsFailedAt[server.ID] = time.Now()
				c.tpsMu.Unlock()
			}
		}
	}
}

// Collects disk usage for server worlds
func (c *Collector) collectDiskUsage() {
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()

	servers, err := c.store.ListServers(ctx)
	if err != nil {
		c.log.Debug("Metrics collector: failed to list servers: %v", err)
		return
	}

	// Get total disk space once
	diskTotal, err := files.GetDiskSpace(c.config.Storage.DataDir)
	if err != nil {
		c.log.Debug("Metrics collector: failed to get disk space: %v", err)
		diskTotal = 0
	}

	stagingBudget := backupStagingBudget(c.config)
	worldLimitBytes := int64(0)
	if c.config != nil && c.config.Storage.WorldQuotaMB > 0 {
		worldLimitBytes = c.config.Storage.WorldQuotaMB << 20
	}
	// One image-store query per node per pass. The result stays on
	// ImageCacheBytes and is never added to DiskUsage or WorldSize.
	imageBudgets := make(map[string]Budget)

	for _, server := range servers {
		if server.DataPath == "" {
			continue
		}
		root, err := c.worldDiskRoot(ctx, server)
		if err != nil {
			c.log.Debug("Metrics collector: skipping disk usage for %s: %v", server.ID, err)
			continue
		}

		totalSize, err := files.CalculateDirSize(root)
		if err != nil {
			continue
		}

		totalWorldSize, err := files.WorldBytes(root)
		if err != nil {
			continue
		}

		serverDiskTotal := diskTotal
		if space, serr := files.GetDiskSpace(root); serr == nil {
			serverDiskTotal = space
		}
		inodeBudget := worldInodeBudget(root)
		freeBytesBudget := worldFilesystemFreeBudget(root)
		imageBudget, seen := imageBudgets[server.NodeID]
		if !seen {
			imageBudget = c.imageCacheBudget(ctx, server.NodeID)
			imageBudgets[server.NodeID] = imageBudget
		}

		c.updateMetrics(server.ID, func(m *ServerMetrics) {
			m.DiskUsage = totalSize
			m.DiskTotal = serverDiskTotal
			m.WorldSize = totalWorldSize
			m.WorldLimitBytes = worldLimitBytes
			m.WorldQuotaExceeded = worldLimitBytes > 0 && totalWorldSize >= worldLimitBytes
			m.WorldFreeInodes = inodeBudget
			m.WorldFilesystemFreeBytes = freeBytesBudget
			m.BackupStagingBytes = stagingBudget
			m.ImageCacheBytes = imageBudget
			m.LastUpdated = time.Now()
		})
	}
}

// worldDiskRoot is the directory whose bytes belong to the server. A remote
// node is measured through its shared-storage mount. A remote node without
// that mount is refused so a controller-local directory is not reported as
// the world.
func (c *Collector) worldDiskRoot(ctx context.Context, server *storage.Server) (string, error) {
	if nodestorage.IsLegacyLocalNodeID(server.NodeID) {
		return server.DataPath, nil
	}
	node, err := c.store.GetNode(ctx, server.NodeID)
	if err != nil {
		return "", err
	}
	return nodestorage.MapDataPath(node.StorageInfo(), server.DataPath, c.storageResolver)
}

// Updates metrics for a server
func (c *Collector) updateMetrics(serverID string, update func(*ServerMetrics)) {
	c.mu.Lock()
	defer c.mu.Unlock()

	// Readers can hold a snapshot outside the lock. Publish the value and
	// its provenance together so a new poll cannot change either in place.
	next := ServerMetrics{ServerID: serverID}
	if previous := c.metrics[serverID]; previous != nil {
		next = *previous
	}
	update(&next)
	c.metrics[serverID] = &next
}

// Removes metrics for a server on delete
func (c *Collector) RemoveMetrics(serverID string) {
	c.mu.Lock()
	delete(c.metrics, serverID)
	delete(c.tpsWorkingCmd, serverID)
	delete(c.tpsFailedAt, serverID)
	c.mu.Unlock()
	c.clearLifecycle(serverID)
}

// Collects SLP data
func (c *Collector) collectSLPDataLoop(stop <-chan struct{}) {
	defer c.wg.Done()

	ticker := time.NewTicker(c.collectorConfig.SLPInterval)
	defer ticker.Stop()

	// Collect on start
	c.collectSLPData()

	for {
		select {
		case <-ticker.C:
			c.collectSLPData()
		case <-stop:
			return
		}
	}
}

func extractHost(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" || strings.HasPrefix(raw, "unix://") {
		return ""
	}
	if strings.Contains(raw, "://") {
		if u, err := url.Parse(raw); err == nil {
			if h := u.Hostname(); h != "" {
				return h
			}
		}
	}
	if host, _, err := net.SplitHostPort(raw); err == nil {
		return host
	}
	return raw
}

func slpPort(server *storage.Server) int {
	if server == nil || server.Port == 0 {
		return docker.DefaultMinecraftPort
	}
	return server.Port
}

func (c *Collector) collectSLPData() {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	servers, err := c.store.ListServers(ctx)
	if err != nil {
		c.log.Debug("Metrics collector SLP: failed to list servers: %v", err)
		return
	}

	slpClient := minecraft.NewSLPClient(c.collectorConfig.SLPTimeout)

	for _, server := range servers {
		if server.ContainerID == "" {
			continue
		}

		dockerCli, dockerErr := c.resolveDocker(server.NodeID)
		if dockerErr != nil {
			c.updateMetrics(server.ID, func(m *ServerMetrics) {
				m.SLPAvailable = false
			})
			continue
		}

		// Check if server is running
		status, err := dockerCli.GetContainerStatus(ctx, server.ContainerID)
		if err != nil || status != storage.StatusRunning {
			c.updateMetrics(server.ID, func(m *ServerMetrics) {
				m.SLPAvailable = false
			})
			continue
		}

		// Determine SLP host and port
		targetHost := ""
		targetPort := docker.DefaultMinecraftPort
		isRemote := false

		if server.NodeID != "" && c.store != nil {
			if node, err := c.store.GetNode(ctx, server.NodeID); err == nil && node != nil && !node.IsLocal {
				isRemote = true
				if node.AdvertisedIP != "" {
					targetHost = node.AdvertisedIP
				} else if node.Host != "" {
					targetHost = extractHost(node.Host)
				}
				if server.Port > 0 {
					targetPort = server.Port
				}
			}
		}

		if targetHost == "" {
			// Local node: resolve container IP directly
			var cli proxy.DockerInspector
			if dockerCli != nil {
				cli = dockerCli.GetDockerClient()
			}
			containerIP, err := proxy.GetContainerIP(cli, server.ContainerID, c.config.Docker.NetworkName)
			if err != nil {
				targetHost = "127.0.0.1"
				if server.Port > 0 {
					targetPort = server.Port
				}
			} else {
				targetHost = containerIP
				targetPort = slpPort(server)
			}
		}

		// SLP ping w/ server version for protocol
		slpCtx, slpCancel := context.WithTimeout(ctx, c.collectorConfig.SLPTimeout)
		result, err := slpClient.Ping(slpCtx, targetHost, targetPort, server.MCVersion)
		slpCancel()
		if err != nil && !isRemote {
			if targetPort != docker.DefaultMinecraftPort {
				fallbackCtx, fallbackCancel := context.WithTimeout(ctx, c.collectorConfig.SLPTimeout)
				result, err = slpClient.Ping(fallbackCtx, targetHost, docker.DefaultMinecraftPort, server.MCVersion)
				fallbackCancel()
			}
			// If container bridge IP is unreachable from host, fallback to loopback host port if mapped
			if err != nil && targetHost != "127.0.0.1" && server.Port > 0 {
				loopbackCtx, loopbackCancel := context.WithTimeout(ctx, c.collectorConfig.SLPTimeout)
				result, err = slpClient.Ping(loopbackCtx, "127.0.0.1", server.Port, server.MCVersion)
				loopbackCancel()
			}
		}

		if err != nil {
			c.log.Debug("Metrics collector SLP: failed to ping %s (%s:%d): %v", server.ID, targetHost, targetPort, err)
			c.updateMetrics(server.ID, func(m *ServerMetrics) {
				m.SLPAvailable = false
				m.SLPLastUpdated = time.Now()
			})
			continue
		}

		// Update
		c.updateMetrics(server.ID, func(m *ServerMetrics) {
			m.SLPAvailable = true
			m.SLPLatencyMs = result.LatencyMs
			m.MOTD = result.MOTD
			m.ServerVersion = result.Version.Name
			m.ProtocolVersion = result.Version.Protocol
			m.PlayerSample = result.PlayerNames
			m.MaxPlayers = result.Players.Max
			m.PlayersOnline = result.Players.Online
			m.Favicon = result.Favicon
			m.SLPLastUpdated = time.Now()
			m.LastUpdated = time.Now()
		})
	}
}

// Derives lifecycle events from state and emits them on the event bus.
// SERVER_HEALTHY covers an ordinary not-healthy -> healthy transition (such as
// a normal boot). A recovery from an observed unhealthy state belongs to the
// reconciler, so the collector skips it to avoid firing two scheduler events.
func (c *Collector) collectLifecycleEventsLoop(stop <-chan struct{}) {
	defer c.wg.Done()

	interval := c.collectorConfig.RCONInterval
	if interval <= 0 {
		interval = 10 * time.Second
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	// Seed baselines on start so already-running servers don't emit on boot
	c.detectLifecycleEvents()

	for {
		select {
		case <-ticker.C:
			c.detectLifecycleEvents()
		case <-stop:
			return
		}
	}
}

// healthRecoveryWindow bounds how long an unhealthy observation suppresses the
// collector's SERVER_HEALTHY so the reconciler's authoritative recovery event
// is not duplicated. A slow RCON interval gets three ticks of slack.
func (c *Collector) healthRecoveryWindow() time.Duration {
	window := 3 * c.collectorConfig.RCONInterval
	if window < 30*time.Second {
		window = 30 * time.Second
	}
	return window
}

// Compares each servers current health/player state against the previous state
func (c *Collector) detectLifecycleEvents() {
	if c.bus == nil {
		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	servers, err := c.store.ListServers(ctx)
	if err != nil {
		c.log.Debug("Metrics collector lifecycle: failed to list servers: %v", err)
		return
	}

	recoveryWindow := c.healthRecoveryWindow()

	for _, server := range servers {
		if server.ContainerID == "" {
			c.clearLifecycle(server.ID)
			continue
		}

		dockerCli, dockerErr := c.resolveDocker(server.NodeID)
		if dockerErr != nil {
			c.clearLifecycle(server.ID)
			continue
		}
		status, err := dockerCli.GetContainerStatus(ctx, server.ContainerID)
		if err != nil {
			c.clearLifecycle(server.ID)
			continue
		}

		// Container that is fully down forgets its baseline so a later restart reseeds clean
		alive := status == storage.StatusRunning || status == storage.StatusUnhealthy || status == storage.StatusStarting
		if !alive {
			c.clearLifecycle(server.ID)
			continue
		}

		// "Healthy" == docker health check passing (StatusRunning)
		healthy := status == storage.StatusRunning

		// Remember an unhealthy observation from either source. The stored
		// status may already be cleared to running when the collector sees a
		// recovery, so the timestamp, not the current row, decides ownership.
		// A Docker Unhealthy result while the stored status is still Starting
		// or Creating is a boot hiccup: the reconciler deliberately keeps the
		// boot status instead of writing Unhealthy, and it announces
		// SERVER_START rather than SERVER_HEALTHY when the boot completes. So
		// only a stored Unhealthy, or Docker Unhealthy against a stored
		// Running row, is a recovery signal the reconciler will announce.
		now := time.Now()
		unhealthyObserved := server.Status == storage.StatusUnhealthy ||
			(status == storage.StatusUnhealthy && server.Status == storage.StatusRunning)

		prev, seen := c.getLifecycle(server.ID)
		if !seen {
			// First sighting while alive - establish baseline and do not emit.
			next := lifecycleState{
				healthy: healthy,
				players: c.currentRoster(server.ID),
			}
			if unhealthyObserved {
				next.unhealthySeenAt = now
			}
			c.setLifecycle(server.ID, next)
			continue
		}

		next := prev
		unhealthySeenAt := prev.unhealthySeenAt
		if unhealthyObserved {
			unhealthySeenAt = now
		}

		// Health transition - not-healthy -> healthy (initial pass or recovery).
		// A recent unhealthy observation is the reconciler's recovery to
		// announce; only an ordinary transition such as a normal boot is ours.
		if healthy && !prev.healthy {
			if unhealthySeenAt.IsZero() || now.Sub(unhealthySeenAt) >= recoveryWindow {
				c.emit(ctx, v1.TriggeredEventType_TRIGGERED_EVENT_TYPE_SERVER_HEALTHY, server.ID, nil)
			}
		}
		next.healthy = healthy
		next.unhealthySeenAt = unhealthySeenAt

		// Player join/leave - diff the current roster
		if healthy {
			if roster := c.currentRoster(server.ID); roster != nil {
				if prev.players != nil {
					for name := range roster {
						if !prev.players[name] {
							c.emit(ctx, v1.TriggeredEventType_TRIGGERED_EVENT_TYPE_PLAYER_JOIN, server.ID, map[string]any{"player": name})
						}
					}
					for name := range prev.players {
						if !roster[name] {
							c.emit(ctx, v1.TriggeredEventType_TRIGGERED_EVENT_TYPE_PLAYER_LEAVE, server.ID, map[string]any{"player": name})
						}
					}
				}
				next.players = roster
			}
			// roster == nil means the name set is momentarily unknown
		}

		c.setLifecycle(server.ID, next)
	}
}

// Emits a derived lifecycle event on the bus, optionally carrying event data
func (c *Collector) emit(ctx context.Context, t v1.TriggeredEventType, serverID string, data map[string]any) {
	if c.bus == nil {
		return
	}
	c.bus.Emit(ctx, events.Event{Type: t, ServerID: serverID, Data: data})
}

// Returns the set of online player names for a server from latest cached metrics
func (c *Collector) currentRoster(serverID string) map[string]bool {
	m := c.GetMetrics(serverID)
	if m == nil {
		return nil
	}
	if len(m.PlayerSample) < m.PlayersOnline {
		return nil
	}
	set := make(map[string]bool, len(m.PlayerSample))
	for _, name := range m.PlayerSample {
		if name != "" {
			set[name] = true
		}
	}
	return set
}

func (c *Collector) getLifecycle(serverID string) (lifecycleState, bool) {
	c.lifecycleMu.Lock()
	defer c.lifecycleMu.Unlock()
	st, ok := c.lifecycle[serverID]
	return st, ok
}

func (c *Collector) setLifecycle(serverID string, st lifecycleState) {
	c.lifecycleMu.Lock()
	defer c.lifecycleMu.Unlock()
	c.lifecycle[serverID] = st
}

func (c *Collector) clearLifecycle(serverID string) {
	c.lifecycleMu.Lock()
	defer c.lifecycleMu.Unlock()
	delete(c.lifecycle, serverID)
}
