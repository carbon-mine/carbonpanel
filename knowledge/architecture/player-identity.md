---
type: Architecture
title: Player identity and provenance
description: How identities are registered versus observed, and where skins resolve.
status: stable
owners: [oss-runtime]
code_refs:
  - internal/db/player.go
  - internal/rpc/services/player.go
  - internal/playerskin
  - web/src/lib/features/players
  - web/src/routes/players
sources:
  - title: ADR 0054
    resource: ../../docs/adr/0054-player-last-seen-semantics.md
---

# Identity, presence and skins

- `last_seen_at` is an observation written only by ingestion
  (sessions/roster/metrics). Operator paths register via
  `EnsurePlayerIdentityRecorded` / `EnsureOfflinePlayerIdentity` and never
  stamp it. ADR 0054 is the contract.
- Presence derives from observations: no last-seen and no session rows means
  "Never observed" — the UI must not render a time, and never-observed rows
  sort after observed ones in both directions.
- Actions need a server: a roster row without a session falls back to its
  allowlist/access-state server; an empty server id is `InvalidArgument`, not
  "server not found".
- Skins resolve name→UUID through the server's own `usercache.json`
  (`internal/playerskin/usercache.go`, v4 UUIDs only, 15-minute cache,
  fail-soft) before any Mojang query. A panel-derived offline pseudo-UUID
  never queries Mojang; full-skin rendering uses the same-origin
  `GetPlayerSkin kind:'skin'` pipeline. Only a supported atlas is rendered as
  a full-body portrait: legacy shape is `height < width` (64x32 or 128x64),
  modern is square, and sampling scales by `width/64`; the generated 96x96
  unavailable silhouette stays a face placeholder. `RefreshPlayerSkin`
  refreshes the face and, best-effort, the cached full texture so a later
  `kind:'skin'` read does not serve the previous atlas for the rest of its TTL.
  While the detail portrait is loading or drawing, the header reserves its
  footprint so the title and tabs do not move; the compact face waits there,
  and the unframed full-body portrait replaces it only after a supported
  atlas draws. A definitively unavailable or rejected texture collapses to
  the compact face rather than leaving an empty reserved box; list rows keep
  the compact face.
- The detail route uses its authorized profile response's online identity for
  same-scope skin reads before a player joins. Offline profiles still resolve
  through the scoped roster and server usercache. A portrait is never evidence
  of a join or allowlist readback.

# Read next

- [ADR 0054](../../docs/adr/0054-player-last-seen-semantics.md)
- [Provider adapters](../decisions/provider-adapters.md)
