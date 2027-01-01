---
type: Decision
title: Pull request CI scope and publication queues
description: Use exact merge-tree evidence to scope platform fixtures and reserve the shared deployment queue for eligible writers.
status: stable
owners: [oss-runtime]
code_refs:
  - .github/workflows/ci.yml
  - .github/workflows/toolchain-policy.yml
  - .github/workflows/registry-mirror.yml
  - .github/workflows/build-inputs.yml
  - scripts/ci/module_build_scope.py
  - scripts/ci/test_module_build_scope.py
  - scripts/ci/ci_scope.py
  - scripts/ci/test_ci_scope.py
  - scripts/ci/race_ci.py
  - scripts/ci/test_race_ci.py
  - scripts/workflow-contract.test.mjs
  - scripts/ci/python-discovery.test.mjs
sources:
  - title: GitHub required status check behavior
    resource: https://docs.github.com/en/pull-requests/how-tos/merge-and-close-pull-requests/troubleshooting-required-status-checks
  - title: GitHub merge queue checks
    resource: https://docs.github.com/en/repositories/configuring-branches-and-merges-in-your-repository/configuring-pull-request-merges/managing-a-merge-queue
---

# Decision

- Run the toolchain workflow on generated console client changes in PRs
  and main pushes. Move both filters with the client tree so its path
  assertions run even when a move changes no workflow files.
- Register Python suites under scripts with an explicit workflow run command.
  The toolchain check compares tracked test paths to commands, not path filters.
  Compare test IDs and selected jobs separately when moving a family.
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
- Keep the module selector's old and current paths and package initializers in
  both build-input filters and the shared controls. Changes to those inputs
  require both module images and the launcher.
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
