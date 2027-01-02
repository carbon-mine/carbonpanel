---
type: Architecture
title: "Runtime model — Shape + Listeners + Build boundary"
description: "internal/app/panel owns daemon startup, listeners and cleanup; web/embed.go embeds the console build without the demo."
status: stable
owners: [oss-runtime]
code_refs: [cmd/carbon-panel, internal/app/panel, internal/rpc, internal/proxy, internal/db, internal/docker, internal/docker/resource_enforcement.go, internal/integration/runtimeprofile, web/src/lib/utils/resource-enforcement.ts, internal/platform/files, internal/scheduler, internal/operation, internal/reconciler, web, web/embed.go]
sources:
  - title: Parent concept
    resource: runtime.md
---
# Shape

`cmd/carbon-panel` calls `panel.Run` in `internal/app/panel` and exits with its
status. `configure` handles one-shot commands or opens SQLite and Docker for
serving. `Run` unwinds registered resources in reverse order on return, including
partial startup. Workers registered with `lifecycle.worker` are cancelled and
joined before earlier resources close. Startup or listener failure is not an
operator request to stop managed containers.

`servePanel` binds both configured sockets and validates enabled NodeControl
TLS before runtime assembly. `buildRuntime` recovers interrupted operations and prepares the shared
storage resolver. A missing worker image leaves transport-only storage unavailable.
One [node admission coordinator](server-lifecycle-policy.md) serves the runtime,
RPC services and reconciler. `rpc.NewServer` checks its required inputs before
[RPC recovery](rpc-startup.md). Even a disabled proxy needs its manager for configuration;
freeze and deep sleep report unavailable without their respective managers.
The panel attaches handlers with the prepared credentials before `startRuntime`.
Losing NodeControl leaves the panel available. Only [orderly shutdown](../../docs/operations/runbook-server-operations.md#stop-the-panel) stops managed workloads.
Drain handlers and join producers before scanning. Mark stops uncertain before dispatch. Allow time to save; require exit of the recorded container on its node for recovery.
Scheduler and snapshot rollback borrow one pool. Log followers join before it closes.
The pool fences acquisition and joins probes and network setup before client and store disposal.

The Docker event supervisor refreshes its node set while it runs, including
each node's endpoint generation. A changed generation replaces that node's
watcher. A node whose client cannot
be resolved is stale and does not stop the others. A full event buffer drops
the event instead of stalling that node's stream. The periodic sweep reads
the container again, so a dropped or reordered event does not leave status,
the proxy route, or log subscriptions stuck. Failing healthchecks while a
server is still starting keep the boot status; only a running server adopts
unhealthy, which the console renders as degraded yellow rather than error red.
A game process that dies inside a live container is detected from the current
boot's log tail (hard-dependency failures, the image runner's exit report)
and recorded as error with a human-readable reason, which the console shows
on the status tile.

# Listeners

- `:8080` — Connect-RPC, HTTP and the WebSocket hub.
- `:25565` — the public TCP proxy. See [proxy](proxy.md).
- Opt-in `node_control.listen_addr` (disabled by default) — dedicated direct
  TLS 1.3 / mTLS listener serving `NodeControlService`; never mounted on `:8080`.

# Build boundary

`web/embed.go` embeds `all:build` relative to the Go package in `web/`.
The tracked `web/build/.gitkeep` lets Go tests compile without a frontend
build. Run `bash scripts/web-build.sh` from the repository root before a
production Go build. The separate `web/demo-build/` is not embedded.
