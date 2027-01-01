---
type: Decision
title: CI runner routing and Blacksmith fallback
description: Route only heavy, unprivileged CI jobs to Blacksmith behind a fail-closed variable and rerun fallback.
status: stable
owners: [oss-runtime]
code_refs:
  - .github/actionlint.yaml
  - .github/workflows/ci.yml
  - .github/workflows/build-inputs.yml
  - scripts/workflow-contract.test.mjs
sources:
  - title: Blacksmith runner tags
    resource: https://docs.blacksmith.sh/blacksmith-runners/overview#runner-tags
  - title: Blacksmith Docker builds
    resource: https://docs.blacksmith.sh/blacksmith-caching/docker-builds
---

# Decision

- Route only performance-sensitive, unprivileged CI jobs to
  `blacksmith-4vcpu-ubuntu-2404`:
  - `.github/workflows/ci.yml`: `test-backend`, `test-race`, `test-frontend`,
    `test-frontend-a11y`.
  - `.github/workflows/build-inputs.yml`: `module-images`, `panel-image`.
- Gate every migrated job with
  `runs-on: ${{ github.run_attempt == '1' && vars.BLACKSMITH_ENABLED == 'true' && 'blacksmith-4vcpu-ubuntu-2404' || 'ubuntu-24.04' }}`.
  - Unset or non-`true` `BLACKSMITH_ENABLED` fails closed to `ubuntu-24.04`.
  - Workflow reruns (`github.run_attempt != '1'`) always route to `ubuntu-24.04`
    because GitHub Actions has no native `runs-on` quota fallback.
- Match the Ubuntu 24.04 base on both primary and fallback runners so
  Playwright's Microsoft apt repository works consistently (`ubuntu-latest`
  Ubuntu 26.04 returns HTTP 403).
- Gate `useblacksmith/checkout` and `useblacksmith/setup-docker-builder` on
  `startsWith(runner.name, 'blacksmith-')` with mutually exclusive
  `actions/checkout` and `docker/setup-buildx-action` fallback steps so
  GitHub-hosted runs do not execute third-party Blacksmith actions.
- Keep linting, formatting, lightweight checks, documentation, scheduled jobs,
  release automation, privileged publishing, and disposable-runner
  qualification workflows (`panel-restore-qualification.yml`,
  `server-archive-rehearsal.yml`, `node-vm-arm64-acceptance.yml`) on
  GitHub-hosted runners.

# Operations

- Configure Blacksmith spend limits at `$0` with "Block new jobs" to prevent
  overages, and enable Sticky Disk branch protection so pull requests hydrate
  read-only caches.

# Read next

- [Pull request CI scope and publication queues](ci-scope-and-publication-queues.md)
- [Release workflow](../workflows/release.md)
