---
type: Decision
title: Immediate save eligibility and partial actions
description: The shared Unsaved changes bar saves only changed fields whose value is a valid immediate write, labels partial saves, and explains each excluded field.
status: stable
owners: [oss-runtime]
code_refs:
  - web/src/lib/features/servers/server-edit-intent.ts
  - web/src/lib/components/server-settings.svelte
  - web/src/lib/components/server-configuration.svelte
  - web/src/lib/components/carbon/CarbonFloatingActionBar.svelte
  - web/src/lib/stores/dirty-sections.svelte.ts
  - web/src/lib/components/server-settings-intent.dom.test.ts
  - web/src/lib/components/carbon/CarbonFloatingActionBar.a11y-dom.test.ts
sources:
  - title: Parent concept
    resource: server-edit-field-intent.md
  - title: Server Configuration is schedule-only while active
    resource: server-configuration-active-schedule-only.md
  - title: Staged updates
    resource: ../invariants/staged-updates.md
---
# Choice

The registry carries one section-owned `saveEligibility` decision: whether any
changed field can be written now, whether the save is only a subset, and the
precise reason for every excluded field. The bar consumes it and never
classifies fields itself. `hasPendingDraft` covers every field still different
from the re-baselined snapshot, so a valid edit typed during the request also
keeps a partial section out of the whole-section success count. When the batch
finishes the bar re-reads each saved section, so a newer edit that arrived while
a later save was in flight also stays out of the fully-saved names.

`planServerEdit` filters the immediate subset by whether the value can be a real
write. A blank name, a cleared port and zero memory or max-players sentinels are
excluded as silent no-ops; remaining valid fields still save. Description and
last-port clears carry their explicit clear flags, so an empty value is never
mistaken for omission; Docker overrides keep their explicit clear. A stopped save
keeps the historical whole-form diff but strips excluded fields, and re-baselines
only what it sent so an invalid draft stays editable. Whitespace-only Name is
shown inline with `aria-invalid`; its sentence is omitted from the footer and bar
while other excluded fields keep their reasons.

Configuration reports schedule-only while not stopped, and a whole immediate
section only after a confirmed stop. A mixed multi-tab action therefore saves
valid overview metadata without claiming Configuration was saved. Name and memory
stay schedule/add eligible after a partial immediate save.

# Consequences

The bar disables Save while any section save or the add action is busy, and it
re-reads the live eligibility before each turn, so an edit or validation change
after the click cannot start a stale request. A partial action is labelled
`Save available` (or `Apply available` with an open batch), never `Apply now`.
A disabled Save and the post-save announcement use the section's exact reason,
not a blanket stop-or-schedule claim. Eligibility does not depend on the
schedule adapter or the batch read, so a failed read cannot block metadata.

Tests cover same-section partials, stopped and active plans, multi-tab actions,
an existing batch, invalid/no-op values, refusal, retry and edit mid-flight.
