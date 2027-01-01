---
type: Decision
title: Policy and schedule adapter boundaries
description: Task definitions, backup policies and player access actions stay on their own surfaces until a typed planner has a durable destination, domain grant, concurrency key and inverse.
status: stable
owners: [oss-runtime]
code_refs:
  - internal/db/staged_config.go
  - internal/db/staged_content.go
  - internal/staging/apply.go
  - internal/scheduler/backup.go
  - internal/rpc/services/task.go
  - internal/rpc/services/backup.go
  - internal/rpc/services/player.go
  - web/src/lib/components/server-tasks.svelte
  - web/src/lib/components/server-backups.svelte
  - web/src/lib/features/players
sources:
  - title: OSS-507 policy and schedule adapters
    resource: ../../docs/plans/oss507-policy-schedule-adapters.md
  - title: Staged server updates
    resource: ../invariants/staged-updates-rule.md
---
# Choice

The one open update batch stays limited to panel-owned config diffs and staged
content/module bytes published at a restart/time/idle window. Task definitions,
backup retention and player access actions do not join it through a generic
payload or a new ad-hoc item kind.

A later adapter is admitted only with all of: a typed planner identity, a
durable destination and expected base, its own `resource/action` grant (plus
runtime/access capability where relevant), transactional concurrency keys, an
item-level value revision, and a defined definite/uncertain compensation path.
A plan that declares no safe inverse is refused rather than given an empty
rollback. The merged typed runtime contract (#839) remains Server-only; the
Backup-policy destination check is recorded in
[Backup policy batch destination](backup-policy-batch-destination.md).

# Alternatives rejected

- Reusing the task cron/interval/event schedule inside the batch would create a
  second scheduling authority for one definition.
- Deferring backup retention to a restart window uses the wrong trigger and
  cannot undo a restore or delete.
- Writing allowlist/op/ban changes as config diffs would treat an observed
  `PlayerAccessState` snapshot as authoritative and bypass the negotiated player
  adapter and its permission.
- Adding a switch branch or a client-supplied RPC payload to the publisher is
  the speculative generic apply this boundary forbids.

# Consequences

Tasks and Backups keep their existing editors and manual actions; Players keeps
its typed live actions. No Schedule/Add control appears on those tabs until
OSS-510 supplies typed admission and item-level publication, with OSS-508 for
recoverable outcomes. A stale item is refused or refreshed, never retargeted;
destructive data operations remain separate from settings.
