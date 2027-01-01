<!--
SPDX-License-Identifier: MPL-2.0
This Source Code Form is subject to the terms of the Mozilla Public
License, v. 2.0. If a copy of the MPL was not distributed with this
file, You can obtain one at https://mozilla.org/MPL/2.0/.
-->

# ADR 0061 - Repository layout and dependency direction

Status: Accepted as the migration target for OSS-580. This decision does not
move code or authorize a public break.

## Context

A scheduled start and an interactive start must enforce the same lifecycle
rules. Splitting the files in `internal/rpc/services` by service name alone
would introduce import cycles between configuration, lifecycle and world
operations. Conversely, hiding everything in `pkg` would break downstream
imports. Choose boundaries by responsibility, then move callers and tests
with their implementation.

## Decision

The left column describes the starting tree. Use the [repository map](../../knowledge/repo-map.md)
for live paths during migration. All destinations below are **proposed**.

| Starting point | Target and reason | Evidence required before cutover |
| --- | --- | --- |
| D1 · A: root Go module, `web/carbon-panel/` | Keep `go.mod` and `cmd/` at root. Flatten the console, embed package and build inputs into `web/`. | WP08: build the console and demo separately and serve the embedded assets. |
| D2 · B: flat subsystems in `internal/` | Six groups under `internal/`, with business capabilities in `domain/<capability>/`. | WP14–31: check imports, registration, recovery order and race selection after each extraction. |
| D3 · B: `landing/`, `docs/carbon-panel/` | One Astro project in `website/` shares presentation with Starlight. | WP09: compare public URLs and rebuild historical pins using their original paths and overlays. |
| D4 · C: `docker/`, `packaging/`, distribution scripts | Group recipes, builds and checks in `deploy/<product>/`. Keep root `docker-compose.yml` and `config.example.yaml`. | WP12: check installer URLs, build contexts, upgrade paths and volume identity. |
| D5 · C: `pkg/proto/` and shared `pkg/` libraries | Generate Go in `gen/go/` and eliminate `pkg/` after consumer migration. Use `gen/typescript/` only with demonstrated consumer or generator need. | WP13: compare both clients and both OpenAPI outputs. Prove downstream builds, including users of non-generated packages, before privatizing anything. |
| D6 · C: module in [go.mod](../../go.mod) | Establish `carbonmine.dev/panel` discovery **before** changing module or consumer imports. | WP13: verify root and subpackage discovery, fresh direct and proxy fetches and external builds. Keep old imports if any check is inconclusive. |
| D7 · D: `internal/rpc/` mixes adapters and operations | Retire the entire tree in favor of thin adapters and shared domain operations. | WP16–30: compare mounted procedures, refusal behavior and recovery for every caller before removing old paths. |
| D8 · D: compatibility code across layers | Retire only demonstrably obsolete behavior. Leave protocol redesign to OSS-605 and SDK work separate. | WP33–36: reconcile consumer evidence, install and upgrade checks, and rollback before retirement. |

### Allowed dependencies

- `app` constructs the graph and orders startup and recovery. It wires
  `transport` adapters to operations, not the reverse.
- `transport` decodes requests, invokes `domain` and translates results.
  `domain` owns policy, sequencing and the interfaces it consumes.
- `platform` supplies infrastructure such as persistence. `integration`
  adapts external systems. Both can implement domain interfaces without
  the domain importing their concrete implementations.
- `testkit` supplies reusable fixtures to tests only. Production packages
  must not import it.

For example, a scheduled job and a Connect handler should both call the
same start operation. The operation asks a narrow runtime interface to
start the server; the Docker adapter implements it. Neither the scheduler
nor the domain should construct a Connect request. An acyclic import graph
does not prove that admission precedes dispatch or that a transition is
released safely. Exercise contention and uncertain outcomes separately.

## D5 — Public surface

1. Keep application implementation private by default.
2. Expose supported contracts to external integrations, including protobuf, Connect and documented HTTP interfaces.
3. Pin generators and verify reproducible outputs with drift checks.
4. Dissolve generic utility packages into actual owners.
5. Keep SDK design, release and maintenance separate from OSS-580.

## D7 — Domain implementation

1. Keep domains independent of HTTP, WebSocket and Connect wrappers. Prefer mapping at the edge and justify shared generated values.
2. Give each operation one authoritative implementation across interactive, scheduled and recovery callers.
3. Define small interfaces at the consumer when the seam has real value.
4. Use dedicated operations for substantial coordination, persistent tracking, recovery, side effects or independent testing. Keep simple actions together.
5. Construct mandatory dependencies explicitly and inject shared coordinators once. Avoid mutable registries and global service locators.
6. Return transport-independent failures and translate at the adapter. Distinguish absent, denied, unavailable and uncertain outcomes.
7. Name the owner of authorisation, validation, claims, durable intent, dispatch, observation, outcome and safe release. Preserve each operation’s ordering.
8. Use ordinary Go functions, structs and interfaces. Avoid mandatory buses, CQRS, mediators, base services, generic repositories and uniform folder templates.

## D8 — Compatibility

1. Allow internal changes when callers and tests migrate together.
2. Identify the consumer, owner and supported purpose of each public contract.
3. Default to ConnectRPC for typed operations. Require an explicit reason for another HTTP interface.
4. Give each temporary adapter a purpose, consumer, replacement, removal condition and regression test.
5. Keep service identities, field numbers and wire semantics stable unless a separately versioned migration is deliberate.
6. Document old behaviour, replacement, consumers, migration steps, release and recovery for each public break.
7. Set deprecation windows by consumer impact. Retire proven unused private commands directly.
8. Protect worlds, configurations, databases, backups, identities, encryption material, enrolments, staged work and journals. Require explicit migration and interruption recovery for format changes.
9. Separate protocol versions from application releases. Coordinate release policy with OSS-584.

## Consequences

Intermediate commits may have both layouts but must not have two authorities
for one operation. Update [DESIGN.md](../../DESIGN.md), its five runtime seam
checks and the repository map in the same change as each move. If a consumer
or data migration cannot be verified, keep the existing contract. Revert a
failed move with its caller, selector and documentation changes; a Git revert
alone cannot recover a migrated database or a published import path.
