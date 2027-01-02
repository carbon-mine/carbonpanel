// SPDX-License-Identifier: MPL-2.0
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.

package runtimeprofile

// ContainerPathCapability is one row of the explicit mount contract for the
// managed server image. A path that is not listed here has no guarantee that
// the image can write to it or that an ephemeral tmpfs is safe there.
type ContainerPathCapability struct {
	// Path is the container path. Matching is exact after path.Clean.
	Path string
	// Writable is true when the image or its bootstrap writes to the path
	// after startup. A read-only mount there fails the boot loop.
	Writable bool
	// Tmpfs is true when replacing the path with an ephemeral tmpfs is
	// supported. The world and the work-temp directory must persist on /data,
	// so they are deliberately false.
	Tmpfs bool
}

// ContainerPathCapabilities is the small, explicit matrix the preflight uses
// instead of scattering per-path conditionals. The default request feeds
// /data, /data/.tmp, /tmp, and the image's persistent state through these
// rows.
//
// Read-only binds elsewhere under /data remain valid: a mods, config, or
// plugin directory can be supplied read-only because the game does not need to
// persist changes there. Only the rows below are required to stay writable.
var ContainerPathCapabilities = []ContainerPathCapability{
	{Path: "/data", Writable: true},
	{Path: "/data/.tmp", Writable: true},
	{Path: "/tmp", Tmpfs: true},
	{Path: "/run", Tmpfs: true},
	{Path: "/var/tmp", Tmpfs: true},
}

// ContainerPathCapabilityFor returns the matrix row for target, if any.
func ContainerPathCapabilityFor(target string) (ContainerPathCapability, bool) {
	target = containerPath(target)
	for _, capability := range ContainerPathCapabilities {
		if capability.Path == target {
			return capability, true
		}
	}
	return ContainerPathCapability{}, false
}

// TmpfsAtSupportedPath reports whether an ephemeral tmpfs may be mounted at
// target under the explicit capability matrix.
func TmpfsAtSupportedPath(target string) bool {
	capability, ok := ContainerPathCapabilityFor(target)
	return ok && capability.Tmpfs
}

// writablePathRequirement returns the matrix row when target must remain
// writable, and whether the path is part of the matrix at all.
func writablePathRequirement(target string) (ContainerPathCapability, bool) {
	capability, ok := ContainerPathCapabilityFor(target)
	if !ok || !capability.Writable {
		return ContainerPathCapability{}, false
	}
	return capability, true
}

// tmpfsUnsupportedReason explains why a tmpfs target is not part of the
// matrix. It keeps the operator-facing remedy specific.
func tmpfsUnsupportedReason(target string) string {
	switch containerPath(target) {
	case "/data":
		return "a tmpfs at /data makes the world ephemeral and loses it on restart"
	case "/data/.tmp":
		return "the image extracts modpacks and native libraries in /data/.tmp; an ephemeral or noexec tmpfs there breaks installation"
	default:
		return "the image has no declared tmpfs support for this path"
	}
}
