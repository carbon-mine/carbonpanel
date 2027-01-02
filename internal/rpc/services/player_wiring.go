// SPDX-License-Identifier: MPL-2.0
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.

package services

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"carbonmine.dev/panel/internal/command"
	"carbonmine.dev/panel/internal/config"
	storage "carbonmine.dev/panel/internal/db"
	"carbonmine.dev/panel/internal/metrics"
	"carbonmine.dev/panel/internal/nodestorage"
	"carbonmine.dev/panel/internal/platform/logger"
	"carbonmine.dev/panel/internal/playeradapters"
	"carbonmine.dev/panel/internal/playerdata"
	"carbonmine.dev/panel/internal/playerskin"
)

// This file owns the seam between PlayerService's small local ports and the
// concrete adapter packages. Keeping the translation here means neither the
// service nor the adapters depend on each other's package shape.

// adapterEntry owns one adapter per server with a reference count. A retired
// entry is closed only after its in-flight calls finish, so a roster load can
// never tear down a moderation adapter that is mid-mutation.
type adapterEntry struct {
	adapter playeradapters.Adapter
	// ManagementAdapter.Close returns error; a plain Close() assertion would
	// silently match nothing and leak its background WebSocket reader.
	closer  interface{ Close() error }
	info    playeradapters.ServerInfo
	caps    capabilityInfo
	refs    int
	retired bool
}

// negotiatorShim builds adapter inputs from controller configuration. It never
// writes controller state into a world and never logs secrets.
type negotiatorShim struct {
	cfg      *config.Config
	sender   *command.Sender
	mu       sync.Mutex
	entries  map[string]*adapterEntry
	inactive bool
}

func newNegotiatorShim(cfg *config.Config, sender *command.Sender) *negotiatorShim {
	return &negotiatorShim{cfg: cfg, sender: sender, entries: make(map[string]*adapterEntry)}
}

func globalString(cfg *config.Config, key string) string {
	if cfg == nil || cfg.Minecraft.GlobalConfig == nil {
		return ""
	}
	value, _ := cfg.Minecraft.GlobalConfig[key].(string)
	return strings.TrimSpace(value)
}

var errPlayerServiceInactive = errors.New("player service is not running")

func (n *negotiatorShim) Negotiate(ctx context.Context, server *storage.Server, serverCfg *storage.ServerConfig) (playerSource, capabilityInfo, error) {
	info := playeradapters.ServerInfo{
		ServerID:    server.ID,
		NodeID:      server.NodeID,
		ContainerID: server.ContainerID,
		DataPath:    server.DataPath,
		Edition:     globalString(n.cfg, "player_edition"),
		MCVersion:   server.MCVersion,
	}
	if info.Edition == "" {
		info.Edition = "java"
	}
	if serverCfg != nil {
		if serverCfg.EnableRCON != nil {
			info.RCONEnabled = *serverCfg.EnableRCON
		}
		if serverCfg.RCONPort != nil {
			info.RCONPort = *serverCfg.RCONPort
		}
		if serverCfg.RCONPassword != nil {
			info.RCONPassword = *serverCfg.RCONPassword
		}
	}
	// A controller connection is only eligible for its configured server and
	// current node. Unscoped legacy settings cannot identify the intended JVM.
	if n.cfg != nil && server.ID != "" && server.NodeID != "" {
		endpoint, exists := n.cfg.Minecraft.PlayerEndpoints[server.ID]
		if exists && endpoint.NodeID == server.NodeID {
			info.RCONHost = strings.TrimSpace(endpoint.RCONHost)
			info.ManagementURL = strings.TrimSpace(endpoint.ManagementURL)
			info.ManagementSecret = os.Getenv(endpoint.ManagementSecretEnv)
			info.ManagementEnabled = info.ManagementURL != ""
		}
	}
	if info.RCONHost == "" {
		info.RCONEnabled = false
	}

	var exec playeradapters.ExecFunc
	if n.sender != nil {
		sender := n.sender
		exec = func(ctx context.Context, command string) (string, error) {
			return sender.SendCommand(ctx, server.ID, command)
		}
	}
	n.mu.Lock()
	if n.inactive {
		n.mu.Unlock()
		return nil, capabilityInfo{}, errPlayerServiceInactive
	}
	entry := n.entries[server.ID]
	if entry != nil && entry.info != info {
		entry.retired = true
		if entry.refs == 0 {
			defer closeAdapterEntry(entry)
			delete(n.entries, server.ID)
		}
		entry = nil
	}
	if entry == nil {
		adapter, caps, err := playeradapters.Negotiate(ctx, info, exec)
		if err != nil {
			n.mu.Unlock()
			return nil, toCapabilityInfo(caps), err
		}
		var closer interface{ Close() error }
		if candidate, ok := adapter.(interface{ Close() error }); ok {
			closer = candidate
		}
		entry = &adapterEntry{adapter: adapter, closer: closer, info: info, caps: toCapabilityInfo(caps)}
		n.entries[server.ID] = entry
	}
	caps := entry.caps
	n.mu.Unlock()
	return &refCountedSource{shim: n, serverID: server.ID, entry: entry, caps: caps}, caps, nil
}

