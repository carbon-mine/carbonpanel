<!--
SPDX-License-Identifier: MPL-2.0
This Source Code Form is subject to the terms of the Mozilla Public
License, v. 2.0. If a copy of the MPL was not distributed with this
file, You can obtain one at https://mozilla.org/MPL/2.0/.
-->

# OSS-508 — routing schedule adapter contract

**Status:** inspected and partially implemented; shared-batch integration is
blocked on the OSS-510/OSS-512 surfaces. **Reviewed base:**
`3a0cedddd903b1a41059653df5fa28fc880bba76` (the schedule-integration merge),
restacked without code conflicts onto
`d33cd2e5e9afc61b1b5119e954419bc963feedf2` (the typed runtime/scheduling
contract merge).
No GitHub, Jira, deployment, secret or live-service action was taken.

## Scope

This note and the accompanying code cover the **per-instance Routing tab** only:
the player-facing proxy hostname and the proxy listener assigned to one server.
Global proxy defaults (enabled flag, base URL, listener ports, default listener)
are a different, installation-wide scope and keep their existing immediate
behavior. Module routes, Velocity forwarding secrets, socket details and
container networking are not settings and are not part of this adapter.

The task is the routing portion of OSS-508: inspect the live routing settings
and the existing direct route update, define how a typed routing patch joins the
shared staged batch with domain-specific authorization, and ship the narrow
independently validated pieces that do not modify the shared batch owned by
OSS-510/OSS-512.

## What the Routing tab owns

| Surface | Source | Scope |
| --- | --- | --- |
| `GetServerRouting` / `UpdateServerRouting` | `internal/rpc/services/proxy.go`, `proto/carbonpanel/v1/proxy.proto` | Per server: `proxy_hostname`, `proxy_listener_id`, suggested hostname, current route, listener port |
| Routing form | `web/carbon-panel/src/lib/components/server-routing.svelte` | Edits the hostname only; registers one dirty section with the floating action bar |
| Global proxy settings | `web/carbon-panel/src/routes/settings/routing/+page.svelte`, `routing-settings.svelte` | Installation-wide proxy config and listeners; out of scope |
| Server row routing fields | `internal/db/models.go` (`Server.ProxyHostname`, `Server.ProxyListenerID`) | Persistent per-instance routing state |
| Runtime route map | `internal/proxy/manager.go` (`GetRoutes`, `UpdateServerRoute`, `RemoveRouteByHostname`) | In-memory routes keyed by **hostname across all listeners** |

The per-instance patch may therefore carry exactly two fields:

- `proxy_hostname` — the public name; an explicit empty string disables proxy
  routing for the instance and releases the listener.
- `proxy_listener_id` — the listener that accepts that name. It is only valid
  while a hostname is set. A listener-only change is valid only when the live
  row already has a hostname.

The current Routing form does not expose listener selection, so its only staged
operation is a hostname change. The typed patch still includes the listener
because the resolver records the listener that was effective at stage time; an
apply must not silently fall back to a different default listener.

## Existing direct update: observed behavior

`UpdateServerRouting` at the reviewed base:

1. Loads the server and normalizes the hostname with trim + lower-case.
2. Rejects a space or `://` in the hostname. The editor's stricter label regex
   is not enforced by the RPC.
3. Rejects a hostname already used by another server by scanning
   `ListServers`. This is a read-then-write check, not a claim.
4. Resolves the listener: request value, else the current listener, else the
   default enabled listener, else the first enabled listener, else
   `FailedPrecondition`.
5. Clears the listener when the hostname is empty.
6. Marks recreation as required when proxy mode changes or the listener changes
   while both the old and new hostnames are non-empty.
7. Takes the shared node start-admission gate before any mutation when
   recreation will start a replacement container (OSS-405).
8. Removes the old live route **before** the database write and before
   recreation.
9. Writes new routing fields onto the in-memory row, optionally recreates the
   container, then saves the whole row with `UpdateServer`.
10. Adds or updates the new live route best-effort. A route-manager failure is
    logged and does not fail the RPC.

### Findings that matter to the adapter

