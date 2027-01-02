// SPDX-License-Identifier: MPL-2.0
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.

package services

import (
	"testing"

	storage "carbonmine.dev/panel/internal/db"
)

func TestLoaderPinForUpdateClearsAcrossLoaderFamilies(t *testing.T) {
	pin := func(value string) *string { return &value }
	cases := []struct {
		name         string
		current      storage.ModLoader
		currentPin   string
		destination  storage.ModLoader
		requested    *string
		want         string
		wantRejected bool
	}{
		{
			name:    "pin-capable to another pin-capable loader clears an omitted pin",
			current: storage.ModLoaderFabric, currentPin: "0.16.10",
			destination: storage.ModLoaderForge,
			want:        "",
		},
		{
			name:    "pin-capable to a pin-free loader clears an omitted pin",
			current: storage.ModLoaderFabric, currentPin: "0.16.10",
			destination: storage.ModLoaderPaper,
			want:        "",
		},
		{
			name:    "pin-free to a pin-capable loader stays unpinned",
			current: storage.ModLoaderPaper, currentPin: "",
			destination: storage.ModLoaderFabric,
			want:        "",
		},
		{
			name:    "switching back does not resurrect the old family's pin",
			current: storage.ModLoaderForge, currentPin: "",
			destination: storage.ModLoaderFabric,
			want:        "",
		},
		{
			name:    "an explicit destination pin replaces the old family's pin",
			current: storage.ModLoaderFabric, currentPin: "0.16.10",
			destination: storage.ModLoaderForge, requested: pin("54.0.1"),
			want: "54.0.1",
		},
		{
			name:    "an explicit latest clears the pin",
			current: storage.ModLoaderFabric, currentPin: "0.16.10",
			destination: storage.ModLoaderForge, requested: pin("latest"),
			want: "",
		},
		{
			name:    "an unchanged loader preserves an omitted pin",
			current: storage.ModLoaderFabric, currentPin: "0.16.10",
			destination: storage.ModLoaderFabric,
			want:        "0.16.10",
		},
		{
			name:    "an explicit pin on an unchanged loader is validated",
			current: storage.ModLoaderFabric, currentPin: "0.16.10",
			destination: storage.ModLoaderFabric, requested: pin("0.16.9"),
			want: "0.16.9",
		},
		{
			name:    "an explicit pin on a pin-free destination is refused",
			current: storage.ModLoaderFabric, currentPin: "0.16.10",
			destination: storage.ModLoaderPaper, requested: pin("0.16.10"),
			wantRejected: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := loaderPinForUpdate(tc.current, tc.currentPin, tc.destination, tc.requested)
			if tc.wantRejected {
				if err == nil {
					t.Fatalf("loaderPinForUpdate() accepted an unsupported pin")
				}
				return
			}
			if err != nil {
				t.Fatalf("loaderPinForUpdate(): %v", err)
			}
			if got != tc.want {
				t.Fatalf("loaderPinForUpdate() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestValidateLoaderVersionAcceptsPublishedShapes(t *testing.T) {
	cases := map[string]string{
		"21.1.84": "21.1.84", // NeoForge
		"54.0.1":  "54.0.1",  // Forge
		"0.16.10": "0.16.10", // Fabric
		"0.26.1":  "0.26.1",  // Quilt
	}
	for raw, want := range cases {
		got, err := validateLoaderVersion(storage.ModLoaderNeoForge, raw)
		if err != nil {
			t.Errorf("validateLoaderVersion(%q): %v", raw, err)
			continue
		}
		if got != want {
			t.Errorf("validateLoaderVersion(%q) = %q, want %q", raw, got, want)
		}
	}
}

func TestValidateLoaderVersionTreatsEmptyAndLatestAsUnpinned(t *testing.T) {
	// An unpinned server has to stay unpinned: storing "latest" would freeze it
	// at whatever that meant on the day it was created.
	for _, raw := range []string{"", "   ", "latest", "LATEST"} {
		got, err := validateLoaderVersion(storage.ModLoaderNeoForge, raw)
		if err != nil {
			t.Errorf("validateLoaderVersion(%q): %v", raw, err)
		}
		if got != "" {
			t.Errorf("validateLoaderVersion(%q) = %q, want empty", raw, got)
		}
	}
}

func TestValidateLoaderVersionRejectsLoadersThatCannotPin(t *testing.T) {
	for _, loader := range []storage.ModLoader{
		storage.ModLoaderVanilla,
		storage.ModLoaderPaper,
		storage.ModLoaderSpigot,
	} {
		if _, err := validateLoaderVersion(loader, "21.1.84"); err == nil {
			t.Errorf("%s accepted a loader version it will silently ignore", loader)
		}
	}
}

func TestValidateLoaderVersionRejectsEnvInjection(t *testing.T) {
	// The value ends up in a container env var, so anything that could smuggle
	// another variable must be refused rather than quoted and hoped for.
	for _, raw := range []string{
		"21.1.84\nADMIN_TOKEN=steal",
		"21.1.84 FOO=bar",
		"../../etc/passwd",
		"$(id)",
		strings_Repeat("9", 200),
	} {
		if _, err := validateLoaderVersion(storage.ModLoaderNeoForge, raw); err == nil {
			t.Errorf("validateLoaderVersion(%q) accepted an unsafe value", raw)
		}
	}
}

func strings_Repeat(s string, n int) string {
	out := make([]byte, 0, len(s)*n)
	for i := 0; i < n; i++ {
		out = append(out, s...)
	}
	return string(out)
}
