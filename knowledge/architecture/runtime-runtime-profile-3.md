---
type: Architecture
title: "Runtime model — Runtime profile (part 3)"
description: "Server.resource_enforcement carries that view to the console: requested"
status: stable
owners: [oss-runtime]
code_refs: [internal/app/panel, internal/rpc, internal/proxy, internal/db, internal/docker, internal/docker/resource_enforcement.go, internal/integration/runtimeprofile, web/src/lib/utils/resource-enforcement.ts, internal/platform/files, internal/scheduler, internal/operation, internal/reconciler, web]
sources:
  - title: Parent concept
    resource: runtime.md
---
`Server.resource_enforcement` carries that view to the console: requested
versus effective memory, `memory_enforced` only after `/info` qualification,
`world_disk_enforced` never from storage-opt, and the named warning codes.
The OSS console labels RAM as configured, advisory, or enforced from those
codes (`memoryLimitCopy` / `worldDiskCopy`); frontend tests fail if a warning
is treated as a hard cap. `storage.world_quota_mb` is shown as admission, not
kernel enforcement. OOM versus forced-stop stay distinct via `status_reason`
(`exitFailureCopy`).

`DockerOverrides.memory_limit` is MiB in the visual and JSON editors, protobuf
and stored overrides. Docker configuration converts it to bytes once for
`Memory` and `MemorySwap`. Scale alone cannot identify values saved by older
visual editors, so an upgrade preserves the stored value.
