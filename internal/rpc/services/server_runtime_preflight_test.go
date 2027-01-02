// SPDX-License-Identifier: MPL-2.0
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.

package services

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"carbonmine.dev/panel/internal/docker"
	"connectrpc.com/connect"
)

// The compatibility rules themselves are covered at the resolved-config seam
// in internal/docker/runtime_profile_test.go. This covers the caller contract:
// an incompatible image/runtime combination reaches the user as a
// failed-precondition that names the reason, and no other create failure
// leaks daemon internals.
func TestCreateContainerErrorReportsAnIncompatibleRuntime(t *testing.T) {
	codes := []string{
		"data_mount_missing",
		"data_mount_read_only",
		"read_only_root_blocks_nsswitch",
		"bootstrap_capabilities_missing",
		"data_owner_mismatch",
		"rootless_host_root_data",
	}
	for _, code := range codes {
		t.Run(code, func(t *testing.T) {
			cause := fmt.Errorf("%w: %s [fatal]: incompatible", docker.ErrRuntimeIncompatible, code)
			err := createContainerError(fmt.Errorf("failed to create container: %w", cause))
			if err.Code() != connect.CodeFailedPrecondition {
				t.Fatalf("code = %v, want failed_precondition", err.Code())
			}
			if !strings.Contains(err.Message(), code) {
				t.Fatalf("message = %q, want %s", err.Message(), code)
			}
		})
	}
}

func TestCreateContainerErrorReportsWorldQuotaExceeded(t *testing.T) {
	cause := fmt.Errorf("%w: %s [fatal]: measured world bytes meet storage.world_quota_mb",
		docker.ErrRuntimeIncompatible, "world_quota_exceeded")
	err := createContainerError(fmt.Errorf("failed to create container: %w", cause))

	if err.Code() != connect.CodeFailedPrecondition {
		t.Fatalf("code = %v, want failed_precondition", err.Code())
	}
	if !strings.Contains(err.Message(), "world_quota_exceeded") {
		t.Fatalf("message = %q, want world_quota_exceeded", err.Message())
	}
}

// A legacy row can still carry an override that now conflicts with the
// mandatory protection rules (create-time validation runs on every start).
// It must reach the user as an actionable precondition, not a generic internal
// error, so the operator knows to edit the override.
func TestCreateContainerErrorReportsMandatoryProtectionConflict(t *testing.T) {
	cause := fmt.Errorf("%w: read_only=true conflicts with CARBON_WRITABLE_ROOTFS=1", docker.ErrDockerMandatoryProtection)
	err := createContainerError(fmt.Errorf("failed to create container: %w", cause))

	if err.Code() != connect.CodeFailedPrecondition {
		t.Fatalf("code = %v, want failed_precondition", err.Code())
	}
	if !strings.Contains(err.Message(), "CARBON_WRITABLE_ROOTFS=1") {
		t.Fatalf("message = %q, want the conflicting override named", err.Message())
	}
}

func TestCreateContainerErrorHidesOtherCreateFailures(t *testing.T) {
	err := createContainerError(errors.New("daemon said: /var/run/docker.sock permission denied"))

	if err.Code() != connect.CodeInternal {
		t.Fatalf("code = %v, want internal", err.Code())
	}
	if strings.Contains(err.Message(), "docker.sock") {
		t.Fatalf("message = %q, want the generic text", err.Message())
	}
}
