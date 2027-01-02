---
type: Decision
title: Former public runtime profile contract
description: Docker runtime and storage checks share one private implementation and a test-only contract suite.
status: deprecated
owners: [oss-runtime]
code_refs:
  - internal/integration/runtimeprofile
  - internal/testkit/runtimecontract
  - internal/docker/runtime_profile.go
  - internal/docker/client.go
sources:
  - title: Runtime model
    resource: ../architecture/runtime.md
  - title: Container privileges
    resource: ../invariants/container-privileges.md
---

# Superseded public contract

The public package let external callers share checks without importing Panel's
Docker client. The [Go module boundary](go-module-boundary.md) replaces that
contract. External callers cannot follow an internal package move; retain the
prior pin until they have a replacement.

`internal/integration/runtimeprofile` now checks effective Docker config,
image bootstrap, world ownership, and storage admission. Panel's create path is
the caller in this repository. The package takes a resolved container request
and daemon capability flags. It does not import the panel database, RPC
handlers, sessions, or transport protobuf.

# Alternatives

- Copying the file elsewhere would fork the issue codes and the layer-cap
  versus admission distinction.
- Exporting all of `internal/docker` would publish single-tenant create,
  override, and daemon client behavior that other callers must not take.

# Consequence

Add findings in `internal/integration/runtimeprofile` and cover them in
`internal/testkit/runtimecontract.RunContract`. Only tests import the suite.
Panel keeps operator overrides, permissions, and the Docker client. Admission
numbers and policy decisions stay with the caller. The runtime model states
which caps the daemon actually applies. Loader and content validation stay in
`internal/minecraft`.
