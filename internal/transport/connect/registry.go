// SPDX-License-Identifier: MPL-2.0
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.

// Package connecttransport defines the public Connect transport policy.
// NodeControl uses a separate listener and trust boundary.
package connecttransport

import (
	"connectrpc.com/connect"
)

// PanelOptions orders logging outside authentication for every public service.
func PanelOptions(logging, auth connect.Interceptor) []connect.HandlerOption {
	return []connect.HandlerOption{
		connect.WithInterceptors(logging, auth),
		connect.WithHandlerOptions(connect.WithCompression("gzip", nil, nil)),
	}
}
