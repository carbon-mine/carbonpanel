---
type: Decision
title: Scheduled memory changes
description: Memory is a typed next-restart runtime field with owning-node capacity admission, publication revalidation, and exact-MB review.
status: stable
owners: [oss-runtime]
code_refs:
  - internal/domain/jvmmemory
  - internal/db/staged_runtime.go
  - internal/db/models.go
  - internal/rpc/services/server.go
  - internal/scheduler/scheduler.go
  - internal/staging/apply.go
  - internal/rpc/services/server_runtime_memory_test.go
  - web/src/lib/features/servers/server-edit-intent.ts
  - web/src/lib/features/servers/server-field-scheduling.ts
  - proto/carbonpanel/v1/server.proto
sources:
  - title: Typed runtime patches in the one staged batch
    resource: staged-runtime-patch.md
  - title: Staged server updates
    resource: ../invariants/staged-updates.md
  - title: Schedulable operations matrix
    resource: ../../docs/research/schedulable-operations-matrix.md
---

# Choice

`ServerRuntimePatch.memory` is the container allocation in MiB. Proto
presence distinguishes an absent field from an explicit value; zero or a
negative value is refused. Memory is an engine field, so it uses the one
next-restart runtime item and requests a container replacement.

Overview and the typed adapter share `validateServerMemoryMb`. Only positive
whole int32 values can stage. Invalid input stays in the draft with a reason.
An increase uses the owning node's capacity check before staging. A decrease
can stage without that check. A refusal leaves the draft editable.

Publication checks the staged base, applies the runtime field and mirrors
`memory`, `max_memory` and `init_memory` in `ServerConfig`. Admission refuses a
config edit that overlaps any of those mirrors, in either direction, so one
batch cannot carry two descriptions of one value; the check is stage-time only,
so rows staged by earlier builds still publish in the existing config-then-
runtime order. It revalidates capacity before applying config items or replacing
the container. A refusal keeps the mixed batch staged and restores the runtime
and exact prior mirrors, including NULL values. Compensation respects newer
mirror writes and a missing config row. Older applied rows use best-effort
recalculation. On success the container limit and environment use the staged value.

# Consequences

A confirmed stopped immediate save keeps the historical `UpdateServer` memory
path. While active, memory is schedule-only and joins the typed Next restart
batch; ports, max players and Docker overrides stay stopped-only. The staging
dialog and Overview card review render `Memory: <N> MB` from the stored item
summary. Lifecycle paths share the same revalidation and compensation.

# Read next
- [Typed runtime patches in the one staged batch](staged-runtime-patch.md)
- [Overview server-edit field intent](server-edit-field-intent.md)
