// SPDX-License-Identifier: MPL-2.0
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.

// This file is the forwarding adapter that keeps the existing rpc.Server node
// control entry points while the NodeControlService transport lives in
// internal/transport/connect/nodecontrol. Its consumers are internal/app/panel
// and the shared rpc enrollment fixture. Replace it when internal/app/panel
// constructs nodecontrol.Listener directly and remove it then; the nodecontrol
// and rpc test suites are its regression coverage.
package rpc

import (
	"context"
	"crypto/tls"
	"net/http"

	"carbonmine.dev/panel/internal/config"
	storage "carbonmine.dev/panel/internal/db"
	"carbonmine.dev/panel/internal/transport/connect/nodecontrol"
)

// PreparedNodeControlTLS binds the listener credentials and enrollment
// authority to the same store used by the node control RPCs.
type PreparedNodeControlTLS = nodecontrol.PreparedNodeControlTLS

// PrepareNodeControlTLS validates the enabled listener before NewServer starts
// workers. Authority initialization also checks CA validity and key matching.
func PrepareNodeControlTLS(ctx context.Context, store *storage.Store, cfg config.NodeControlConfig) (*PreparedNodeControlTLS, error) {
	return nodecontrol.PrepareNodeControlTLS(ctx, store, cfg)
}

func (s *Server) nodeControlListener() *nodecontrol.Listener {
	return nodecontrol.NewListener(nodecontrol.Dependencies{
		Store:       s.store,
		AuthManager: s.authManager,
		Enforcer:    s.enforcer,
	})
}

// PreparedNodeControlHandler attaches the dedicated handler without reopening
// credential files or reloading enrollment state.
func (s *Server) PreparedNodeControlHandler(prepared *PreparedNodeControlTLS) (http.Handler, *tls.Config, error) {
	return s.nodeControlListener().PreparedHandler(prepared)
}

// NodeControlHandler prepares and attaches the dedicated listener in one step.
func (s *Server) NodeControlHandler(ctx context.Context, cfg config.NodeControlConfig) (http.Handler, *tls.Config, error) {
	return s.nodeControlListener().Handler(ctx, cfg)
}
