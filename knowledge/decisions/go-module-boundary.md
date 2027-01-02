---
type: Decision
title: Go module and generated client boundary
description: External Go consumers import protobuf and Connect clients from carbonmine.dev/panel, not Panel implementation packages.
status: stable
governance: constraint
owners: [oss-runtime]
code_refs:
  - go.mod
  - proto/carbonpanel/v1
  - buf.gen.yaml
  - gen/go
  - internal/domain
  - internal/integration
  - internal/platform
  - internal/testkit
  - internal/indexers/fuego
sources:
  - title: Repository layout and dependency direction
    resource: ../../docs/adr/0061-repository-layout.md
  - title: Go module migration
    resource: ../../docs/development/go-module-migration.md
---

# Public contract

Use one root module, `carbonmine.dev/panel`. Generate both imports from
`proto/carbonpanel/v1` with [the pinned generators](proto-generation.md):

- `carbonmine.dev/panel/gen/go/carbonpanel/v1` for protobuf messages.
- `carbonmine.dev/panel/gen/go/carbonpanel/v1/carbonpanelv1connect` for Connect.

The Go import change does not rename `carbonpanel.v1`, its services or
procedures, or change field numbers or wire semantics. Prefer Connect for typed
operations; documented HTTP interfaces remain separate. These bindings are not
an SDK. Product release tags do not determine the protocol version.

# Private owners

- `internal/domain` owns JVM memory policy (`jvmmemory`) and loader matching
  (`loadersearch`). String deduplication stays with `internal/indexers/fuego`.
- `internal/platform` owns `files`, `upload`, `download`, `egress`, `dockerlogs`
  and `logger`. Keep the decoder and file primitives independent of generated
  types. The logger uses them for typed console entries.
- `internal/integration` owns Minecraft output parsing (`mcstatus`), RESP
  (`routing`) and Docker admission (`runtimeprofile`). Production code must
  not import the fixtures in `internal/testkit/runtimecontract`.

# Consumer cutover

Follow the [migration guide](../../docs/development/go-module-migration.md).
Preserve old tags. Check `go list -deps -test ./...` in each consumer: Cloud's
legacy `v1.0.40` logger pulls in the old protobuf types. Stay pinned until the
whole graph can switch; never link both sets of descriptors in one process.

HTTPS `?go-get=1` at the module root and a nested package must advertise
`carbonmine.dev/panel git https://github.com/carbon-mine/carbonpanel`.
Neither discovery nor a local compile proves release availability. Verify a
fetchable revision in fresh external modules, direct and through a proxy,
with `GOWORK=off`, empty caches and no replacements, building both imports.
