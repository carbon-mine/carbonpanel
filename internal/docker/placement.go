// SPDX-License-Identifier: MPL-2.0
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.

package docker

import (
	"context"
	"fmt"
	"sort"
	"sync/atomic"

	models "carbonmine.dev/panel/internal/db"
)

// PlacementStrategy specifies which algorithm to use when assigning a container to a node.
type PlacementStrategy string

const (
	StrategyLeastMemory  PlacementStrategy = "least_memory"
	StrategyLeastServers PlacementStrategy = "least_servers"
	StrategyRoundRobin   PlacementStrategy = "round_robin"
)

// PlacementStore defines the DB interface required by PlacementEngine
type PlacementStore interface {
	ListNodesWithStats(ctx context.Context) ([]*models.Node, error)
	ListNodes(ctx context.Context) ([]*models.Node, error)
	GetNodeStats(ctx context.Context, nodeID string) (allocatedMemMB int64, serverCount int, runningCount int, err error)
}

// PlacementEngine makes server placement decisions across Docker nodes.
type PlacementEngine struct {
	store PlacementStore
	rrIdx uint64
}

// NewPlacementEngine constructs a new PlacementEngine.
func NewPlacementEngine(store PlacementStore) *PlacementEngine {
	return &PlacementEngine{
		store: store,
	}
}

// PlacementRequest is the resource reservation admission checks against. The
// configured memory/disk limits are the container's limits, not its observed
// usage: world data is bind-mounted, so its configured cap must be reserved up
// front or placement can over-commit the node. Sidecar and backup values cover
// processes and staging space that live outside the game container's own cap.
type PlacementRequest struct {
	MemoryMB        int64
	DiskMB          int64
	SidecarMemoryMB int64
	SidecarDiskMB   int64
	BackupDiskMB    int64
}

func nonNegativeMB(v int64) int64 {
	if v < 0 {
		return 0
	}
	return v
}

// TotalMemoryMB is the container limit plus sidecar memory overhead.
func (r PlacementRequest) TotalMemoryMB() int64 {
	return nonNegativeMB(r.MemoryMB) + nonNegativeMB(r.SidecarMemoryMB)
}

// TotalDiskMB is the container's writable-layer/world cap plus sidecar and
// backup staging overhead.
func (r PlacementRequest) TotalDiskMB() int64 {
	return nonNegativeMB(r.DiskMB) + nonNegativeMB(r.SidecarDiskMB) + nonNegativeMB(r.BackupDiskMB)
}

// SelectNode selects the best eligible Docker node based on strategy, required
// memory, and limits. It keeps the pre-disk-cap contract for callers that do
// not model disk reservations.
func (e *PlacementEngine) SelectNode(ctx context.Context, strategy PlacementStrategy, reqMemoryMB int64) (*models.Node, error) {
	return e.SelectNodeForRequest(ctx, strategy, PlacementRequest{MemoryMB: reqMemoryMB})
}

// SelectNodeForRequest selects the best eligible Docker node for the full
// configured reservation (memory, disk, sidecars, backup staging).
func (e *PlacementEngine) SelectNodeForRequest(ctx context.Context, strategy PlacementStrategy, req PlacementRequest) (*models.Node, error) {
	if e.store == nil {
		return nil, fmt.Errorf("placement store is nil")
	}

	nodes, err := e.store.ListNodesWithStats(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to query nodes: %w", err)
	}

	if len(nodes) == 0 {
		return nil, fmt.Errorf("no nodes registered in the system")
	}

	// Filter healthy, enabled nodes with sufficient capacity.
	eligible := FilterEligibleNodesForRequest(nodes, req)
	if len(eligible) == 0 {
		return nil, fmt.Errorf("no eligible nodes available (online, enabled, and within capacity limits; request needs %d MB memory and %d MB disk, including sidecar and backup overhead)", req.TotalMemoryMB(), req.TotalDiskMB())
	}

	switch strategy {
	case StrategyLeastServers:
		return SelectLeastServers(eligible), nil
	case StrategyRoundRobin:
		return e.SelectRoundRobin(eligible), nil
	case StrategyLeastMemory:
		fallthrough
	default:
		return SelectLeastMemory(eligible), nil
	}
}

