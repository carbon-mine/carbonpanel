---
type: Decision
title: CI runner routing and Blacksmith fallback
description: Route only heavy, unprivileged CI jobs to Blacksmith behind a fail-closed variable and rerun fallback.
status: stable
owners: [oss-runtime]
code_refs:
  - .github/actionlint.yaml
  - .github/workflows/ci.yml
  - .github/workflows/ci-runner-fallback.yml
  - .github/workflows/build-inputs.yml
  - scripts/ci_runner_fallback.py
  - scripts/test_ci_runner_fallback.py
  - scripts/workflow-contract.test.mjs
sources:
  - title: Blacksmith runner tags
    resource: https://docs.blacksmith.sh/blacksmith-runners/overview#runner-tags
  - title: Blacksmith Docker builds
    resource: https://docs.blacksmith.sh/blacksmith-caching/docker-builds
---

# Decision

- Route only heavy, unprivileged CI jobs to `blacksmith-4vcpu-ubuntu-2404`:
  `test-backend`, `test-race`, `test-frontend`, `test-frontend-a11y` in
  `ci.yml`, and `module-images`, `panel-image` in `build-inputs.yml`.
- Gate each with
  `runs-on: ${{ github.run_attempt == '1' && vars.BLACKSMITH_ENABLED == 'true' && 'blacksmith-4vcpu-ubuntu-2404' || 'ubuntu-24.04' }}`.
  Unset/non-`true` `BLACKSMITH_ENABLED` fails closed to `ubuntu-24.04`, and
  reruns (`run_attempt != '1'`) always fall back (`continue-on-error` cannot
  catch pre-start billing rejections).
- `ci-runner-fallback.yml` (`workflow_run`, active once on `main`) runs on
  `ubuntu-latest` after attempt 1 fails, calls `scripts/ci_runner_fallback.py`,
  and calls `rerun-failed-jobs` only when a job failed before start
  (`runner_id` 0/null, empty `steps`) with a `blacksmith-*` label or spend-limit
  annotation. Attempt 2 routes those failed jobs to `ubuntu-24.04`.
- Match Ubuntu 24.04 across primary and fallback runners for Playwright's
  Microsoft apt repo (`ubuntu-latest` Ubuntu 26.04 returns HTTP 403).
- Gate `useblacksmith/checkout` and `useblacksmith/setup-docker-builder` on
  `startsWith(runner.name, 'blacksmith-')` with `actions/checkout` and
  `docker/setup-buildx-action` fallback steps.
- Keep lint, lightweight checks, docs, scheduled, release, publishing, and
  disposable-runner qualification workflows on GitHub-hosted runners.

# Operations

- Configure spend limits at `$0` ("Block new jobs") and Sticky Disk branch
  protection so pull requests hydrate read-only caches.

# Read next

- [Pull request CI scope and publication queues](ci-scope-and-publication-queues.md)
- [Release workflow](../workflows/release.md)
