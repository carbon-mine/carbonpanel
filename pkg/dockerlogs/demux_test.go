// SPDX-License-Identifier: MPL-2.0
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.

package dockerlogs_test

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"os/exec"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/athNdev/carbon-panel/pkg/dockerlogs"
)

func TestCopyDockerLogs(t *testing.T) {
	var frames bytes.Buffer
	for _, frame := range []struct {
		stream byte
		text   string
	}{{1, "par"}, {2, "warn\n"}, {1, "tial"}} {
		header := [8]byte{frame.stream}
		binary.BigEndian.PutUint32(header[4:], uint32(len(frame.text)))
		frames.Write(header[:])
		frames.WriteString(frame.text)
	}

	var out, errs bytes.Buffer
	n, err := dockerlogs.CopyDockerLogs(&out, &errs, iotest.OneByteReader(&frames))
	if err != nil || n != 12 || out.String() != "partial" || errs.String() != "warn\n" {
		t.Fatalf("CopyDockerLogs = %d bytes, stdout %q, stderr %q, error %v", n, &out, &errs, err)
	}

	readErr := errors.New("read interrupted")
	if _, err := dockerlogs.CopyDockerLogs(io.Discard, io.Discard, iotest.ErrReader(readErr)); !errors.Is(err, readErr) {
		t.Fatalf("CopyDockerLogs error = %v, want %v", err, readErr)
	}
}

func TestPublicPrimitiveDependencies(t *testing.T) {
	const panel = "github.com/athNdev/carbon-panel/pkg/"
	deps, err := exec.Command("go", "list", "-deps", panel+"dockerlogs", panel+"files").CombinedOutput()
	if err != nil {
		t.Fatalf("go list -deps: %v\n%s", err, deps)
	}
	for _, dep := range strings.Fields(string(deps)) {
		if dep == panel+"proto" || strings.HasPrefix(dep, panel+"proto/") {
			t.Fatalf("public file and log primitives depend on %s", dep)
		}
	}
}