func toCapabilityInfo(caps playeradapters.CapabilitySet) capabilityInfo {
	unsupported := make([]unsupportedInfo, 0, len(caps.Unsupported))
	for _, item := range caps.Unsupported {
		unsupported = append(unsupported, unsupportedInfo{Name: item.Name, Reason: item.Reason})
	}
	return capabilityInfo{
		Management: caps.Management, RCON: caps.RCON, Exec: caps.Exec,
		ChosenSource: caps.ChosenSource, Detail: caps.Detail, Unsupported: unsupported,
	}
}

func closeAdapterEntry(entry *adapterEntry) {
	if entry.closer != nil {
		_ = entry.closer.Close()
	}
}

func (n *negotiatorShim) release(serverID string, entry *adapterEntry) {
	n.mu.Lock()
	entry.refs--
	closeEntry := entry.retired && entry.refs == 0
	if closeEntry && n.entries[serverID] == entry {
		delete(n.entries, serverID)
	}
	n.mu.Unlock()
	if closeEntry {
		closeAdapterEntry(entry)
	}
}

// refCountedSource leases the adapter selected for this server generation.
// Each method releases after it finishes, so re-negotiation can never close an
// adapter that is still in flight.
type refCountedSource struct {
	shim     *negotiatorShim
	serverID string
	entry    *adapterEntry
	caps     capabilityInfo
}

func (r *refCountedSource) Source() string { return r.caps.ChosenSource }

func (r *refCountedSource) with(fn func(playeradapters.Adapter) error) error {
	r.shim.mu.Lock()
	entry := r.shim.entries[r.serverID]
	if entry == nil || entry != r.entry || entry.retired {
		r.shim.mu.Unlock()
		return fmt.Errorf("player adapter for %s is no longer active", r.serverID)
	}
	entry.refs++
	adapter := entry.adapter
	r.shim.mu.Unlock()
	defer r.shim.release(r.serverID, entry)
	return fn(adapter)
}

func (r *refCountedSource) List(ctx context.Context) ([]observedPlayer, error) {
	var out []observedPlayer
	err := r.with(func(adapter playeradapters.Adapter) error {
		listed, listErr := adapter.List(ctx)
		if listErr != nil {
			return listErr
		}
		out = make([]observedPlayer, 0, len(listed))
		for _, p := range listed {
			out = append(out, observedPlayer{Name: p.Name, UUID: p.UUID})
		}
		return nil
	})
	return out, err
}

func (r *refCountedSource) Kick(ctx context.Context, name, reason string) error {
	return r.with(func(a playeradapters.Adapter) error { return a.Kick(ctx, name, reason) })
}
func (r *refCountedSource) Ban(ctx context.Context, name, reason string) error {
	return r.with(func(a playeradapters.Adapter) error { return a.Ban(ctx, name, reason) })
}
func (r *refCountedSource) Pardon(ctx context.Context, name string) error {
	return r.with(func(a playeradapters.Adapter) error { return a.Pardon(ctx, name) })
}
func (r *refCountedSource) SetOperator(ctx context.Context, name string, level int32, remove bool) error {
	return r.with(func(a playeradapters.Adapter) error { return a.SetOperator(ctx, name, level, remove) })
}
func (r *refCountedSource) SetWhitelist(ctx context.Context, name string, remove bool) error {
	return r.with(func(a playeradapters.Adapter) error { return a.SetWhitelist(ctx, name, remove) })
}

