// SPDX-License-Identifier: MPL-2.0
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.

package db

import (
	"strings"
	"testing"

	"carbonmine.dev/panel/internal/config"
)

func TestMigrationFailureReleasesDatabase(t *testing.T) {
	// A named in-memory database survives until its last connection closes.
	// A leaked startup handle therefore preserves the conflicting view.
	t.Chdir(t.TempDir())
	var cfg config.Config
	cfg.Database.Path = "file:" + t.Name() + "?mode=memory&cache=shared"
	seed, err := NewSQLiteStore(&cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := seed.DB().Exec("CREATE VIEW servers AS SELECT 1 AS id").Error; err != nil {
		_ = seed.Close()
		t.Fatal(err)
	}
	cfg.Database.AutoMigrate = true
	candidate, err := NewSQLiteStore(&cfg)
	if err := seed.Close(); err != nil {
		t.Fatal(err)
	}
	if candidate != nil {
		_ = candidate.Close()
		t.Fatal("conflicting schema accepted")
	}
	if err == nil || !strings.Contains(err.Error(), "schema migration failed") {
		t.Fatalf("expected schema refusal, got %v", err)
	}
	recovered, err := NewSQLiteStore(&cfg)
	if err != nil {
		t.Fatalf("failed migration retained a database connection: %v", err)
	}
	if err := recovered.Close(); err != nil {
		t.Fatal(err)
	}
}
