# PR browser selection runbook

**Disabled by default.** Leave the Actions repository variable
`CI_FRONTEND_SELECTION` unset. Shipping the workflow is not approval to enable it.
The observation threshold below must be met prospectively, not with historical
backfills, local fixtures or simulated runs.

## Read the decision

In **Continuous Integration → CI / Change Scope**, compare the summary's
candidate, reason, path count, policy and hypothetical skips with the actual
**Decision**. Only `browsers` permits skipping the Chromium and Firefox/WebKit
jobs on a PR. `full` means no new skips. Both jobs wait for scope, including on
ordinary PRs and main. Frontend quality and build do not wait for scope.

| Event or verified change | Maximum permitted skips |
| --- | --- |
| Push to `main` | None of the work jobs; unsharded race, no PR/queue gate |
| Merge group | Windows compilation and runtime, race and both browser jobs |
| Presentation-only PR | Windows compilation and runtime, and race |
| Approved pilot, first attempt targeting `main`, `internal_tests` | Both browser jobs |
| Other PRs | None |

`internal_tests` requires at least one `internal/` file ending in `_test.go`,
optionally accompanied by `knowledge/` files ending in `.md`. The classifier
uses the exact merge commit and ordered event parents, comparing base to merge
with renames split. Nonregular files, mode changes, incomplete evidence, mixed
presentation and Go, knowledge alone and production Go do not qualify. A missing
or unknown token, stacked PR or rerun keeps browser coverage full. Presentation
is independent. The gate rejects failed scope, missing or inconsistent scope
decisions, missing or extra dependencies, failures, cancellations and any other
skip. The matrix still reports one aggregate race result to the gate.

## Before any activation

1. With selection off, record at least 20 eligible prospective PR runs across
   `internal_tests` and `internal_go`, including at least five test-only runs.
   Save run and attempt links, merge SHA, target, candidate, decision and actual
   browser and gate outcomes. Investigate every failure and cancellation; extend
   observation for incomplete evidence or any unexplained failure.
2. Independently review inputs of each proposed skip, including the production
   build and generated fixtures, Chromium journeys (including OIDC and
   diagnostics) and Firefox/WebKit packaged routes. Check file reads, version
   inputs and subprocesses. Keep Go tests and frontend quality: for example,
   `internal/scheduler/task_config_console_test.go` reads frontend TypeScript.
   Do not infer independence from directory names or green results.
3. Require passing scope and gate fixtures, explicit approval and a window free
   of other active matrix experiments. Budget the extra wait on the full path:
   in the [pinned training attempts](../scripts/ci/testdata/ci_timings.csv), scope
   ended 10, 32 and 10 seconds after attempt start. At those timestamps both
   browsers would have needed at least 0, 28 and 6 seconds respectively beyond
   their observed starts before becoming eligible. These are not measured new
   queue delays. Track scope finish, browser starts and gate time on full PRs.

## Approved pilot only

An authorized maintainer can set the repository variable to the exact value
`pilot-internal-tests-v1` in **Settings → Secrets and variables → Actions →
Variables**. Verify a real eligible PR, a full PR and **Re-run all jobs** on an
eligible PR; the rerun must show `full` and both browser jobs must run. Record
at least ten pilot runs and two full rerun audits on the same revisions before
considering expansion. Production Go and frontend quality skips require separate
review and validation; this token cannot enable them.

## Rollback

On an unexpected decision, failure or unexplained discrepancy, remove the
repository variable and **Re-run all jobs** on affected PRs. A failed-jobs-only
retry (including runner fallback) can reuse the old scope; the gate rejects a
stale `browsers` decision. Confirm `full`, both browser results and the gate on
the new attempt. Do not expand or resume without resolving discrepancies.
