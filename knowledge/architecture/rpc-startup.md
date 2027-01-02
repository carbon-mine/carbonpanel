---
type: Architecture
title: Panel RPC startup and recovery
description: Service assembly and route registration are separate from interrupted deletion, restore and world binding recovery.
status: stable
owners: [oss-runtime]
code_refs: [internal/app/panel, internal/rpc/server.go, internal/rpc/startup.go, internal/transport/connect, internal/transport/http, internal/rpc/services, internal/platform/download, internal/platform/upload, internal/transport/websocket, internal/playeradapters, internal/worldlib, internal/auth/oidc.go, internal/command, internal/scheduler, internal/module]
sources:
  - title: Operator recovery
    resource: ../../docs/operations/runbook-server-operations.md
---
# Panel RPC startup and recovery

The panel owns the store, client pool and scheduler. It binds the configured
listeners without serving, checks TLS, and runs runtime recovery before RPC
construction. Verify inventory before resuming saves; resume saves before
independent staging scans. `rpc.NewServer` bounds OIDC discovery and builds one service
graph. Build Connect handlers with logging outside authentication. The HTTP
route table mounts prebuilt handlers on a fresh mux; keep World View ahead
of the SPA and private NodeControl off this listener. Never start recovery,
workers or planner installation while mounting routes.

`Server.Start` checks database readiness and runs the following once:

1. Resume unambiguous server dispositions using their recorded data policy.
   Record removal even after cancellation; a failed write retains the lock.
   Resolution retires a pending full delete as `settled` / `operator_released`,
   not a successful deletion. Older recovery scans skip it. Only a fresh
   explicit choice can start a new deletion. Both resolution RPCs must
   respect live lifecycle transitions. Refuse unknown phases before mutation.
   Startup cancellation must not escalate parent or child stops to kills.
   Only deletion accepts an absent container when stop and inspect both
   return not found. Recheck sidecars even on retries; never force removal.
   Claim and resolution take the SQLite writer lock before reading state.
2. Reconcile interrupted restores without clearing active world locks.
3. Check retained world bindings on the owning endpoint. Ambiguous state
   requires operator review, not an automatic repeat of the mutation.

A failed mandatory scan or cancelled start does not admit traffic. Close the
instance and start a fresh one; concurrent starts share the first attempt.
After recovery, start transfer cleanup, file and player workers and the hub.
The panel then starts runtime producers, scheduling, metrics and serving.
Keep the startup signal watcher active through proxy and module route restoration
and synchronous scheduler recovery. An invalid stored endpoint generation
blocks capacity-checked starts, world binds and reconciler recreation, not
panel startup. Backup and snapshot recovery can restart directly; verify
the endpoint before retrying. Never recreate a missing world manually.

On shutdown, fence new work, end hijacked connections and stream sessions,
drain admitted requests before retiring player adapters, then join the jobs
handlers launched. If HTTP grace expires, interrupt service-owned file I/O
before waiting for handlers. Release transfer managers and log followers
before closing the pool or database. A deadline is not evidence that a
worker has exited.

`module.Manager.CloseWorkers` fences and joins hooks and delayed init on
all exits. An interrupted start retains pending setup. Admitted worker stops
keep their graceful window; cancellation is not permission to force-kill.
Only orderly shutdown calls workload `Stop`, including observation of
unresolved starts against their exact recorded container.
