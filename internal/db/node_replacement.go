// SPDX-License-Identifier: MPL-2.0
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.

package db

import (
	"context"
	"errors"
	"strings"

	"github.com/athNdev/carbon-panel/internal/nodestorage"
)

var ErrUnsafeReplacement = errors.New("replacement requires a disabled, unused legacy remote node and an unclaimed daemon")

// CheckDaemonReplacement excludes ownership that can outlive a server row.
// Repeat these checks under the node writer lock before changing the pin.
func (s *Store) CheckDaemonReplacement(ctx context.Context, node *Node, candidate string) error {
	if node.IsLocal || nodestorage.IsLegacyLocalNodeID(node.ID) || node.Enabled ||
		node.Transport != NodeTransportLegacy || node.EnrollmentState != NodeEnrollmentStateLegacy ||
		node.EnrollmentID != "" || node.CredentialGeneration != 0 || node.TLSSkipVerify ||
		strings.TrimSpace(node.DaemonID) == "" || strings.TrimSpace(node.Host) == "" ||
		strings.HasPrefix(node.Host, NodeAgentEndpointPrefix) || node.EndpointGeneration < 1 || node.CreatedAt.IsZero() {
		return ErrUnsafeReplacement
	}
	// Migration rows hold the source node. The destination can be opaque on
	// older rows, so defer replacement until active migrations settle.
	var busy bool
	err := s.db.WithContext(ctx).Raw(`SELECT
  EXISTS (SELECT 1 FROM servers WHERE node_id = ?) OR
  EXISTS (SELECT 1 FROM modules WHERE node_id = ?) OR
  EXISTS (SELECT 1 FROM backend_port_leases WHERE node_id = ?) OR
  EXISTS (SELECT 1 FROM server_operations WHERE (node_id = ? OR kind = 'migrate') AND active_server IS NOT NULL) OR
  EXISTS (SELECT 1 FROM server_dispositions WHERE node_id = ? AND (COALESCE(phase, '') != ? OR COALESCE(mode, '') != ?)) OR
  EXISTS (SELECT 1 FROM archive_imports WHERE node_id = ? AND COALESCE(phase, '') != ?) OR
  EXISTS (SELECT 1 FROM world_bindings WHERE node_id = ?) OR
  EXISTS (SELECT 1 FROM world_revisions WHERE node_id = ?) OR
  EXISTS (SELECT 1 FROM nodes WHERE daemon_id = ? AND daemon_id != '')`,
		node.ID, node.ID, node.ID, node.ID, node.ID, DispositionSettled, DispositionDelete,
		node.ID, ArchiveImportCommitted, node.ID, node.ID, candidate).Scan(&busy).Error
	if err != nil {
		return err
	}
	if busy {
		return ErrUnsafeReplacement
	}
	return nil
}

// ReplaceNodeDaemon checks the observed binding under the same writer lock
// used for node edits. The activity write must succeed in this transaction.
func (s *Store) ReplaceNodeDaemon(ctx context.Context, observed *Node, candidate string, audit func(*Store) error) error {
	if strings.TrimSpace(candidate) == "" || candidate == observed.DaemonID || audit == nil {
		return ErrUnsafeReplacement
	}
	return s.Transaction(ctx, func(tx *Store) error {
		current, err := tx.lockNode(ctx, observed.ID)
		if err != nil {
			return err
		}
		if !current.CreatedAt.Equal(observed.CreatedAt) || current.Name != observed.Name ||
			current.EndpointGeneration != observed.EndpointGeneration || current.DaemonID != observed.DaemonID ||
			!current.SameEndpoint(observed) {
			return ErrNodeUpdateConflict
		}
		if err := tx.CheckDaemonReplacement(ctx, current, candidate); err != nil {
			return err
		}
		result := tx.db.Model(current).Updates(map[string]any{
			"daemon_id": candidate, "endpoint_generation": current.EndpointGeneration + 1,
			"status": NodeStatusOffline, "last_heartbeat": nil,
		})
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected != 1 {
			return ErrNodeUpdateConflict
		}
		return audit(tx)
	})
}
