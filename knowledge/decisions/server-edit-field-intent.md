---
type: Decision
title: Overview server-edit field intent
description: Overview classifies changed fields as immediately safe, schedulable runtime or stopped-only; footer and bar share one plan.
status: stable
owners: [oss-runtime]
code_refs:
  - web/src/lib/features/servers/server-edit-intent.ts
  - web/src/lib/features/servers/server-field-scheduling.ts
  - web/src/lib/components/server-settings-snapshot.ts
  - web/src/lib/components/server-settings.svelte
  - web/src/lib/components/carbon/CarbonFloatingActionBar.svelte
  - web/src/lib/components/ScheduleChangesDialog.svelte
  - web/src/lib/stores/dirty-sections.svelte.ts
  - web/src/lib/features/servers/server-edit-intent.test.ts
sources:
  - title: Stable 2.2 schedule-only design
    resource: https://carbonpanel.atlassian.net/browse/OSS-511
  - title: Schedulable operations matrix
    resource: ../../docs/research/schedulable-operations-matrix.md
  - title: Staged updates
    resource: ../invariants/staged-updates.md
---
# Choice

`server-edit-intent.ts` classifies changed Overview fields. `metadata` (name,
description, lifecycle, idle policy) saves immediately. `runtime` (MC version, mod
loader, loader pin, Docker image, memory) schedules while active. `stopped-only`
(ports, max players, extra ports, Docker overrides) stays a draft with a reason.

The cached `SERVER_STATUS_STOPPED` selects the stopped path; the UI does not claim
authoritative confirmation and the backend re-checks the owning node before a
stop-only write. Every other status takes the active, fail-closed branch. Both
branches send only changed fields: OSS-509 omits untouched `max_players`, ports
and overrides while stopped; an active save sends only changed metadata.

Name saves immediately and schedules. Name and runtime both use the OSS-510 typed
Server patch, which admits only Next restart, so a name-only schedule is
Next-restart-only too. Appending to a window is refused rather than retargeted,
and a batch holding an OSS-510 `runtime` item locks its window editor to Next
restart. Configuration-only batches keep `next_restart`, `at_time` and `idle`.

Editable numeric fields share the signed-int32 bound `2147483647`; Max Players is
positive, timeouts accept zero, and an unencodable draft stays raw. Description
and last-port clears use explicit flags; see [explicit clear presence](server-update-explicit-clear.md).
The footer and bar read one plan. The registry exposes `saveReady`,
`saveEligibility`, `scheduleReady`, `scheduleWindowPolicy`, `hasPendingDraft`,
`hasPendingSchedule` and an in-flight flag; a late adapter install re-enables it.
Staging refuses an empty name or non-int32 memory draft.
See [immediate save eligibility](immediate-save-eligibility.md).

# Consequences

Runtime edits are editable while active but have no Apply now path. The default
adapter calls OSS-510's `StageServerRuntimeUpdate` with optional presence,
`NEXT_RESTART` only and the reviewed batch id/revision; it never guesses or falls
back to `UpdateServer`. A stale or incompatible-window refusal keeps the draft
retryable. A memory draft carries the exact MB; a node-capacity refusal shows the
limit. Tests cover the decision, request presence, identity, error mapping and
live publication being out of scope.
