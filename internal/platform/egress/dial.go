// SPDX-License-Identifier: MPL-2.0
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.

package egress

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strings"
	"time"
)

// AddressResolver resolves a hostname to every address the system resolver
// knows about. *net.Resolver satisfies it; tests supply a fake so address
// family fallback can be exercised without a broken IPv6 route.
type AddressResolver interface {
	LookupIPAddr(ctx context.Context, host string) ([]net.IPAddr, error)
}

// ContextDialer is the address-dialing seam used by FamilyFallbackDialer.
// *net.Dialer satisfies it, and its ControlContext still runs for every
// attempted address because the helper dials each resolved IP:port through
// this dialer rather than handing the hostname back to it.
type ContextDialer interface {
	DialContext(ctx context.Context, network, address string) (net.Conn, error)
}

// FamilyFallbackDialer resolves a dial target itself and tries every resolved
// address, IPv4 first, until one connects.
//
// Go's resolver can return an address family the host cannot route (for
// example an IPv6 address in a container that only has an IPv4 route). When
// the transport hands the hostname to net.Dialer, that unreachable address can
// win and hide a working IPv4 address. Resolving here and dialing the resolved
// IP:port explicitly makes every candidate visible, so an unreachable address
// cannot prevent a later one from connecting.
type FamilyFallbackDialer struct {
	Resolver AddressResolver
	Dialer   ContextDialer
}

// DialContext implements ContextDialer. It preserves literal-IP and non-TCP
// dials exactly, and never adds, removes or widens the underlying dialer's
// per-attempt IP policy (net.Dialer.ControlContext).
func (d *FamilyFallbackDialer) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	dialer := d.Dialer
	if dialer == nil {
		dialer = &net.Dialer{}
	}
	if !strings.HasPrefix(network, "tcp") {
		return dialer.DialContext(ctx, network, address)
	}
	host, port, err := net.SplitHostPort(address)
	if err != nil || host == "" {
		return dialer.DialContext(ctx, network, address)
	}
	if ip := net.ParseIP(host); ip != nil {
		// A literal address needs no resolution, but it must still go through
		// the configured dialer so its policy callback runs.
		return dialer.DialContext(ctx, network, address)
	}

	resolver := d.Resolver
	if resolver == nil {
		resolver = net.DefaultResolver
	}
	resolved, err := resolver.LookupIPAddr(ctx, host)
	if err != nil {
		return nil, fmt.Errorf("resolve %s: %w", host, err)
	}

	candidates := orderDialAddresses(resolved, network)
	if len(candidates) == 0 {
		return nil, fmt.Errorf("dial %s: no address matches network %s", host, network)
	}

	var dialErrs []error
	for _, ip := range candidates {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, ctxErr
		}
		target := net.JoinHostPort(ip.String(), port)
		conn, dialErr := dialer.DialContext(ctx, network, target)
		if dialErr == nil {
			return conn, nil
		}
		// Keep the attempted address even when the dialer's own error omits it
		// (a fake seam or a policy refusal), so a total failure names every
		// candidate that was tried.
		dialErrs = append(dialErrs, fmt.Errorf("%s: %w", target, dialErr))
	}
	return nil, fmt.Errorf("dial %s: %w", host, errors.Join(dialErrs...))
}

// orderDialAddresses returns IPv4 candidates before IPv6 candidates while
// keeping the resolver's order within each family. Network suffixes tcp4 and
// tcp6 constrain the attempt list instead of failing every address.
func orderDialAddresses(addrs []net.IPAddr, network string) []net.IPAddr {
	only4 := strings.HasSuffix(network, "4")
	only6 := strings.HasSuffix(network, "6")

	ipv4 := make([]net.IPAddr, 0, len(addrs))
	ipv6 := make([]net.IPAddr, 0, len(addrs))
	seen := make(map[string]struct{}, len(addrs))
	for _, addr := range addrs {
		if addr.IP == nil {
			continue
		}
		key := addr.String()
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		switch {
		case addr.IP.To4() != nil:
			if !only6 {
				ipv4 = append(ipv4, addr)
			}
		default:
			if !only4 {
				ipv6 = append(ipv6, addr)
			}
		}
	}
	return append(ipv4, ipv6...)
}

// NewFamilyFallbackDialContext adapts a *net.Dialer into a fallback-aware
// DialContext. The dialer, including its ControlContext policy, is used for
// every resolved address.
func NewFamilyFallbackDialContext(dialer *net.Dialer) func(context.Context, string, string) (net.Conn, error) {
	return (&FamilyFallbackDialer{Dialer: dialer}).DialContext
}

// NewFamilyFallbackTransport returns a clone of http.DefaultTransport whose
// dialer resolves targets with address-family fallback. It keeps the default
// transport's connection pooling and HTTP/2 support, and it explicitly keeps
// http.ProxyFromEnvironment so HTTP_PROXY/HTTPS_PROXY continue to select an
// environment proxy. Safe egress clients do not use this constructor: they
// keep Transport.Proxy nil so a CONNECT tunnel cannot bypass their dial-time
// IP guard.
func NewFamilyFallbackTransport() *http.Transport {
	base, ok := http.DefaultTransport.(*http.Transport)
	if !ok {
		base = &http.Transport{}
	}
	transport := base.Clone()
	transport.Proxy = http.ProxyFromEnvironment
	transport.DialContext = NewFamilyFallbackDialContext(&net.Dialer{
		Timeout:   30 * time.Second,
		KeepAlive: 30 * time.Second,
	})
	return transport
}
