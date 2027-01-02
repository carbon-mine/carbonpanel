---
type: Decision
title: Opt-in PR browser selection
description: Require verified internal test changes, an explicit pilot token and a first-attempt PR to main before permitting browser skips.
status: stable
owners: [oss-runtime]
code_refs:
  - .github/workflows/ci.yml
  - scripts/ci/ci_scope.py
  - scripts/ci/test_ci_scope.py
  - scripts/workflow-contract.test.mjs
  - docs/ci-frontend-selection.md
sources:
  - title: Browser selection rollout and rollback
    resource: ../../docs/ci-frontend-selection.md
  - title: Pull request CI scope and publication queues
    resource: ci-scope-and-publication-queues.md
---

# Decision

- Keep `CI_FRONTEND_SELECTION` unset pending observation, input review and
  explicit approval. Only `pilot-internal-tests-v1` permits `frontend_scope`
  to become `browsers`, only on attempt 1 of a PR targeting `main`.
- Reuse the verified merge diff. Require at least one `internal/` path ending
  in `_test.go`; the only allowed companions are `knowledge/` Markdown (`.md`).
  Require regular files with unchanged modes across present sides. Anything
  else, including production Go, is `full` even when reported as a candidate.
- Both browser jobs wait for scope. Keep frontend quality unconditional.
  Presentation skips and browser skips are mutually exclusive on PRs.
  Preserve merge-group skips and full main checks.
- Require the exact direct dependency set, successful scope, valid decisions and
  success or an explicitly permitted `skipped` in the inline Merge Queue Gate.
  Recheck the pilot context there: partial reruns may inherit stale decisions.
  Rerun **all** jobs to force full browser coverage on a PR.

See [rollout and rollback](../../docs/ci-frontend-selection.md) and
[CI scope and publication](ci-scope-and-publication-queues.md).