| ID | Finding | Consequence |
| --- | --- | --- |
| R-1 | Hostname ownership is checked before the write but not claimed in the same write. The database index is a **composite** unique index on `(proxy_hostname, proxy_listener_id)`; it does not make a hostname globally unique. | Two concurrent updates can pass the pre-check, and the same hostname on two different listeners is accepted by the database. The proxy manager keys routes by hostname alone, so one route would overwrite the other. |
| R-2 | The old live route is removed before the database claim and before recreation. | A failed claim, recreation or save can leave the old route gone while the row still describes it. |
| R-3 | Recreation persists the server row on both success and failure (`serverruntime.Recreate` → `persistRecovery`). There is no compensating write back to the reviewed routing values. | A failed recreation can leave the new routing fields stored with an `error` status while the operator saw a failure. |
| R-4 | The direct path has no lifecycle gate that refuses an immediate routing change while the instance is active. | The owner clarification wants active-instance settings to be schedulable, not silently recreated. The shared schedule surface does not exist for routing yet. |
| R-5 | A listener change updates `ProxyListenerID` but not `ProxyPort`. | The container spec and route planner can disagree about the listener port. This is pre-existing and not changed here. |
| R-6 | `GetServerRouting` reports `proxy_enabled` from the in-memory config, while `GetProxyStatus` reads the database row first. | A stale in-memory config can make the tab read differently from Settings. This is an inspection finding, not part of the routing patch. |

The narrow direct-path repair in this slice claims the reviewed routing values
and global hostname ownership in one conditional write before any route is
removed. That closes R-1 and removes the "refused request already dropped the
route" case. It also narrows the recreation recovery write to the container
identity and status columns and compensates a **definite** removal or
recreation failure by restoring the pre-claim routing while the row still holds
the values this request claimed. A later routing edit, or a released hostname
another server has since claimed, wins: the restore is refused and reported.
An uncertain container outcome (for example a replacement identity that may
exist) keeps the claimed routing for authoritative reconciliation. This is
still the direct path only: no staged routing item, batch publisher or
apply/rollback journal is added here, so R-4/R-5 remain explicit blockers and
the shared-publisher rules below are still unimplemented.

**Staging independence.** The live direct-path claim and its bounded restore are
complete on their own and do not depend on the staged batch. They load the
reviewed values, claim them in one conditional write, and compensate a definite
failure without a staged item, publisher or journal. The batch staging adapter
described below remains deferred, so landing or reverting the direct-path fix
does not require the shared batch surfaces. A future publisher must still reuse
`ClaimServerRouting` rather than introduce a second hostname-ownership rule.

## Shared staged batch contract

The shared batch is one open `ServerUpdateBatch` per server with one window, one
opaque revision, stable item ids, a staging journal and a publisher. At this base
it projects config and content rows; the typed runtime item is a companion slice.
Routing joins the same batch rather than creating a second queue.

### Typed item

Add one routing item identity per batch, owned by the routing domain:

- kind: `routing`
- payload: the typed patch map (`proxy_hostname`, `proxy_listener_id`)
- base payload: the live values of both fields captured at stage time
- previous payload: the values captured before an apply, for retry/rollback
- status: the shared staged/applying/applied/rolled_back/discarded states
- summary: `routing: proxy_hostname, proxy_listener_id` (never values)

The item must use the same reviewed batch id and revision fence as config and
content. A second routing edit merges into the existing routing item and extends
its base snapshot; it must not create a second row with a different identity.
Every value is presence-sensitive: an absent listener is not "empty", an
explicit empty hostname is a real disable, and a no-op against the live row is
stable rather than a duplicate item.

The implemented `internal/routingpatch` package is the adapter layer for this
contract. It provides:

- `Patch` with presence-aware `Hostname` and `ListenerID` pointers.
- Normalization and label validation, including scheme/whitespace/underscore
  refusal and leading/trailing hyphen refusal.
- Contextual validation against the live `Server` row, including the rule that
  setting or keeping a hostname requires a listener.
- JSON-map encode/decode for the shared batch payload, with explicit clear
  handling.
- An item-level base snapshot and `BaseStillMatches` guard.
- A `PlanFor` transition that mirrors the direct path's recreation, add-route
  and remove-route decision.
- Stable domain constants: kind `routing`, resource `proxy`, read action
  `read`, write action `update`.

### Apply and rollback

A routing publisher should follow the shared publisher ordering:

1. Re-read the exact reviewed batch, item status and base payload under the
   batch's journal/transition. A stale item is refused, never retargeted.
2. Load the server and verify `BaseStillMatches`. A moved hostname or listener
   keeps the item staged and reports the conflict.
3. Re-validate the destination listener. A listener deleted or disabled after
   staging is a definite refusal; keep the batch and report the reason.
4. Claim the new routing values through
   `Store.ClaimServerRouting` (or its staged-apply equivalent), which checks the
   reviewed baseline and global hostname ownership in one conditional write.
   Do not write a whole `Server` row for a routing-only change.
5. If `PlanFor` says recreation is required, use the shared transition and the
   single container publication. A hostname-only change must not recreate.
   Name-only/routing-only intent never adds a world mutation.
6. Add the new live route, then remove the old route. The database claim remains
   authoritative if the route manager is temporarily unavailable.
7. Record the previous routing payload and mark the item applied. A batch with
   remaining items stays open.