// FilterEligibleNodes filters nodes that are enabled, online, and within memory
// & server capacity limits. It preserves the memory-only admission contract.
func FilterEligibleNodes(nodes []*models.Node, reqMemoryMB int64) []*models.Node {
	return FilterEligibleNodesForRequest(nodes, PlacementRequest{MemoryMB: reqMemoryMB})
}

// FilterEligibleNodesForRequest filters nodes that are enabled, online, and
// within memory, disk and server capacity limits. A zero memory/server limit
// means unlimited, matching the existing MaxMemoryMB/MaxServers semantics. A
// disk-reserving request requires a known node disk capacity: an unmeasured
// node is not admitted rather than guessed as unlimited.
func FilterEligibleNodesForRequest(nodes []*models.Node, req PlacementRequest) []*models.Node {
	reqMemoryMB := req.TotalMemoryMB()
	reqDiskMB := req.TotalDiskMB()
	var eligible []*models.Node
	for _, n := range nodes {
		if !n.Enabled {
			continue
		}
		if n.Status != models.NodeStatusOnline {
			continue
		}
		// Check server instance capacity
		if n.MaxServers > 0 && n.ServerCount >= n.MaxServers {
			continue
		}
		// Check memory capacity
		if n.MaxMemoryMB > 0 {
			if n.AllocatedMemoryMB >= n.MaxMemoryMB {
				continue
			}
			if reqMemoryMB > 0 && n.AllocatedMemoryMB+reqMemoryMB > n.MaxMemoryMB {
				continue
			}
		}
		// Check disk capacity. AllocatedDiskMB is already-committed server data
		// (configured cap or measured use, doubled for staging); the request is
		// the configured cap plus overhead, so a bind-mounted world cannot grow
		// past the reservation without admission refusing it.
		if reqDiskMB > 0 {
			if n.MaxDiskMB <= 0 {
				continue
			}
			if n.AllocatedDiskMB >= n.MaxDiskMB {
				continue
			}
			if n.AllocatedDiskMB+reqDiskMB > n.MaxDiskMB {
				continue
			}
		}
		eligible = append(eligible, n)
	}
	return eligible
}

// SelectLeastMemory chooses the node with the minimum allocated memory.
func SelectLeastMemory(eligible []*models.Node) *models.Node {
	if len(eligible) == 0 {
		return nil
	}
	best := eligible[0]
	for _, n := range eligible[1:] {
		if n.AllocatedMemoryMB < best.AllocatedMemoryMB {
			best = n
		} else if n.AllocatedMemoryMB == best.AllocatedMemoryMB {
			// Tie break: least total servers, then lowest ID
			if n.ServerCount < best.ServerCount {
				best = n
			} else if n.ServerCount == best.ServerCount && n.ID < best.ID {
				best = n
			}
		}
	}
	return best
}

// SelectLeastServers chooses the node with the fewest running instances.
func SelectLeastServers(eligible []*models.Node) *models.Node {
	if len(eligible) == 0 {
		return nil
	}
	best := eligible[0]
	for _, n := range eligible[1:] {
		if n.RunningCount < best.RunningCount {
			best = n
		} else if n.RunningCount == best.RunningCount {
			// Tie break: least total servers, then least memory, then lowest ID
			if n.ServerCount < best.ServerCount {
				best = n
			} else if n.ServerCount == best.ServerCount && n.AllocatedMemoryMB < best.AllocatedMemoryMB {
				best = n
			} else if n.ServerCount == best.ServerCount && n.AllocatedMemoryMB == best.AllocatedMemoryMB && n.ID < best.ID {
				best = n
			}
		}
	}
	return best
}

// SelectRoundRobin distributes placements in round-robin order across eligible nodes.
func (e *PlacementEngine) SelectRoundRobin(eligible []*models.Node) *models.Node {
	if len(eligible) == 0 {
		return nil
	}
	// Sort deterministically by ID
	nodes := make([]*models.Node, len(eligible))
	copy(nodes, eligible)
	sort.Slice(nodes, func(i, j int) bool {
		return nodes[i].ID < nodes[j].ID
	})

	idx := atomic.AddUint64(&e.rrIdx, 1) - 1
	return nodes[idx%uint64(len(nodes))]
}
