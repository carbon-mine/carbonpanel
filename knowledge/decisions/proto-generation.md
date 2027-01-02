---
type: Decision
title: Staged proto generation
description: Generate and format proto outputs before replacing owned trees, and keep dependency installation frozen.
status: stable
owners: [oss-runtime]
code_refs:
  - Makefile
  - scripts/proto-generate.mjs
  - scripts/proto-generate.test.mjs
  - buf.yaml
  - buf.gen.yaml
  - scripts/ci/proto_breaking.py
  - scripts/ci/test_proto_breaking.py
  - proto/carbonpanel/v1
  - gen/go
  - web/src/lib/proto
  - toolchain-versions.json
  - scripts/check-toolchain-policy.mjs
sources:
  - title: Development and generation commands
    resource: ../../docs/development/README.md
---

# Choice

Generate all outputs into an owned temporary directory and format TypeScript
before replacing generated trees. Existing Go generator/license header ordering
is preserved. A check compares tracked Go and TypeScript outputs after normalizing
line endings. OpenAPI schemas are untracked build outputs, not part of that check.

Generate Go protobuf and Connect packages together under `gen/go`.
Keep TypeScript in `web/src/lib/proto`: the console and demo share the web
runtime, formatter and dependency lock. Moving it to another root would add a
build boundary without an independent consumer or a reproducibility benefit.
See the [Go module boundary](go-module-boundary.md) for import compatibility.

Keep proto sources, `buf.yaml` and `buf.lock` LF for byte comparison with Git archives.
The Go import path is a source compatibility break. Keep Buf's FILE rules:
when crossing from the pinned pre-migration tree, require exactly 31
`go_package` changes and matching `FILE_SAME_GO_PACKAGE` diagnostics. Recheck against
a copy of the base with just those options updated. Never exempt future Go
package changes. Retire the transition comparison once main has the new path.
TypeScript descriptors embed the option too. Compare both generated trees and
both OpenAPI files on successive runs; `--check` does not compare schemas.

# Consequences

Generator and formatter failures preserve existing outputs. Ordinary filesystem
replacement errors trigger rollback; if rollback itself fails, the staging
directory is retained for recovery. Separate output renames do not provide a
single crash-atomic transaction across all trees. The installer rejects unexpected
non-generated files in managed trees. Dependencies install from frozen lockfiles;
updates are separately named commands. Buf CLI defaults to 1.50.0, independent
of the pinned remote plugin versions. See the development guide for overrides.
`toolchain-versions.json` records the Go, Bun and Buf defaults; CI checks their
duplicated Docker, Go module and workflow consumers for drift. Version tags are
not immutable digests, and explicit image build arguments remain available.