A definite failure before a container mutation restores the claimed routing
values only while they still equal the staged values. If another server has
claimed the released hostname in the meantime, the restore is refused and the
conflict is reported; it never silently steals the name back. An uncertain
container outcome keeps the batch, snapshot and journal lock for reconciliation,
matching the shared publisher. Staging, applying or rolling back routing never
writes world data.

The direct path now calls the same `ClaimServerRouting` seam before removing a
route, and uses a bounded conditional restore on definite failure. The staged
publisher must call it too, so there is one hostname-claim rule rather than two.
The restore above describes the shared publisher's required behavior; the
direct path implements only its own bounded compensation.

### Domain scopes

The shared batch endpoints are already scoped to the server:

- `GetUpdateBatch`: `server_config/read`
- `DiscardUpdateBatch`: `server_config/update`

Those grants are additive, not sufficient, for routing:

- Stage, reschedule, edit or delete a routing item: the shared batch endpoint
  permission **and** `proxy/update` on the same server.
- Review or read a routing item's summary: the shared batch read permission
  **and** `proxy/read` on the same server.
- A config-only grant must not see the routing summary, count, or effect, and a
  proxy-only grant must not get the shared batch write endpoints.
- The item's domain is derived from its server-side kind/codec. Do not trust a
  client-supplied domain string for authorization.
- The existing direct `UpdateServerRouting` remains `proxy/update` per server.

The batch projection must filter items by the caller's domain grants before it
builds `StagedUpdateItem` summaries or aggregate counts. Otherwise a
`server_config/read` user learns that a routing change is pending even though
`proxy/read` is denied.

### Suggested proto shape

The companion batch slice owns the final proto. The routing-specific addition
needs only a typed patch and the standard batch fence:

```proto
message ServerRoutingPatch {
  optional string proxy_hostname = 1;
  optional string proxy_listener_id = 2;
}

message StageServerRoutingRequest {
  string server_id = 1;
  ServerRoutingPatch patch = 2;
  ConfigApplyWindow window = 3;
  int64 apply_at_unix = 4;
  int32 idle_minutes = 5;
  string expected_batch_id = 6;
  int64 expected_batch_revision = 7;
}

message StageServerRoutingResponse {
  bool staged = 1;
  GetUpdateBatchResponse batch = 2;
}
```

The initial routing window is **next restart only**. Timed, idle, cron and
legacy-cron routing stages are refused with a reason; they are not silently
retargeted. A hostname-only change is technically safe without a restart, but
tying it to the next restart keeps one review/apply workflow until the additional
scheduler paths are qualified. A confirmed-stopped instance may keep the
existing immediate path; an active instance should be offered Schedule instead
of an immediate recreate. That lifecycle refusal is not implemented here because
the shared stage RPC does not exist in this checkout.

The stage RPC naturally belongs on `ProxyService` (per-server `server_id`,
`proxy/update`), while the batch read/removal remains on `ConfigService`. If the
integration instead puts it on `ConfigService`, the handler must perform the
same `proxy/update` check explicitly before writing the item. Fail closed when
the enforcer or the domain decision is unavailable.

### UI integration

`server-routing.svelte` currently offers only Save/Cancel and registers a dirty
section. Once the shared stage RPC and batch projection exist, the Routing tab
needs:

- The same one-batch read and stale-read fencing as Configuration.
- A Schedule/Add-to-batch action for an active instance, and Save only when the
  lifecycle is confirmed stopped.
- Per-item removal and review through the existing dialog, with routing rows
  labelled by domain.
- A visible retry when the batch read fails; never a fabricated empty batch.
- No second queue, no loop over the reviewed fence, and no silent partial
  success.

That work touches the shared floating bar/dialog surfaces owned by OSS-511 and
is not implemented in this slice.

## Implemented pieces

| Piece | File | Purpose |
| --- | --- | --- |
| Typed routing patch adapter | `internal/routingpatch/routingpatch.go` | Presence-aware patch, validation, map codec, base compare, transition plan, domain constants |
| Adapter tests | `internal/routingpatch/routingpatch_test.go` | Validation, clear/disable, map round-trip, base movement, plan table, domain constants |
| Global hostname claim | `internal/db/routing.go` | Conditional write that compares the reviewed baseline and claims a hostname globally across listeners |
| Claim tests | `internal/db/routing_test.go` | Cross-server and cross-listener conflict, stale baseline, idempotent no-op, clear and re-claim, missing server |
| Direct-path wiring | `internal/rpc/services/proxy.go` | Claims reviewed routing before removing the old route; maps conflict/stale/missing errors; restores the claim on a definite failure; persists recreation recovery by column |
| Direct-path compensation | `internal/db/routing.go` | Conditional pre-claim restore that refuses to overwrite a later edit or a reclaimed hostname |
| Direct-path tests | `internal/rpc/services/proxy_routing_claim_test.go` | Pre-check and real claim-conflict refusals; error mapping; later claim survives narrow recreation/completion writes; failed recreation restores the prior routing |

