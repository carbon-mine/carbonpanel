// SPDX-License-Identifier: MIT AND MPL-2.0
// This file includes DiscoPanel material under the MIT License,
// Copyright (c) 2025 Nicholas W. Heyer. The MIT license text is in LICENSE
// and still applies to that inherited material.
// Maintainer changes are licensed under the Mozilla Public License, v. 2.0.
// If a copy of the MPL was not distributed with this file, You can obtain
// one at https://mozilla.org/MPL/2.0/.

package proxy

import (
	"context"
	"net"
	"time"

	"carbonmine.dev/panel/internal/platform/logger"
)

// Proxier is the interface for all proxy types (TCP, UDP, Minecraft, HTTP)
type Proxier interface {
	Start() error
	Stop() error
	AddRoute(serverID, hostname, backendHost string, backendPort int)
	RemoveRoute(hostname string)
	UpdateRoute(hostname, backendHost string, backendPort int)
	SetRouteHibernated(hostname string, hibernated bool)
	SetRouteDown(hostname string, down bool)
	GetRoutes() map[string]*Route
	IsRunning() bool
}

// Route represents a routing rule from hostname to backend server
type Route struct {
	ServerID    string
	Hostname    string
	BackendHost string
	BackendPort int
	Active      bool
	Hibernated  bool
	// Down marks a deeply-asleep backend (container stopped, zero RAM).
	// Down routes never dial: pings get a cached MOTD, logins trigger a
	// boot via SleepWakeHandler and are held until the SLP health gate
	// passes (MINE-121).
	Down bool
}

// WakeHandler defines a callback for waking/unfreezing a hibernated server container
type WakeHandler func(ctx context.Context, serverID string) error

// ActivityHandler defines a callback fired when a client shows real login
// intent (handshake NextState 2 or 3) for a server. Status pings are excluded so
// scanners and server-list refreshes can never hold a server awake (MINE-120).
type ActivityHandler func(serverID string)

// Config holds proxy configuration
type Config struct {
	Listeners        ListenerFactory
	ListenAddr       string // Address to listen on (e.g., ":25565" or ":8080")
	Logger           *logger.Logger
	ProxyProtocol    bool            // Whether PROXY protocol v2 support is enabled on this listener
	// TrustedProxyCIDRs is the parsed allowlist of sources whose inbound PROXY
	// v2 headers are accepted. Empty means no inbound header is honoured.
	TrustedProxyCIDRs []*net.IPNet
	WakeHandler      WakeHandler     // Callback to unpause hibernated container upon player connect (MINE-18)
	ActivityHandler  ActivityHandler // Callback to reset idle tracking upon login intent (MINE-120)
	SleepWakeHandler WakeHandler     // Callback to boot a deeply-asleep container upon login intent (MINE-121)
	// AcceptsTransfers controls handshake NextState=3. Nil accepts transfers
	// (Carbon's default). A pointer to false disconnects them before wake or dial.
	// Velocity defaults the same switch to false; this panel is a hostname router.
	AcceptsTransfers *bool
	// LoginRateLimit is the minimum gap between handshakes from one client IP
	// on this listen port. Zero disables the limit. Status and login share it.
	// Established play sessions are not interrupted (MINE-204).
	LoginRateLimit time.Duration
	// HibernatedMOTD is the server-list text for a freezer-paused route.
	// Empty uses the default that tells the player a join will wake the server.
	HibernatedMOTD string
	// HibernatedFavicon is an optional data URL sent with that status response.
	HibernatedFavicon string
}
