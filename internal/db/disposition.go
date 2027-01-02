// SPDX-License-Identifier: MPL-2.0
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.

package db

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"
)

const (
	DispositionDelete           = "delete"
	DispositionKeepData         = "keep_data"
	DispositionDetach           = "detach"
	DispositionOperatorReleased = "operator_released"

	DispositionPending     = "pending"
	DispositionDataSettled = "data_settled"
	DispositionSettled     = "settled"
)

// dispositionKeeps orders the deletion modes by how much each leaves in place.
var dispositionKeeps = map[string]int{DispositionDelete: 0, DispositionKeepData: 1, DispositionDetach: 2}

// ServerDisposition records what a delete chose to do with a server's
// container and world. It outlives the panel row so a finished delete is
// still accounted for, and an unfinished one can be retried.
type ServerDisposition struct {
	ID          string `gorm:"primaryKey"`
	ServerID    string `gorm:"index"`
	Name        string
	NodeID      string
	ContainerID string
	DataPath    string
	Port        int
	Mode        string
	Phase       string
	CreatedAt   time.Time
	UpdatedAt   time.Time
	// WorldRemoved is written with data_settled: true when the delete found a
	// world at the server's path and removed it. A row from before the field
	// existed reads as false.
	WorldRemoved bool
}

// BeginServerDisposition inserts the disposition, or returns the unfinished
// row for this server so a retry continues the same record. A pending row
// takes the mode of the retry. After manual lock release, the fenced row is
// settled as operator_released; only an explicit choice can create a new row.
// Once the world outcome is recorded, a retry can only make the row keep more:
// delete can become keep_data or detach, and keep_data can become detach,
// never the other way.
func (s *Store) BeginServerDisposition(ctx context.Context, row *ServerDisposition) (*ServerDisposition, error) {
	if row == nil || row.ServerID == "" || row.Mode == "" {
		return nil, errors.New("disposition requires a server and a mode")
	}
	var existing ServerDisposition
	err := s.db.WithContext(ctx).
		Where("server_id = ? AND phase <> ?", row.ServerID, DispositionSettled).
		Order("created_at desc").
		First(&existing).Error
	if err == nil {
		// Unknown phases have no valid outcome transition. Refuse before
		// reusing the choice or removing any container or world.
		if existing.Phase != DispositionPending && existing.Phase != DispositionDataSettled {
			return nil, errors.New("unsupported server disposition phase")
		}
		existing.Name = row.Name
		existing.NodeID = row.NodeID
		existing.ContainerID = row.ContainerID
		existing.DataPath = row.DataPath
		existing.Port = row.Port
		if existing.Phase != DispositionDataSettled || dispositionKeeps[row.Mode] > dispositionKeeps[existing.Mode] {
			existing.Mode = row.Mode
		}
		existing.UpdatedAt = time.Now().UTC()
		if err := s.db.WithContext(ctx).Save(&existing).Error; err != nil {
			return nil, err
		}
		return &existing, nil
	}
	if !errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, err
	}
	row.ID = uuid.NewString()
	row.Phase = DispositionPending
	row.CreatedAt = time.Now().UTC()
	row.UpdatedAt = row.CreatedAt
	if err := s.db.WithContext(ctx).Create(row).Error; err != nil {
		return nil, err
	}
	return row, nil
}

// LockDeleteDispositionClaim starts the delete-claim transaction as a writer
// before it reads the journal or current disposition. In WAL mode a deferred
// transaction that reads first can lose its snapshot upgrade to a concurrent
// commit and fail with SQLITE_BUSY_SNAPSHOT ("database is locked"), which
// busy_timeout does not retry. The UPDATE changes nothing and zero rows is
// normal when an explicit delete records the first unfinished row for a server.
func (s *Store) LockDeleteDispositionClaim(ctx context.Context, serverID string) error {
	return s.db.WithContext(ctx).Model(&ServerDisposition{}).
		Where("server_id = ? AND phase <> ?", serverID, DispositionSettled).
		UpdateColumn("server_id", gorm.Expr("server_id")).Error
}

func (s *Store) SetServerDispositionPhase(ctx context.Context, id, phase string) error {
	if id == "" || phase == "" {
		return errors.New("disposition id and phase are required")
	}
	res := s.db.WithContext(ctx).Model(&ServerDisposition{}).Where("id = ?", id).
		Updates(map[string]any{"phase": phase, "updated_at": time.Now().UTC()})
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected != 1 {
		return errors.New("disposition not found")
	}
	return nil
}