The claim is deliberately narrow: it writes only `proxy_hostname`,
`proxy_listener_id` and `updated_at`; it does not save a whole server row, touch
ServerConfig, recreate a container or mutate the proxy manager. The routing
recreation path likewise persists only `container_id` and `status` through
`serverruntime.Recreate`, and its completion write updates only `status`.

## OSS-523 browser save safety

The Routing tab now participates in the global Unsaved changes action with an
explicit eligibility decision. `UpdateServerRoutingRequest.require_stopped` is
set by every browser save; callers that omit it keep the historical direct-update
semantics. The backend recomputes the effective update and applies the
Configuration stop policy only when that update would recreate the container:
the stored status must be exactly `stopped` and, when a container exists, the
owning node must report it stopped. The check runs under the per-server
lifecycle transition before the routing claim, route removal or Docker mutation,
so a stale browser cannot turn a rename into a live restart.

A valid hostname-only rename with the unchanged existing listener does not
recreate and stays immediately eligible while the instance runs. A proxy-mode
switch has no schedule surface: while the instance is active it remains a draft
with a visible stop-first reason and `saveReady` is false. The section registers
no `schedule`/`scheduleReady` closure. It also registers the shared
`saveEligibility` reason, so a bar that skips the Routing draft names the actual
stop/validation blocker instead of suggesting that the change can be scheduled.

## What is still unavailable

| Area | Why it is not in this slice | Next action |
| --- | --- | --- |
| Routing rows in the open batch | Schema, batch projection, discard and publisher are the shared batch owned by OSS-510/OSS-512 | Add a routing row kind/table analogous to the typed runtime item; use `routingpatch` for its codec and base guard |
| Stage RPC and proto | The batch proto and service registration are shared | Add `ServerRoutingPatch`/`StageServerRouting` with the reviewed id/revision fence and `proxy/update` |
| Domain filtering of batch reads | `batchItems` currently projects config/content without caller-domain filtering | Filter routing items by `proxy/read` and keep aggregate counts scoped |
| Active-instance lifecycle routing rule | The direct browser path now refuses a recreating save unless the node confirms a stop; the shared stage RPC/UI still do not exist | Hostname-only renames stay immediate; a mode switch remains a draft while active. Add the shared Schedule/Add surface when the batch RPC lands |
| Staged route apply/rollback | The direct path now has a bounded restore, but the shared publisher's staged submit/compensation/uncertain-outcome path does not exist | Use `ClaimServerRouting` plus the `PlanFor` recreation decision and previous-payload restore in that publisher |
| Listener/`ProxyPort` consistency | Pre-existing direct-path gap | Update the port alongside the listener or prove a container recreate is unnecessary |
| Browser and live acceptance | No shared stage UI; the 8107 instance must stay on its current cut | Exercise after the shared batch and UI land, at the exact candidate SHA |

## Verification

Focused checks run from the checkout root on 2026-12-04:

```text
go test ./internal/routingpatch -count=1
go test ./internal/db -count=1
go test ./internal/rpc/services -run 'TestProxy|TestUpdateServerRouting|TestLifecycleRPCPersistsPartialRecreationAfterCancellation' -count=1
go test ./internal/rpc/services -skip 'TestCreateServerAllowsModrinthProjectWithServerSupport' -count=1
go vet ./internal/routingpatch ./internal/db ./internal/rpc/services
```

Result: `internal/routingpatch` and `internal/db` passed in full; the focused
proxy/routing tests passed; the whole services package passed with only the
named test skipped; `go vet` was clean.

The claim/compensation follow-up reruns the same commands and adds focused
coverage for a real claim conflict after the pre-check, claim error mapping,
case-insensitive hostname ownership, a concurrent same-hostname claim, refusal
of a blank/corrupt staged base, a later claim surviving the narrow recreation
and completion writes, and prior-routing restoration after a definite Docker
failure. Those are direct-path and helper tests only; they do not demonstrate a
staged routing item or a batch publisher.

`TestCreateServerAllowsModrinthProjectWithServerSupport` fails on this host
because port `25585/tcp` is already in use. The same test fails when run alone,
does not touch the routing code, and is recorded as an unrelated environment
failure, not as a passing check. Skipping that one test is the isolated
remainder of the package, not a waiver for the routing code.

This is source and fixture coverage only; no Docker daemon, RPC server, browser
or live instance was exercised. No hosted CI was awaited, no GitHub/Jira write
was made, and the 8107 review instance was left untouched.
