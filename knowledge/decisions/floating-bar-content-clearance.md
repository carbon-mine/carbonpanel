---
type: Decision
title: Floating bar content clearance
description: Form scrollports reserve the floating save/undo bar's published height so focused fields and in-header refusal reasons stay above it.
status: stable
owners: [oss-runtime]
code_refs:
  - web/src/lib/features/servers/floating-bar-clearance.ts
  - web/src/lib/components/server-ui/ServerTabPanel.svelte
  - web/src/lib/components/server-settings.svelte
  - web/src/lib/components/server-routing.svelte
  - web/src/lib/components/server-configuration.svelte
  - web/src/routes/servers
  - web/src/routes/servers/scheduling-ui.contract.test.ts
  - web/src/lib/components/server-ui/ServerTabPanel.dom.test.ts
sources:
  - title: Frontend change
    resource: ../workflows/frontend-change.md
---
# Choice

The fixed Unsaved changes bar publishes its covered height as
`--carbon-floating-bar-clearance` while mounted, and server-detail forms consume
that token instead of owning copies of the bar geometry. The Overview, Routing
and Configuration form bodies opt into the shared `ServerTabPanel`
`reserveFloatingBar` contract, which adds the clearance as scroll padding plus a
trailing spacer. Overview's own inner scrollport repeats the same reservation.

A focused field is revealed against the bar's measured top edge after native
focus scrolling and again whenever the bar mounts or republishes its height.
Routing's in-header refusal reason is outside the form scrollport, so it has a
separate page-level reveal when it appears or when the bar mounts with it
already on screen. The page also reserves the clearance after its tab content so
the outer scroll container can always move a header reason clear.

# Consequence

Focused fields and in-header stop-guard reasons stay fully above the bar on a
narrow viewport without manual scrolling. The focus anchor chip sits in the gap
above the bar instead of over the page heading. Save eligibility, the bar's
controls and the focus-restoration target are unchanged; only the scroll and
anchor placement follow the published clearance. The contract and real-DOM
tests pin the token use, spacer placement and both reveal paths.