// RecordServerDispositionData moves the row to data_settled and stores, in
// the same write, whether the delete removed the world.
func (s *Store) RecordServerDispositionData(ctx context.Context, id string, worldRemoved bool) error {
	res := s.db.WithContext(ctx).Model(&ServerDisposition{}).Where("id = ?", id).
		Updates(map[string]any{"phase": DispositionDataSettled, "world_removed": worldRemoved})
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected != 1 {
		return errors.New("disposition not found")
	}
	return nil
}

// RecordServerDispositionDataIfOwned moves a pending row to data_settled only
// while the recorded delete operation still owns the server lock.
func (s *Store) RecordServerDispositionDataIfOwned(ctx context.Context, id, serverID, operationID string, worldRemoved bool) error {
	if id == "" || serverID == "" || operationID == "" {
		return errors.New("disposition, server and operation are required")
	}
	res := s.db.WithContext(ctx).Model(&ServerDisposition{}).
		Where("id = ? AND server_id = ? AND phase = ?", id, serverID, DispositionPending).
		Where(`EXISTS (
			SELECT 1 FROM server_operations
			WHERE server_operations.id = ?
				AND server_operations.server_id = server_dispositions.server_id
				AND server_operations.active_server = server_dispositions.server_id
				AND server_operations.kind = ?
				AND server_operations.phase = ?
		)`, operationID, "delete", ServerOperationExecuting).
		Updates(map[string]any{"phase": DispositionDataSettled, "world_removed": worldRemoved, "updated_at": time.Now().UTC()})
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected != 1 {
		return errors.New("disposition no longer owned by active delete")
	}
	return nil
}

// SetServerDispositionSettledIfOwned settles a data_settled row only while the
// recorded delete operation still owns the server lock.
func (s *Store) SetServerDispositionSettledIfOwned(ctx context.Context, id, serverID, operationID string) error {
	if id == "" || serverID == "" || operationID == "" {
		return errors.New("disposition, server and operation are required")
	}
	res := s.db.WithContext(ctx).Model(&ServerDisposition{}).
		Where("id = ? AND server_id = ? AND phase = ?", id, serverID, DispositionDataSettled).
		Where(`EXISTS (
			SELECT 1 FROM server_operations
			WHERE server_operations.id = ?
				AND server_operations.server_id = server_dispositions.server_id
				AND server_operations.active_server = server_dispositions.server_id
				AND server_operations.kind = ?
				AND server_operations.phase = ?
		)`, operationID, "delete", ServerOperationExecuting).
		Updates(map[string]any{"phase": DispositionSettled, "updated_at": time.Now().UTC()})
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected != 1 {
		return errors.New("disposition no longer owned by active delete")
	}
	return nil
}

// ListServersForStartup returns candidates for boot auto-start and routing.
// A delete that settled its data already removed its container and route,
// even when row deletion failed. Detach leaves the runtime in place.
func (s *Store) ListServersForStartup(ctx context.Context) ([]*Server, error) {
	removed := s.dataSettledServerRemovals().Where("server_dispositions.server_id = servers.id")
	var servers []*Server
	if err := s.db.WithContext(ctx).Where("NOT EXISTS (?)", removed).Order("created_at DESC").Find(&servers).Error; err != nil {
		return nil, err
	}
	return servers, nil
}

// HasDataSettledServerRemoval reports whether an unfinished disposition
// already removed the runtime and only needs to finish deleting the row.
func (s *Store) HasDataSettledServerRemoval(ctx context.Context, serverID string) (bool, error) {
	removed := s.dataSettledServerRemovals().Where("server_id = ?", serverID)
	var exists bool
	err := s.db.WithContext(ctx).Raw("SELECT EXISTS (?)", removed).Scan(&exists).Error
	return exists, err
}

func (s *Store) dataSettledServerRemovals() *gorm.DB {
	return s.db.Model(&ServerDisposition{}).Select("1").
		Where("phase = ? AND mode IN ?", DispositionDataSettled, []string{DispositionDelete, DispositionKeepData})
}

func (s *Store) ListUnsettledDispositions(ctx context.Context) ([]ServerDisposition, error) {
	var rows []ServerDisposition
	err := s.db.WithContext(ctx).Where("phase <> ?", DispositionSettled).Order("created_at asc").Find(&rows).Error
	return rows, err
}

func (s *Store) LatestServerDisposition(ctx context.Context, serverID string) (*ServerDisposition, error) {
	var row ServerDisposition
	err := s.db.WithContext(ctx).Where("server_id = ?", serverID).Order("created_at desc").First(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &row, nil
}
