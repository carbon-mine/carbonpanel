---
type: Decision
title: CI runner routing and Blacksmith fallback
description: Route only high-ROI, unprivileged CI jobs to Blacksmith behind a fail-closed variable and automatic rerun fallback.
status: stable
owners: [oss-runtime]
code_refs:
  - .github/actionlint.yaml
  - .github/workflows/ci.yml
  - .github/workflows/ci-runner-fallback.yml
  - .github/workflows/build-inputs.yml
  - scripts/ci/ci_runner_fallback.py
  - scripts/ci/test_ci_runner_fallback.py
  - scripts/workflow-contract.test.mjs
sources:
  - title: Blacksmith runner tags
    resource: https://docs.blacksmith.sh/blacksmith-runners/overview#runner-tags
  - title: Blacksmith Docker builds
    resource: https://docs.blacksmith.sh/blacksmith-caching/docker-builds
---

# Decision

- Route only high-ROI, unprivileged Linux CI jobs to
  `blacksmith-4vcpu-ubuntu-2404` (measured 2.4x-5.4x faster so the org budget
  lasts all month): `lint-backend`, `mcp-coverage`, `test-windows-compile` in
  `ci.yml`, and `module-images`, `panel-image` in `build-inputs.yml`.
- Preserve `fetch-depth: 0` on both checkout steps in `lint-backend`.
- Gate each with
  `runs-on: ${{ github.run_attempt == '1' && vars.BLACKSMITH_ENABLED == 'true' && 'blacksmith-4vcpu-ubuntu-2404' || 'ubuntu-24.04' }}`.
  Unset/non-`true` `BLACKSMITH_ENABLED` fails closed to `ubuntu-24.04`, and
  reruns (`run_attempt != '1'`) always fall back (`continue-on-error` cannot
  catch pre-start billing rejections).
- `ci-runner-fallback.yml` (`workflow_run`, active once on `main`) runs on
  `ubuntu-latest` after attempt 1 fails, calls `scripts/ci/ci_runner_fallback.py`,
  and calls `rerun-failed-jobs` only when a job failed before start
  (`runner_id` 0/null, empty `steps`) with a `blacksmith-*` label or spend-limit
  annotation. Attempt 2 routes those failed jobs to `ubuntu-24.04`.
- Gate `useblacksmith/checkout` and `useblacksmith/setup-docker-builder` on
  `startsWith(runner.name, 'blacksmith-')` with `actions/checkout` and
  `docker/setup-buildx-action` fallback steps.
- Keep `test-race`, `test-backend`, `test-frontend`, `test-frontend-a11y`
  (pinned to `ubuntu-24.04` for Playwright), Windows/macOS jobs (20x macOS
  burn), docs, scheduled, release, publishing, and qualification workflows on
  GitHub-hosted runners.

# Operations

- Configure spend limits (e.g., `$0` free-only or `$30` cap) with "Block new
  jobs" and enable Sticky Disk branch protection so PRs hydrate read-only
  caches.

# Read next

- [Pull request CI scope and publication queues](ci-scope-and-publication-queues.md)
- [Release workflow](../workflows/release.md)
