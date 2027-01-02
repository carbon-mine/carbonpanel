// SPDX-License-Identifier: MPL-2.0
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.

package runtimecontract

import (
	"errors"
	"strings"
	"testing"

	"carbonmine.dev/panel/internal/integration/runtimeprofile"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/mount"
)

// RunContract executes the shared runtime and storage fixture suite through
// describe. Each caller passes its own describe function so the same cases
// cover every implementation.
func RunContract(t *testing.T, describe func(runtimeprofile.RuntimeSpec) runtimeprofile.RuntimeProfile) {
	t.Helper()
	for _, tc := range contractCases() {
		t.Run(tc.name, func(t *testing.T) {
			spec := defaultContractSpec()
			if tc.mutate != nil {
				tc.mutate(&spec)
			}
			profile := describe(spec)
			err := runtimeprofile.PreflightProfile(profile)
			if tc.fatal {
				if !profile.Fatal() {
					t.Fatalf("expected a fatal profile, issues %v", issueCodes(profile))
				}
				if !errors.Is(err, runtimeprofile.ErrRuntimeIncompatible) {
					t.Fatalf("runtimeprofile.PreflightProfile() = %v, want runtimeprofile.ErrRuntimeIncompatible", err)
				}
			} else if err != nil || profile.Fatal() {
				t.Fatalf("runtimeprofile.PreflightProfile() = %v, issues %v", err, issueCodes(profile))
			}
			for _, code := range tc.codes {
				if !hasIssueCode(profile, code) {
					t.Fatalf("missing %s in %v", code, issueCodes(profile))
				}
				if tc.fatal && (err == nil || !strings.Contains(err.Error(), string(code))) {
					t.Fatalf("error %v does not name %s", err, code)
				}
			}
			if tc.check != nil {
				tc.check(t, profile)
			}
		})
	}
}

type contractCase struct {
	name   string
	mutate func(*runtimeprofile.RuntimeSpec)
	fatal  bool
	codes  []runtimeprofile.RuntimeIssueCode
	check  func(*testing.T, runtimeprofile.RuntimeProfile)
}

