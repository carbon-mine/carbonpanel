// SPDX-License-Identifier: MPL-2.0
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.

// Package dockerlogs decodes non-TTY Docker log streams independently of Panel's RPC types.
package dockerlogs

import (
	"io"

	"github.com/moby/moby/api/pkg/stdcopy"
)

// CopyDockerLogs writes each frame's payload to its stdout or stderr writer.
// On success it returns the number of payload bytes copied. Pass the same writer
// twice to retain frame order.
func CopyDockerLogs(stdout, stderr io.Writer, src io.Reader) (int64, error) {
	return stdcopy.StdCopy(stdout, stderr, src)
}
