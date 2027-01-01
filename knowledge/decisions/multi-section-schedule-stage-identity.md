---
type: Decision
title: Multi-section schedule stage identity
description: Overview and Configuration stages in one run continue on the batch id and revision the previous successful staging mutation acknowledged, never on a later read.
status: stable
owners: [oss-runtime]
code_refs:
  - web/src/lib/features/servers/schedule-stage-identity.ts
  - web/src/lib/components/carbon/CarbonFloatingActionBar.svelte
  - web/src/lib/components/server-configuration.svelte
  - web/src/lib/components/server-settings.svelte
  - web/src/lib/features/servers/server-field-scheduling.ts
  - proto/carbonpanel/v1/config.proto
  - internal/db/staged_config.go
  - internal/rpc/services/config.go
sources:
  - title: Parent concept
    resource: server-configuration-batch-read-fencing.md
  - title: Staged updates
    resource: ../invariants/staged-updates.md
---

# Choice

A first batch can start with the typed Overview runtime stage or the
transaction-backed Configuration stage. Each section's schedule closure returns
the batch identity its own successful mutation committed. The runtime stage
reads that receipt from the staging transaction rather than a later open-batch
read, so a concurrent discard or replacement cannot hand it another writer's
batch; `UpdateServerConfigResponse` adds the same minimal batch id and revision
for the config stage, without staged payloads and additively for mixed-version
callers.

The floating bar starts from the reviewed identity. After each successful stage
it advances only to the acknowledged identity: a first stage may name the batch
it created, an open batch may acknowledge a successor revision for that same id,
and a batch closed by its own mutation may be replaced only when the run started
with no reviewed batch. A different non-empty id, an older revision, or an empty
id carrying a revision is refused before the next section is sent. A missing
receipt from a mixed-version server keeps the reviewed identity for an append but
refuses to invent a new first-batch id while drafts remain.

A final stage may legitimately close the reviewed batch: staging a runtime value
back to its live base removes the last item, so the backend returns an empty
batch identity after a successful no-op stage. When no eligible section remains,
that empty receipt is success and the run finishes normally. Closure before the
final section, or any invalid, stale or foreign acknowledgement, still refuses
the remaining sends.

# Consequences

A later GET is never used to adopt a batch for the next section, so a concurrent
replacement cannot capture the rest of the run. A refusal stops the run with the
remaining sections still dirty and refreshes the batch for review; a stage that
already succeeded is not undone. The bar's busy and cross-server guards remain
in force for every section.
