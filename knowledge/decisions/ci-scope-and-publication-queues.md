---
type: Decision
title: Pull request CI scope and publication queues
description: Use exact merge-tree evidence to scope platform fixtures and reserve the shared deployment queue for eligible writers.
status: stable
owners: [oss-runtime]
code_refs: [
  .github/workflows/ci.yml, .github/workflows/toolchain-policy.yml,
  .github/workflows/registry-mirror.yml, .github/workflows/build-inputs.yml,
  scripts/ci/module_build_scope.py, scripts/ci/test_module_build_scope.py,
  scripts/ci/ci_scope.py, scripts/ci/test_ci_scope.py, scripts/ci/race_matrix.py,
  scripts/ci/race_ci.py, scripts/ci/test_race_ci.py,
  scripts/workflow-contract.test.mjs, scripts/ci/python-discovery.test.mjs]
sources:
  - title: GitHub required status check behavior
    resource: https://docs.github.com/en/pull-requests/how-tos/merge-and-close-pull-requests/troubleshooting-required-status-checks
  - title: GitHub merge queue checks
    resource: https://docs.github.com/en/repositories/configuring-branches-and-merges-in-your-repository/configuring-pull-request-merges/managing-a-merge-queue
---

# Decision

- Move PR and main toolchain path filters with the generated console client.
- Run Python suites in `scripts/` and `deploy/` explicitly, including standalone fixtures.
- Always trigger Continuous Integration for pull requests and merge groups.
  Keep the single required Merge Queue Gate and its explicit dependency checks.
  [CI reports](ci-reporting.md) are downstream, optional and never qualify publication.
- Name checks `Category / Suite` except `Merge Queue Gate` and main’s `Go Race Detector`.
  Number PR shards by suite in `race_matrix.py`; only `lane` selects the command.
- Skip PR-only Go race and Windows checks for presentation changes only when
  the checked-out GitHub merge commit has the event's exact base and head
  parents and the diff to its base touches only allowlisted presentation files.
  Count both sides of a rename. A missing object, unrecognized path, empty diff
  or unavailable comparison retains full PR checks.
- Keep frontend scope full by default. The [browser pilot](ci-frontend-selection.md)
  is independent of presentation; candidate summaries never authorize skips.
  [Rollout criteria](../../docs/research/ci-rollout.md) require measured parity before expansion.
- Keep ordinary Go tests, lint, security checks, full MCP coverage, frontend
  quality, publication contracts and the established merge-group policy.
  Partition the long services race package on PRs from its compiled test inventory.
  Run other packages, including panel assembly, operation recovery, routing and log streaming, in parallel. Main retains the unsharded
  race command for exact-commit publication qualification.
- Keep the module selector's old and current paths and package initializers in
  both build-input filters and shared controls; they require both images and the launcher.
- Select Status for generated Go changes on either side of the move. Only
  `gen/go` is a current binding input to its Docker build.
- Mirror followers that cannot write use no shared publication queue. A
  read-only `gate` job verifies `workflow_dispatch` on `main` or a successful
  publication-verification step inside the triggering attempt of an allowlisted
  upstream job before `docker` enters the non-cancelling `pages-deploy` lock
  (manual `ghcr` backfill keeps that same lock). No-op, skipped, or non-mutating
  upstream runs succeed with `publish=false` and skip `docker`; missing,
  incomplete, malformed, duplicate, or unsupported upstream job evidence fails
  `gate` closed without locking the queue.

# Read next
- [Release workflow](../workflows/release.md)
- [Channel promotion recovery](channel-promotion-recovery.md)
- [Code scanning and contributor review coverage](code-scanning-and-review-coverage.md)
- [CI runner routing and Blacksmith fallback](ci-runner-routing.md)
