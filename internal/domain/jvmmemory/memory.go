// SPDX-License-Identifier: MPL-2.0
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.

package jvmmemory

import (
	"fmt"
	"math"
	"strconv"
	"strings"
)

const (
	// OffHeapBufferMB is the minimum off-heap buffer (metaspace, thread stacks, direct buffers, OS overhead)
	OffHeapBufferMB = 384
	// HeadroomRatio is the 25-30% headroom multiplier (1.28 represents 28% headroom)
	HeadroomRatio = 1.28
)

// MemoryAllocation holds calculated JVM and container memory limits to prevent cgroup OOM kills (exit 137)
type MemoryAllocation struct {
	InitMemoryMB        int
	MaxMemoryMB         int
	ContainerLimitMB    int
	InitMemoryStr       string
	MaxMemoryStr        string
	ContainerLimitBytes int64
}

// CalculateMemoryAllocation calculates dynamic -Xms and -Xmx from total allocated RAM
// and guarantees container memory limit exceeds JVM -Xmx by 25-30% plus 384MB off-heap buffer.
func CalculateMemoryAllocation(allocatedRAMMB int) MemoryAllocation {
	if allocatedRAMMB <= 0 {
		allocatedRAMMB = 2048
	}

	var maxHeapMB int
	if allocatedRAMMB > (OffHeapBufferMB + 256) {
		maxHeapMB = int(math.Floor(float64(allocatedRAMMB-OffHeapBufferMB) / HeadroomRatio))
	} else {
		maxHeapMB = int(float64(allocatedRAMMB) * 0.65)
	}

	if maxHeapMB < 256 {
		maxHeapMB = 256
	}

	initHeapMB := int(float64(maxHeapMB) * 0.5)
	if initHeapMB < 128 {
		initHeapMB = 128
	}

	guardedContainerLimitMB := int(math.Ceil(float64(maxHeapMB)*HeadroomRatio)) + OffHeapBufferMB
	if guardedContainerLimitMB < allocatedRAMMB {
		guardedContainerLimitMB = allocatedRAMMB
	}

	return MemoryAllocation{
		InitMemoryMB:        initHeapMB,
		MaxMemoryMB:         maxHeapMB,
		ContainerLimitMB:    guardedContainerLimitMB,
		InitMemoryStr:       fmt.Sprintf("%dM", initHeapMB),
		MaxMemoryStr:        fmt.Sprintf("%dM", maxHeapMB),
		ContainerLimitBytes: int64(guardedContainerLimitMB) * 1024 * 1024,
	}
}

// EnsureMemoryHeadroom validates that a container memory limit provides the required headroom over maxHeapMB.
// Returns the safe container memory limit in MB and bytes.
func EnsureMemoryHeadroom(maxHeapMB int, configuredContainerMB int) (int, int64) {
	requiredContainerMB := int(math.Ceil(float64(maxHeapMB)*HeadroomRatio)) + OffHeapBufferMB
	if configuredContainerMB < requiredContainerMB {
		configuredContainerMB = requiredContainerMB
	}
	return configuredContainerMB, int64(configuredContainerMB) * 1024 * 1024
}

// ParseMemoryMB parses memory string values (e.g. "4096M", "4G", "4096") into megabytes.
// Values must be positive; zero and negatives are rejected so a typo can never
// become a nonsensical heap or container limit.
func ParseMemoryMB(memStr string) (int, error) {
	memStr = strings.TrimSpace(memStr)
	if memStr == "" {
		return 0, fmt.Errorf("empty memory string")
	}
	unit := strings.ToUpper(memStr[len(memStr)-1:])
	var mb int
	switch unit {
	case "G":
		val, err := strconv.Atoi(strings.TrimSpace(memStr[:len(memStr)-1]))
		if err != nil {
			return 0, err
		}
		mb = val * 1024
	case "M":
		val, err := strconv.Atoi(strings.TrimSpace(memStr[:len(memStr)-1]))
		if err != nil {
			return 0, err
		}
		mb = val
	default:
		val, err := strconv.Atoi(memStr)
		if err != nil {
			return 0, err
		}
		mb = val
	}
	if mb <= 0 {
		return 0, fmt.Errorf("memory must be positive, got %d MB", mb)
	}
	return mb, nil
}
