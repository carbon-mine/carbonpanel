---
type: Decision
title: Scheduled update dashboard card
description: The open staged batch appears as one compact card at the top of the server view, reviewed through the same dialog used to create it, while telemetry stays in the runtime grid.
status: stable
owners: [oss-runtime]
code_refs:
  - web/src/routes/servers
  - web/src/lib/components/server-ui/ScheduledChanges.svelte
  - web/src/lib/components/ScheduleChangesDialog.svelte
  - web/src/lib/stores/scheduled-batch.ts
  - web/src/routes/servers/scheduling-flow.dom.test.ts
  - web/src/routes/servers/scheduling-ui.contract.test.ts
  - web/src/routes/servers/scheduled-dashboard.dom.test.ts
sources:
  - title: Staged server updates
    resource: ../invariants/staged-updates-rule.md
  - title: Design system contract
    resource: ../../docs/design-system/README.md
---
# Choice

The open batch is one compact **Scheduled update** card at the top of the server
view, outside the collapsible Runtime metrics grid. The headline is the apply
window; the count is supporting text; **Review schedule** is the only action.
With no open batch the card is hidden without an empty placeholder or gap. A
pending card keeps the neutral surface with a subtle `border-warning/50`; status
text and read-error/destructive styling are unchanged. Resource telemetry keeps
its original second-row runtime-grid position beside Engine specs, and the
runtime/world tiles keep theirs. One `ScheduleChangesDialog` creates the batch
from the floating bar and reviews it here.
# Review rules

Edit mode adds an optional review section that lists labelled rows and offers
per-row removal plus whole-batch deletion. Removal is the only content edit: no
value edits or adds. Each destructive action confirms inline inside the one open
modal, so a second `CarbonModal` cannot stack a focus trap. Opening the
confirmation focuses its danger action; cancelling returns focus to the control
that opened it. Closing is blocked while a removal is in flight. Removing the
last item closes the batch and hides the card, but the dialog stays to state the
empty result. An open batch returns focus to the Review trigger; when that
trigger is gone or unfocusable, closing lands on the runtime disclosure trigger,
which stays visible when the metrics grid is collapsed.

Window edits reuse the batch id and revision fence. A stale removal is refused,
refreshed to the replacement (or empty state), and reported inline; an open
editor re-seeds rows and window. A legacy cron batch is review/removal only.
# Alternatives rejected

- Keeping the old Overview list duplicated the batch; a full-width card wasted
  the row when no batch existed.
- Pairing the card with telemetry at the top moved telemetry out of its runtime
  grid position and made a hidden telemetry heading the focus fallback.
- A second modal stacked focus traps, and value edits would silently retarget
  staged work the operator did not review.
# Consequence

The route owns placement, the card owns the read and batch mutations, and the
dialog stays the one create/edit surface. Scheduling remains one open batch with
one window, scoped to the existing store and revision identities.