// Close stops any management-protocol background reader this process owns.
// Calls in flight keep their adapter alive until they release it.
func (n *negotiatorShim) Close() {
	n.mu.Lock()
	n.inactive = true
	var idle []*adapterEntry
	for id, entry := range n.entries {
		entry.retired = true
		if entry.refs == 0 {
			idle = append(idle, entry)
			delete(n.entries, id)
		}
	}
	n.mu.Unlock()
	for _, entry := range idle {
		closeAdapterEntry(entry)
	}
}

type skinShim struct {
	dir   string
	cache atomic.Pointer[playerskin.Cache]
}

func (s *skinShim) Get(ctx context.Context, uuid, kind string) (skinAsset, error) {
	cache := s.cache.Load()
	if cache == nil {
		return skinAsset{}, errPlayerServiceInactive
	}
	asset, err := cache.Get(ctx, uuid, kind)
	return convertSkin(asset), err
}

func (s *skinShim) Refresh(ctx context.Context, uuid, kind string) (skinAsset, error) {
	cache := s.cache.Load()
	if cache == nil {
		return skinAsset{}, errPlayerServiceInactive
	}
	asset, err := cache.Refresh(ctx, uuid, kind)
	return convertSkin(asset), err
}

func (s *skinShim) Lookup(ctx context.Context, query string) (identityLookup, error) {
	cache := s.cache.Load()
	if cache == nil {
		return identityLookup{}, errPlayerServiceInactive
	}
	result, err := cache.Lookup(ctx, query)
	return identityLookup{
		Status: string(result.Status),
		UUID:   result.UUID,
		Name:   result.Name,
		Note:   result.Note,
		Source: result.Source,
	}, err
}

func (s *skinShim) Close() { s.cache.Swap(nil).Close() }

func convertSkin(asset playerskin.Asset) skinAsset {
	return skinAsset{
		Data: asset.Data, ContentType: asset.ContentType, FromCache: asset.FromCache,
		Source: asset.Source, Confidence: asset.Confidence, Note: asset.Note,
		ObservedAt: asset.ObservedAt,
	}
}

type deepShim struct{ reader *playerdata.Reader }

func (d deepShim) Read(ctx context.Context, server *storage.Server, uuid, kind string) (deepResult, error) {
	result, err := d.reader.Read(ctx, server, uuid, kind)
	if err != nil {
		return deepResult{}, err
	}
	fields := make([]deepField, 0, len(result.Fields))
	for _, f := range result.Fields {
		fields = append(fields, deepField{
			Name: f.Name, Value: f.Value, Unit: f.Unit, Source: f.Source,
			Confidence: f.Confidence, ConflictNote: f.ConflictNote, ObservedAt: f.ObservedAt,
		})
	}
	return deepResult{Fields: fields, SnapshotNote: result.SnapshotNote}, nil
}

// NewConfiguredPlayerService returns a started service for existing callers.
func NewConfiguredPlayerService(
	store *storage.Store,
	cfg *config.Config,
	sender *command.Sender,
	resolver *nodestorage.Resolver,
	collector *metrics.Collector,
	log *logger.Logger,
	skinDir string,
) *PlayerService {
	service := NewUnstartedConfiguredPlayerService(store, cfg, sender, resolver, collector, log, skinDir)
	service.Start()
	return service
}

// NewUnstartedConfiguredPlayerService wires the adapters without creating the
// cache directory or starting workers. Call Start before serving, then Stop.
func NewUnstartedConfiguredPlayerService(
	store *storage.Store,
	cfg *config.Config,
	sender *command.Sender,
	resolver *nodestorage.Resolver,
	collector *metrics.Collector,
	log *logger.Logger,
	skinDir string,
) *PlayerService {
	service := NewPlayerService(store, log, collector)
	negotiator := newNegotiatorShim(cfg, sender)
	negotiator.inactive = true
	service.SetSourceNegotiator(negotiator)
	service.SetEdition(globalString(cfg, "player_edition"))
	service.SetSkinProvider(&skinShim{dir: skinDir})
	service.SetDeepDataReader(deepShim{reader: playerdata.NewReader(store, resolver)})
	return service
}

// Start activates configured player resources once, before serving requests.
func (s *PlayerService) Start() {
	s.startOnce.Do(func() {
		if skins, ok := s.skins.(*skinShim); ok {
			skins.cache.Store(playerskin.NewCache(skins.dir, 12*time.Hour, nil))
		}
		if negotiator, ok := s.negotiator.(*negotiatorShim); ok {
			negotiator.mu.Lock()
			negotiator.inactive = false
			negotiator.mu.Unlock()
		}
	})
}
