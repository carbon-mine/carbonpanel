---
type: Decision
title: Pull request CI scope and publication queues
description: Use exact merge-tree evidence to scope platform fixtures and reserve the shared deployment queue for eligible writers.
status: stable
owners: [oss-runtime]
code_refs:
  - .github/workflows/ci.yml
  - .github/workflows/registry-mirror.yml
  - scripts/ci_scope.py
  - scripts/test_ci_scope.py
  - scripts/race_ci.py
  - scripts/race_timings.json
  - scripts/race_timings.md
  - scripts/test_race_ci.py
  - scripts/workflow-contract.test.mjs
sources:
  - title: GitHub required status check behavior
    resource: https://docs.github.com/en/pull-requests/how-tos/merge-and-close-pull-requests/troubleshooting-required-status-checks
  - title: GitHub merge queue checks
    resource: https://docs.github.com/en/repositories/configuring-branches-and-merges-in-your-repository/configuring-pull-request-merges/managing-a-merge-queue
---

# Decision

- Always trigger Continuous Integration for pull requests and merge groups.
  Keep the single required Merge Queue Gate and its explicit dependency checks.
- Skip PR-only Go race and Windows checks for presentation changes only when
  the checked-out GitHub merge commit has the event's exact base and head
  parents and the diff to its base touches only allowlisted presentation files.
  Count both sides of a rename. A missing object, unrecognized path, empty diff
  or unavailable comparison retains full PR checks.
- Keep ordinary Go tests, lint, security checks, full MCP coverage, frontend
  checks, publication contracts and the established merge-group policy.
  Partition the long services race package on PRs from its compiled test inventory.
  Run the remaining race packages in parallel. Main retains the original unsharded
  race command for exact-commit publication qualification.
- Opt-in race timing reports separate package and top-level test elapsed
  seconds. Do not add overlapping durations or infer zero from missing events.
  The deployed matrix and publication do not depend on timings. Only the
  [opt-in race planner](../../scripts/race_timings.md) uses reviewed medians.
  Partition each delegated package's compiled inventory, verify selected
  passes or skips, and exclude only exact delegated paths from whole-package
  execution. Keep all indices on the same revision, build environment and count.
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
