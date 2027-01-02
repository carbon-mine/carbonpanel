---
type: Invariant
title: "Container privileges — Rule + Why + How to check"
description: "Do not add privileged, broad capabilities, host mounts or a writable Docker"
status: stable
owners: [oss-runtime]
code_refs: [internal/docker, internal/integration/runtimeprofile, internal/testkit/runtimecontract, deploy/panel/Dockerfile.carbon-panel, deploy/release/Dockerfile.release, deploy/geyser/Dockerfile.geyser, deploy/status/Dockerfile.status, deploy/mcp/Dockerfile.mcp, scripts/review/fixtures/mcp/Dockerfile.mcp-mock]
verified: { by: agent:codex, at: 2027-01-02 }
sources:
  - title: Parent concept
    resource: container-privileges.md
---
# Rule

Do not add `privileged`, broad capabilities, host mounts or a writable Docker
socket to a game container outside an explicitly documented and tested operator
override. The default hardening must remain the baseline, and any change must
test the effective configuration after overrides are applied.

# Why

Each Minecraft server is an isolation boundary. A container that can reach the
host or the Docker socket can escape that boundary.

# How to check

- Inspect the effective config after overrides, not only the defaults.
  `Client.CreateContainer` calls `DescribeRuntime` on the resolved request and
  `PreflightProfile` refuses fatal findings before daemon create. The rules in
  `internal/integration/runtimeprofile` have no Panel database, handler or
  protobuf dependency. Keep `internal/testkit/runtimecontract` test-only.
- Run `go test ./internal/integration/runtimeprofile ./internal/docker -run '^(TestContract|TestRuntimeQualificationMatrix|TestModuleConfinement.*)$'` for the fixtures.
- A new mount needs a path and a reason; a new capability needs a named
  requirement.
- Do not copy a hardening exemption from one image to another.
