---
type: Decision
title: Frontend server inventory ownership
description: Server reads, lifecycle requests and status presentation share generation guards and account-scoped state.
status: stable
owners: [oss-runtime]
code_refs:
  - web/src/lib/features/servers
  - web/src/lib/stores/servers.ts
  - web/src/lib/stores/auth.ts
  - web/src/lib/api/rpc-client.ts
  - web/src/routes/+layout.svelte
  - web/src/routes/+page.svelte
  - web/src/routes/servers
  - scripts/manual-review/e2e/server-inventory-check.mjs
sources:
  - title: Inventory consolidation
    resource: https://carbonpanel.atlassian.net/browse/OSS-339
  - title: Server response construction
    resource: ../../internal/rpc/services/server.go
---

# Choice

One inventory owns hydration, list errors, in-flight read deduplication and
refresh subscriptions. Request sequences protect newer server observations;
local mutations invalidate older reads, and removed IDs remain tombstoned until
an account reset. Account generations also isolate pending action outcomes.
Matching refresh subscriptions share a timer and release it on the last close; login/logout clears inventory and invalidates pending reads before another account can populate it.
A successful login or validated session also clears the client's first-user setup copy, so an
authenticated route change cannot reset inventory; a settled list without hydration, or one that
never settles past the ListServers deadline, shows the visible retry, not permanent skeletons.
RPC interception captures the auth session revision: an older account's delayed error cannot log out or toast in a newer session.
Login, logout, permission and validation completions verify their session before changing account state; recovery advances the revision before resetting identity, and superseded registration cannot log in over a newer account.
ListServers uses silent call options because the inventory owns its failure surface (the page card, dashboard card and Retry); Unauthenticated still logs out before the interceptor considers silence, and PermissionDenied still records listAccessDenied. Retry supersedes an in-flight background refresh, so recovery never waits on the hung poll.
Views retain confirmation, copy and navigation.

ListServers and GetServer currently both apply cached metrics and use the same
complete Server conversion. A newer complete response is authoritative even
when its fields are zero, false or empty: preserving truthy values would revive
stale join/player evidence. Older list/detail completions cannot replace newer
observations. A complete list also establishes absence, fencing older detail
requests even for IDs not already cached. A later fresh read can discover a
server again; explicit deletion tombstones last until account reset. A future sparse response requires an explicit field contract.

Shared actions construct generated RPC payloads and own in-flight idempotency.
Delete, keep-data and detach retain different flags; export only creates a
world download and never deletes inventory. Recreate has no backend request ID
field, so the frontend deduplicates its in-flight call. Notifications and the
actual download stay in the view. Tagged RPC failures are reported once, not
twice. ERROR is red and UNHEALTHY is yellow in the shared presentation policy.
The detail page separates runtime status from player freshness. Only a playable reading confirms the player count, including zero. The runtime card uses a state-shaped aperture: stable states stay still, transitional states carry a slow non-determinate orbit, and a status change plays one stroke-only contour. Both reduced-motion paths freeze the orbit and omit the contour while the label, reason and static sigil remain.

# Verification

Deferred-response tests exercise the same inventory/action interface as views.
The Chromium fixture mounts the real app routes through the generated RPC
transport with local JSON fixtures, including direct/empty/error/login/logout
and late response cases. CI installs the pinned browser into a job-owned cache;
local runs may explicitly select an existing executable without cache changes.
