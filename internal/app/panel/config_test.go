// SPDX-License-Identifier: MPL-2.0
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.

package panel

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"carbonmine.dev/panel/internal/config"
	"carbonmine.dev/panel/internal/platform/logger"
)

func TestConfigureCLIExits(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "missing.yaml")
	for _, tc := range []struct {
		name string
		args []string
		code int
	}{
		{"help", []string{"-help"}, 0},
		{"unknown flag", []string{"-unknown"}, 2},
		{"version before config", []string{"-version", "-config", missing}, 0},
		{"maintenance requires explicit config to exist", []string{"-config", missing, "-operations", "list"}, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var life lifecycle
			defer life.close()
			boot, code := configure(t.Context(), &life, tc.args)
			if boot != nil || code != tc.code {
				t.Fatalf("configure returned bootstrap=%t, exit=%d; want no bootstrap, exit=%d", boot != nil, code, tc.code)
			}
		})
	}
}

func TestOpenResourcesUnwindsStoreOnInstallationIdentityFailure(t *testing.T) {
	dir := t.TempDir()
	identity := filepath.Join(dir, "installation-id")
	if err := os.WriteFile(identity, []byte("malformed"), 0o600); err != nil {
		t.Fatal(err)
	}
	boot := &bootstrap{
		cfg: &config.Config{
			Database: config.DatabaseConfig{Path: filepath.Join(dir, "panel.db"), AutoMigrate: true},
			Storage:  config.StorageConfig{DataDir: dir},
		},
		log: logger.New(),
	}
	var life lifecycle
	defer life.close()
	err := boot.openResources(t.Context(), &life, commandOptions{})
	if err == nil || !strings.Contains(err.Error(), "installation identity") || boot.dockerClient != nil {
		t.Fatalf("expected identity failure before Docker acquisition, got %v", err)
	}
	if boot.store == nil {
		t.Fatal("startup did not acquire the database before failing")
	}
	db, err := boot.store.DB().DB()
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Ping(); err != nil {
		t.Fatalf("database not open before unwind: %v", err)
	}
	life.close()
	if err := db.Ping(); err == nil {
		_ = db.Close()
		t.Fatal("database still open after startup failure unwind")
	}
	if got, err := os.ReadFile(identity); err != nil || string(got) != "malformed" {
		t.Fatalf("startup changed the existing identity: %q, %v", got, err)
	}
}
