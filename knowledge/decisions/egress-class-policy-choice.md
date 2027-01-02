---
type: Decision
title: "Named egress classes — Choice + Alternatives"
description: "Provider, webhook and archive requests each have a distinct egress policy."
status: stable
owners: [oss-runtime]
sources:
  - title: Parent concept
    resource: egress-class-policy.md
---
# Choice

`internal/platform/egress` exposes three immutable `EgressPolicy` values, one per outbound
family. Provider egress carries a fixed host allowlist (known provider hosts
plus the trusted indexer origin) and a private-target decision derived from the
indexer's own policy; a public indexer still forces public-only and a private
host outside the allowlist is refused. Webhook egress carries the exact origin
of the operator-configured receiver, so a redirect to any other origin is
refused. Archive egress carries both `security.allow_private_archive_egress`
and the destination server's named node: an empty node id denies RFC1918
targets even when the flag is set. Loopback and link-local stay blocked for
every class.

`ValidateURLForEgress` and `NewSafeHTTPClientForEgress` apply the same policy to
the initial request (via a policy `RoundTripper`), dial time and every redirect;
provider and webhook callers also validate before building a request.
The shared dial helper tries resolved addresses IPv4-first so an unreachable family cannot hide a working one;
`ControlContext` still runs for every attempt, and direct provider and Docker manifest clients keep `HTTP_PROXY` support.
`RedactURL` strips credentials and sensitive query values before diagnostics.

Proxy-only deployments opt in with `NewSafeHTTPClientForEgressViaProxy`. Only
the endpoint's construction-time addresses on its port are exempt from the dial
guard. An unresolvable endpoint fails closed without echoing the URL, and a
later-resolved address is not exempt. The full `EgressPolicy` still runs before
the proxy URL is returned; ADR 0043 documents the remaining DNS-rebinding
(TOCTOU) window, and existing constructors keep `Proxy=nil`.

The single opt-in is `provider_egress_proxy_url`
(`CARBONPANEL_PROVIDER_EGRESS_PROXY_URL`). Empty keeps the historical provider
client, including its `HTTP_PROXY`/`HTTPS_PROXY` behaviour. When set,
`mod_search.go` builds Modrinth, Hangar and CurseForge browse and install clients
with the proxy constructor, reusing the provider allowlist, timeout and
User-Agent policy; a malformed URL fails configuration validation and an
unresolvable endpoint fails requests closed. The value may carry credentials and
is never logged. Scope is `ModOnlineManager`; Fabric optimization, packwiz,
loader metadata and datapack downloads remain a documented follow-up.

The `DISCO_ALLOW_LOOPBACK_TEST` escape hatch is honoured only inside a Go test
binary (`testing.Testing()`) with the variable set to `1`; production builds
cannot enable loopback. Controller-local remote-archive saves stage the file
`0600` inside a private `0700` directory and apply final mode and owner only at
atomic publish, so a failed copy never truncates the previous target.

# Alternatives

One shared `allowPrivate` boolean let a user-supplied archive URL inherit a
homelab webhook's latitude; raw URLs could leak credentials. A build-tag test
bypass could be omitted from a release, and in-place writes exposed a truncated
target. The policy object keeps each grant distinct; staged publish keeps the
previous file intact until the whole copy succeeds.