func contractCases() []contractCase {
	return []contractCase{
		{
			name: "effective minecraft config",
			check: func(t *testing.T, profile runtimeprofile.RuntimeProfile) {
				t.Helper()
				if !profile.ReadOnlyRootfs || !profile.NoNewPrivileges || !profile.DataWritable {
					t.Fatalf("effective config = read-only %t nnp %t data writable %t", profile.ReadOnlyRootfs, profile.NoNewPrivileges, profile.DataWritable)
				}
				if profile.Limits.WorldDiskEnforced {
					t.Fatal("WorldDiskEnforced = true, want false")
				}
				if profile.Limits.MemoryBytes == 0 || profile.Limits.PidsLimit == 0 {
					t.Fatalf("limits = memory %d pids %d", profile.Limits.MemoryBytes, profile.Limits.PidsLimit)
				}
			},
			codes: []runtimeprofile.RuntimeIssueCode{runtimeprofile.RuntimeIssueImageUnpinned},
		},
		{
			// B-09: the resolved digest is recorded for every image; strict
			// mode is opt-in and must refuse a moving tag at preflight.
			name: "strict digest mode refuses a moving tag",
			mutate: func(spec *runtimeprofile.RuntimeSpec) {
				spec.RequirePinnedImage = true
			},
			fatal: true,
			codes: []runtimeprofile.RuntimeIssueCode{runtimeprofile.RuntimeIssueImageUnpinnedStrict},
		},
		{
			name: "image bootstrap without nsswitch skip",
			mutate: func(spec *runtimeprofile.RuntimeSpec) {
				spec.Config.Env = nil
			},
			fatal: true,
			codes: []runtimeprofile.RuntimeIssueCode{runtimeprofile.RuntimeIssueRootfsReadOnlyNsswitch},
		},
		{
			name: "bootstrap capabilities removed",
			mutate: func(spec *runtimeprofile.RuntimeSpec) {
				spec.HostConfig.CapAdd = nil
			},
			fatal: true,
			codes: []runtimeprofile.RuntimeIssueCode{runtimeprofile.RuntimeIssueBootstrapCapabilitiesMissing},
		},
		{
			name: "missing world mount",
			mutate: func(spec *runtimeprofile.RuntimeSpec) {
				spec.HostConfig.Mounts = nil
			},
			fatal: true,
			codes: []runtimeprofile.RuntimeIssueCode{runtimeprofile.RuntimeIssueDataMountMissing},
		},
		{
			name: "read-only world mount",
			mutate: func(spec *runtimeprofile.RuntimeSpec) {
				spec.HostConfig.Mounts[0].ReadOnly = true
			},
			fatal: true,
			codes: []runtimeprofile.RuntimeIssueCode{runtimeprofile.RuntimeIssueDataMountReadOnly},
		},
		{
			name: "world owner mismatch",
			mutate: func(spec *runtimeprofile.RuntimeSpec) {
				spec.Config.User = "1000:1000"
				uid := 0
				spec.DataOwnerUID = &uid
			},
			fatal: true,
			codes: []runtimeprofile.RuntimeIssueCode{runtimeprofile.RuntimeIssueDataOwnerMismatch},
		},
		{
			name: "writable layer cap is not a world quota",
			mutate: func(spec *runtimeprofile.RuntimeSpec) {
				spec.WritableLayerMB = 1024
				spec.HostConfig.StorageOpt = map[string]string{"size": "1024M"}
			},
			codes: []runtimeprofile.RuntimeIssueCode{runtimeprofile.RuntimeIssueStorageQuotaIsNotAWorldQuota},
			check: func(t *testing.T, profile runtimeprofile.RuntimeProfile) {
				t.Helper()
				if profile.Limits.WorldDiskEnforced {
					t.Fatal("storage-opt size set WorldDiskEnforced")
				}
				if profile.Limits.RequestedWritableLayerMB != 1024 {
					t.Fatalf("RequestedWritableLayerMB = %d", profile.Limits.RequestedWritableLayerMB)
				}
			},
		},
		{
			name: "measured world meets admission quota",
			mutate: func(spec *runtimeprofile.RuntimeSpec) {
				spec.WorldQuotaMB = 1
				spec.WorldBytesKnown = true
				spec.WorldBytes = 2 << 20
			},
			fatal: true,
			codes: []runtimeprofile.RuntimeIssueCode{runtimeprofile.RuntimeIssueWorldQuotaExceeded},
			check: func(t *testing.T, profile runtimeprofile.RuntimeProfile) {
				t.Helper()
				if profile.Limits.WorldDiskEnforced {
					t.Fatal("world admission set WorldDiskEnforced")
				}
			},
		},
		{
			name: "world quota unmeasured",
			mutate: func(spec *runtimeprofile.RuntimeSpec) {
				spec.WorldQuotaMB = 1
			},
			fatal: true,
			codes: []runtimeprofile.RuntimeIssueCode{runtimeprofile.RuntimeIssueWorldQuotaUnmeasured},
		},
	}
}

func defaultContractSpec() runtimeprofile.RuntimeSpec {
	pids := int64(512)
	memory := int64(2048 << 20)
	return runtimeprofile.RuntimeSpec{
		Image:             "itzg/minecraft-server:java21",
		DataPath:          "/srv/worlds/world-a",
		MinecraftImage:    true,
		RequestedMemoryMB: 2048,
		Config: &container.Config{
			Image: "itzg/minecraft-server:java21",
			Env:   []string{runtimeprofile.SkipNsswitchConf + "=TRUE"},
		},
		HostConfig: &container.HostConfig{
			ReadonlyRootfs: true,
			CapDrop:        []string{"ALL"},
			CapAdd:         runtimeprofile.MinecraftBootstrapCapabilities(),
			SecurityOpt:    []string{"no-new-privileges:true"},
			Mounts: []mount.Mount{{
				Type:   mount.TypeBind,
				Source: "/srv/worlds/world-a",
				Target: "/data",
			}},
			Tmpfs: map[string]string{"/tmp": "rw,noexec,nosuid,size=64m"},
			Resources: container.Resources{
				Memory:     memory,
				MemorySwap: memory,
				PidsLimit:  &pids,
			},
		},
	}
}

func issueCodes(profile runtimeprofile.RuntimeProfile) []string {
	codes := make([]string, 0, len(profile.Issues))
	for _, issue := range profile.Issues {
		codes = append(codes, string(issue.Code))
	}
	return codes
}

func hasIssueCode(profile runtimeprofile.RuntimeProfile, code runtimeprofile.RuntimeIssueCode) bool {
	for _, issue := range profile.Issues {
		if issue.Code == code {
			return true
		}
	}
	return false
}
