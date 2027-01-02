<!--
SPDX-License-Identifier: MPL-2.0
This Source Code Form is subject to the terms of the Mozilla Public
License, v. 2.0. If a copy of the MPL was not distributed with this
file, You can obtain one at https://mozilla.org/MPL/2.0/.
-->

# Go module migration notice

**Keep your existing pin.** This is a Go source break, not a protocol change
or a release announcement. A successful build from a branch does not qualify a
release. Verify the exact revision you intend to use by both routes below.

| Contract | Previous path | New path |
| --- | --- | --- |
| Module | `github.com/athNdev/carbon-panel` | `carbonmine.dev/panel` |
| Protobuf messages | `github.com/athNdev/carbon-panel/pkg/proto/carbonpanel/v1` | `carbonmine.dev/panel/gen/go/carbonpanel/v1` |
| Connect clients | `github.com/athNdev/carbon-panel/pkg/proto/carbonpanel/v1/carbonpanelv1connect` | `carbonmine.dev/panel/gen/go/carbonpanel/v1/carbonpanelv1connect` |

The `carbonpanel.v1` package, service names, procedure paths, field numbers and
wire semantics stay the same. A [Panel release tag](../releases/README.md#version-domains-and-promotion)
is not a Go module version or a new protocol version.

## Existing dependencies

`github.com/athNdev/carbon-panel v1.0.40` was fetched directly and through the
public Go proxy with matching checksums. A pinned downstream build and focused
tests passed without a local replacement. If you already use `v1.0.40`, keep
that exact requirement and `go.sum`. The tag lacks later additions such as
`pkg/dockerlogs`. Do not substitute it for another tested revision, follow a
branch or use `@latest`.

The new module has no public equivalents of the old implementation packages.
Go prevents external clients from importing Panel's `internal` packages.

- For Panel operations previously coupled to `pkg/files`, `pkg/upload` or
  `pkg/download`, use `FileService` and `UploadService` for control and the
  [documented HTTP endpoints](product-transports.md#http-content-and-integration-surfaces)
  for byte transfers. For Panel console logs use `ServerService.GetServerLogs`.
- These APIs do not replace local file safety checks, `pkg/logger` or
  `pkg/dockerlogs` frame decoding, `pkg/runtimeprofile` admission and contract
  tests, `pkg/routing`, `pkg/mcstatus`, `pkg/strmatch` or `pkg/utils`. Keep the
  compatible pin until the consumer owner has verified a replacement for each
  local dependency, including refusal and recovery behavior. There is no
  calendar cutoff or replacement SDK in this change.

## Conditions for a coordinated switch

1. Run `go list -deps -test ./...` in the consumer module for each supported
   build configuration. At `v1.0.40`, even `pkg/logger` pulls in the old
   protobuf package. **Do not link both generations into one process.** They
   have distinct Go types but register the same protobuf names.
2. Before ending the pin window, verify the exact candidate in two disposable
   external modules with `GOWORK=off`, fresh caches and no `replace` directives.
   Use `GOPROXY=direct` in one and `GOPROXY=https://proxy.golang.org` in the
   other. Require matching versions and sums and a successful build using both
   new imports in each. Recheck the prior pin separately.
3. Rehearse the requirement, checksum, import and dependent library changes
   together. Recheck the graph and run consumer tests, including authorized and
   denied calls. Keep the old graph until these checks pass and the consumer
   owner confirms that no dependency still needs the old bindings.

## Discovery and recovery

The [Go discovery workflow](../../.github/workflows/go-discovery.yml) checks
`https://carbonmine.dev/panel?go-get=1` and
`https://carbonmine.dev/panel/gen/go/carbonpanel/v1?go-get=1` daily and on
manual runs. Both must return HTTP 200 with early `go-import` metadata naming
`carbonmine.dev/panel git https://github.com/carbon-mine/carbonpanel`.
Report failures to the Carbon Mine edge maintainer. Discovery and a local
compile do not prove a revision is fetchable.

On failure restore the consumer's prior imports, dependency files and tested
build together. Before release, revert the Panel module, generated outputs,
callers, build settings and checks as one change. After release, retain the old
URL, tags, checksums and vanity discovery; coordinate a corrective version
rather than moving a tag. No world or database migration is involved.

## Existing Windows checkouts

The transition check compares the protobuf sources, `buf.yaml` and `buf.lock`
with the archived base. An existing checkout can retain CRLF on an unchanged
lockfile even after the LF attributes land. Check `git ls-files --eol buf.lock`.
If it shows `w/crlf`, run the check in a fresh checkout of the same revision
rather than overwriting local changes. Do not regenerate the lockfile.

## TypeScript stays with the console

The [RPC client](../../web/src/lib/api/rpc-client.ts), demo and review fixtures
use the web bindings. [Generation](../../scripts/proto-generate.mjs) uses the
web workspace's pinned formatter and configuration. Two generation runs in a
migration fixture produced identical TypeScript trees at `web/src/lib/proto/`.
The embedded descriptors record `go_package`, so bytes can change across the
migration without changing the wire contract. No separate distribution or
reproducibility need for a second location was found.
