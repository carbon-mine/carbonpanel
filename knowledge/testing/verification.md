---
type: Workflow
title: Verification
description: The commands that define a verified change in this repository.
status: stable
owners: [oss-runtime]
code_refs: [Makefile, scripts/verify.sh, .github/workflows/ci.yml, cmd/govulncheck-policy, scripts/ci/check_lint_report.py, scripts/check_acceptance_matrix.py, scripts/ci/check_acceptance_matrix.py, scripts/ci/test_acceptance_matrix.py, .github/workflows/go-discovery.yml, scripts/ci/check_go_discovery.py, scripts/ci/test_go_discovery.py, scripts/ci/bun-shards.mjs, scripts/ci/bun-shards.test.mjs, scripts/ci/bun-timings.json]
sources:
  - title: Contributor guide
    resource: ../../AGENTS.md
  - title: Validation policy and reports
    resource: ../../docs/testing/validation.md
---

# One command

`make verify` runs the merge gate checks that work locally; `make verify-fast`
leaves out the tests. Passing steps print nothing. Neither covers every gate job:
see [checking a change locally](../../docs/development/README.md#checking-a-change-locally).

# Go discovery

The Go discovery workflow tests the monitor offline on scoped pull requests.
Daily and manual runs also check the public module root and a subpackage with
`python3 scripts/ci/check_go_discovery.py`. The Worker must serve a literal
`go-import` tag in a head that closes within the first 16 KiB. HTML entities
such as `&sol;` do not decode the same way in Go's discovery parser.
This does not prove direct or proxy fetches or downstream builds required by
[ADR 0061 D6](../../docs/adr/0061-repository-layout.md).

# Bun discovery

Keep quality sequential: the [paired trial](../../docs/research/bun-sharding.md)
shortened the group but did not improve full gate time.

The [opt-in weighted Bun split](../../scripts/ci/bun-shards.md) keeps
`--conditions=browser --isolate` and lets Bun discover files in `web/`,
including the skipped browser spec. Compare both execution manifests with an
unsharded control at the same revision; historical durations are weights,
not a test inventory.

# Parts

- [Verification — Backend + MCP coverage gate + Frontend + Production frontend build](verification-backend.md) — make test is the same suite. CI also compiles every package for Windows,
- [Verification — Landing page + Proto + Knowledge + Local note](verification-landing-page.md) — python3 -m unittest scripts.website.test_landing_page
