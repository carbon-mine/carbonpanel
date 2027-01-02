// SPDX-License-Identifier: MPL-2.0
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.

package nodecontrol

import (
	"fmt"
	"strings"
	"testing"

	"carbonmine.dev/panel/internal/config"
	storage "carbonmine.dev/panel/internal/db"
)

func newTestStore(t *testing.T) *storage.Store {
	t.Helper()
	// A plain ":memory:" DSN gives every pooled connection its own,
	// separate empty database, and MaxConnections:1 deadlocks
	// database/sql's pool wait once the casbin gorm-adapter (used by
	// rbac.NewEnforcer/SeedDefaultPolicies) needs a second connection while
	// the first is still checked out. A uniquely-named shared-cache DSN
	// gives every connection in the pool the same in-memory database while
	// keeping each test isolated from the others.
	dbName := strings.NewReplacer("/", "_", " ", "_").Replace(t.Name())
	cfg := &config.Config{
		Database: config.DatabaseConfig{
			Path:           fmt.Sprintf("file:%s?mode=memory&cache=shared", dbName),
			AutoMigrate:    true,
			MaxConnections: 5,
		},
	}
	store, err := storage.NewSQLiteStore(cfg)
	if err != nil {
		t.Fatalf("failed to create sqlite store: %v", err)
	}
	if err := store.Migrate(); err != nil {
		t.Fatalf("failed to run migrations: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store
}
