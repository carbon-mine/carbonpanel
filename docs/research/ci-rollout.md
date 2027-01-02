# CI rollout decision: retain the existing test layout

**Do not enable new skips or switch the race matrix.** The package and services
experiments justify a contention trial, not a production change. Neither the
10–14 minute single-PR target nor the under-20-minute three-PR target has been
demonstrated on the combined configuration. [OSS-588](https://carbonpanel.atlassian.net/browse/OSS-588)
tracks the remaining acceptance work.

## What the trials measured

Gate time is seconds from attempt start to gate completion. Compute is summed
job-seconds, not billed minutes. Each row compares medians **within** a trial;
controls differed between trials. Do not add savings across rows.

| Study | Gate, control → trial | Compute, control → trial | Decision |
| --- | ---: | ---: | --- |
| [Packages](race-packages.md) | 1,301 → 1,141 | 4,942 → 5,341 | Two lanes with two workers saved 160s for 399 extra job-seconds. Trial only. |
| [Services](race-services.md) | 1,191 → 1,111 | 5,497 → 5,495 | Weighted thirds saved 80s with the candidate package layout fixed. Trial only. |
| [Ordinary backend](ordinary-backend.md) | Not split | Not split | Finished 392–807s before the last race dependency. Keep `make test`. |
| [Chromium](chromium-sharding.md) | 1,350 → 1,687 / 1,211 | 4,760 → 5,295 / 4,994 | Independent builds / shared build both shortened the browser path, but race finished last throughout. Keep sequential. |
| [Bun and quality](bun-sharding.md) | 1,332 → 1,693 | 4,606 → 5,006 | Quality finished earlier, not the gate. Keep sequential. |

The package campaign retained a failed backend attempt separately. Successful
race observations reconciled 2,573 top-level outcomes including five skips on
the trial source. This is not a current inventory guarantee: the Go module
moved and [#1233](https://github.com/carbon-mine/carbonpanel/pull/1233) and
[#1235](https://github.com/carbon-mine/carbonpanel/pull/1235) expanded race
discovery. The latter added worldlib, playeradapters, command, serverruntime,
platform/download and platform/upload. Reconcile identities, outcomes and skips before
comparing candidate timings. No new matrix or selector is inferred from medians.

## Selection and coverage

The [browser runbook](../ci-frontend-selection.md) is authoritative. Of 200
historical PR runs screened, 57 eligible first attempts had verified evidence:
eight test-only and 49 internal Go. All eight test-only attempts passed both
browser jobs and quality. The internal Go sample included cancellations and an
[unexplained quality failure](https://github.com/carbon-mine/carbonpanel/actions/runs/51928449442/job/160551763117).
The retrospective is not a prospective sample or a missed-check audit.

- Leave `CI_FRONTEND_SELECTION` unset. Before proposing the test-only pilot,
  collect 20 prospective eligible observations including five test-only, review
  inputs and obtain approval. No live pilot runs or full pilot audits are claimed;
  the missed-check rate is **unknown**, not zero. Require ten pilot runs and two
  full audits before considering expansion. Keep production Go and quality full.
- Preserve the existing presentation rule only. Unknown or mixed inputs keep
  full checks. MCP coverage, ordinary backend, lint, security, protocol, tooling,
  installer, knowledge and landing checks remain mandatory. Keep one packages
  lane and two alternating services lanes for full PRs.
- The [manual benchmark](ci-contention.md) is disabled without explicit revision
  and batch approvals on trusted main. At 1, 2, 3, 5 and 8 replicas there are no
  paired hosted observations. Baseline and A are unrun; B and C are unavailable.
  Developer wait, last finisher, throughput, impact on unrelated checks and
  crossover are unknown. Generate the empty HTML/JSON grid with the documented
  offline command. [Simulation](ci-simulator.md) does not fill these cells.

## Verification boundaries

The main rules API reported `Merge Queue Gate` (GitHub Actions integration
15368) and merge queue enabled. The gate retains 17 direct dependencies and
empty permissions. The [reporter](../ci-reporting.md) runs afterwards, not as
a gate input. It is excluded from the following gate-path compute totals.

| Real full PR attempt | Gate | Runner-minutes | Approved skips |
| --- | ---: | ---: | ---: |
| [Reporting, fd8747544](https://github.com/carbon-mine/carbonpanel/actions/runs/53304662048) | 22m 31s | 76.35 | 0 |
| [Combined tooling, b729ed105](https://github.com/carbon-mine/carbonpanel/actions/runs/53306706856) | 23m 36s | 76.42 | 0 |

These are stacked PRs, not eligible pilot runs. The earlier
[control](https://github.com/carbon-mine/carbonpanel/actions/runs/53147495907)
took 19m 30s and 77.10 runner-minutes. Different trees, runner routing and
background load preclude attributing the differences to a change.

At **pre-stack** main `c5370bebc`, the [merge group](https://github.com/carbon-mine/carbonpanel/actions/runs/53272357253)
passed the gate with Windows compilation/runtime, race and both browser checks
skipped. The [main push](https://github.com/carbon-mine/carbonpanel/actions/runs/53273237965)
passed the unsharded `Go Race Detector` and skipped the PR/queue gate. These
are controls only. The [later queue control](https://github.com/carbon-mine/carbonpanel/actions/runs/53308808002)
at `8d3299a09` also passed with the same five skips. It does not include the
proposed CI changes. After integration, verify the actual combined queue SHA,
main push and exact-commit publication qualification. No deployment or release
is part of this test. Neither the manual benchmark nor a PR qualifies publication.

## Rollback drill

Run the following from the repository root with no repository settings changes:

```sh
python3 -m unittest scripts.ci.test_ci_scope.CIScopeTests.test_pilot_entry_point_requires_explicit_opt_in_and_forces_full_on_rerun
bun test scripts/workflow-contract.test.mjs
```

The selector fixture uses one real local merge tree. Its decisions are full →
browsers → full after removal of the token. A second attempt stays full with
or without the token. The workflow tests execute the gate against missing,
failed, cancelled and inconsistent results. This is a local drill, not a live
rollback. If coverage is missed, disable selection first, **re-run all jobs**
on the affected revision, confirm both browsers ran and stop expansion. For a
partition mismatch restore the last verified matrix and matching runner in a
new commit. Run fresh CI on the corrected SHA: a rerun of the old SHA still
uses its original matrix. For benchmark interference stop only the approved
batch and clear its approvals.
