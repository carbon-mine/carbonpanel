---
type: Decision
title: Routing browser saves require a confirmed shutdown before recreation
description: A hostname-only routing rename stays immediately savable, but a browser save whose effective update recreates the container requires the owning node to confirm the server is stopped.
status: draft
owners: [oss-runtime]
code_refs:
  - internal/rpc/services/proxy.go
  - internal/rpc/services/proxy_routing_stop_guard_test.go
  - proto/carbonpanel/v1/proxy.proto
  - web/src/lib/components/server-routing.svelte
  - web/src/lib/components/server-routing.dom.test.ts
sources:
  - title: OSS-523
    resource: https://carbonpanel.atlassian.net/browse/OSS-523
  - title: OSS-508 routing schedule adapter
    resource: ../../docs/research/oss508-routing-schedule-adapter.md
  - title: Server Configuration schedule-only policy
    resource: server-configuration-active-schedule-only.md
---
# Choice

`UpdateServerRoutingRequest.require_stopped` is the explicit browser guard. The
Routing section sets it on every save. The backend recomputes the effective
update: a hostname-only rename that keeps the existing listener does not recreate
the container and stays eligible while the server runs. A proxy-mode or listener
change that will recreate the container requires the stored status to be
`stopped` and, when a container exists, the owning node to report that container
stopped. That check runs under the per-server lifecycle transition before the
routing claim, route removal or any Docker mutation.

A caller that omits the field keeps the historical direct-update behavior, so
MCP and other integrations are not forced onto the browser lifecycle gate. The
field is additive, not a new RPC or a second routing model.

# Consequences

- A stale browser that saw a rename cannot turn a now-mode-changing update into
  a live restart: the node observation, not the cached status, decides.
- A mode switch while the instance is active stays an unsaved Routing draft with
  a visible reason; Routing registers `saveReady`/`saveEligibility` and no
  schedule closure or schedule-ready action.
- The hostname decision is derived from the current input and latest route list:
  own-server routes never conflict, a late duplicate blocks save visibly, and a
  delayed server AlreadyExists reply is scoped to the submitted hostname so it
  cannot block a different newer draft. A refusal for the current draft stays on
  the field with focus and a partial-save reason.
- The visible stop/invalid/conflict reason lives in the Routing header and is the
  input's `aria-describedby`, so the fixed bar cannot hide it at narrow widths.
  The form reserves the bar's covered height and measures a focused field against
  the bar's top edge because the narrow bar can exceed the form scrollport.
- A stale-status refusal the RPC interceptor already toasted is not repeated by the section or bar.
- An emptied hostname previews the server-name default, not the previously saved
  hostname, so a deliberate clear does not look like an active value.
- Only `SERVER_STATUS_STOPPED` is treated as stopped in the UI; the backend
  observation remains authoritative.
- The shared registry's `saveEligibility` contract carries this section's
  precise blocker into the common bar, so the bar labels a partial save without
  growing a Routing-specific classification. The backend guard does not depend
  on that presentation contract.
