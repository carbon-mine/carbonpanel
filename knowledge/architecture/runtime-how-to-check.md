---
type: Architecture
title: "Runtime model — How to check + Read next"
description: "Detailed guidance on how to check."
status: stable
owners: [oss-runtime]
code_refs: [internal/app/panel, internal/rpc, internal/proxy, internal/db, internal/docker, internal/docker/resource_enforcement.go, internal/integration/runtimeprofile, web/src/lib/utils/resource-enforcement.ts, internal/platform/files, internal/scheduler, internal/operation, internal/reconciler, web]
sources:
  - title: Parent concept
    resource: runtime.md
  - title: Server troubleshooting
    resource: ../../website/src/content/docs/troubleshooting.md
---
# How to check

Reconciliation reads timestamped logs from the current boot for fatal loader
diagnostics, including after the container exits during boot. Operator
shutdown and Docker's OOM classification take precedence.
Optional dependency recommendations remain console warnings.
Server reads retain a recorded error when Docker reports a stopped
container. A recorded stop or a healthy running container clears the error
display.

```sh
go build ./...
go vet ./...
go test ./...
```

# Read next

- [RPC contract](rpc-contract.md)
- [Persistence](persistence.md)
- [Scheduler](scheduler.md)
