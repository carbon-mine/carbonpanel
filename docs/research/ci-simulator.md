# Offline PR concurrency model (OSS-593)

**Keep the existing gate and matrix.** These are scheduling hypotheses, not
measured speedups, new skip approvals or evidence of equivalent coverage. No
main, merge-group or publication policy is simulated. Run from the repository
root with Python 3.10+ (standard library; JSON to stdout, no network):

```sh
python scripts/ci/ci_simulator.py --raw
python scripts/ci/ci_simulator.py --workload full
python scripts/ci/ci_simulator.py --workload eligible --stagger --constrained --cold
python scripts/ci/ci_simulator.py --workload presentation --cancel-at 120
python -m unittest scripts.ci.test_ci_simulator
```

## Observations and control

[Training](https://github.com/carbon-mine/carbonpanel/actions/runs/53149802894)
was three successful PR attempts at `e8c5283fa` (merge `20a7da98f5`), with
race setup-go cache hits on all nine lanes. Gate seconds from attempt start:
1,196 / 1,169 / 1,724 (median 1,196); job-seconds: 5,140 / 4,924 / 5,176
(median 5,140). Variance persists despite cache hits. The per-job duration
medians sum to 5,007s, **not** the median total.

To reproduce [the CSV](../../scripts/ci/testdata/ci_timings.csv), for run/attempt
`53149802894/{1,2,3}` and `53147495907/1` read these two endpoints (example):

```sh
base=repos/carbon-mine/carbonpanel/actions/runs/53149802894/attempts/1
gh api "$base" --jq .run_started_at
gh api "$base/jobs" --jq '.jobs[] | [.name,.labels[0],.created_at,.started_at,.completed_at,.conclusion] | @tsv'
```

Each returned 20 successful jobs. Map exact names to [CI job IDs](../../.github/workflows/ci.yml)
at `1a22c9adb` (#1210), using the lane after `Go Race Detector / ` for matrix
children. Sort by ID; subtract **that attempt's** `run_started_at` from each
UTC timestamp in seconds. Runner labels were all GitHub-hosted. `--raw` gives
start, end, planned seconds, result and wait per job for the observations,
held-out prediction and hypothetical runs. Observed wait is start
minus max(creation, last prerequisite end), not pure runner contention. PR
event time, dispatch, approval and unobserved organisation traffic are unknown.
Historical gate durations (`attempt_to_gate_s`, mean, median and batch) start
at the workflow attempt, not submission. Only simulated runs have `developer_s`.

[Held-out PR](https://github.com/carbon-mine/carbonpanel/actions/runs/53147495907)
`2b7bbfe25`, not used in fitting: one replica, 20 hosted slots, no synthetic
traffic or launch lag predicted 1,144s vs 1,170s gate (−26s, −2.22%) and
5,007 vs 4,626 job-seconds (+8.24%). Different revision, one sample; this
does not validate contention, external performance or tail latency.

## Step estimates

Use the same `/jobs` endpoint for **training attempts 1, 2, 3 only**. For
example, to see the job times followed by the numbered steps:

```sh
for attempt in 1 2 3; do
  base=repos/carbon-mine/carbonpanel/actions/runs/53149802894/attempts/$attempt
  gh api "$base/jobs" --jq '.jobs[] | ([.name,.started_at,.completed_at], (.steps[] | [.number,.name,.started_at,.completed_at])) | @tsv'
done
```

Use `completed_at − started_at` in UTC seconds for each job or step. Compute
these values **within each attempt first**, then take the median of each row.
Step numbers are `.number`, not array indices.

| Job | Calculation | Seconds by attempt | Median |
| --- | --- | --- | ---: |
| Go Race Detector / packages | Job minus step 7 (`Measure existing PR race lanes`) | 1134−1118, 1115−1096, 1689−1676 | 16 |
| Frontend Quality & Build Gate | Step 6 (`Unit Tests`) | 356, 350, 290 | 350 |
| Frontend Quality & Build Gate | Job start to completion of step 4 (`Install Dependencies`) | 6, 9, 7 | 7 |
| Frontend Accessibility Journey (Chromium) | Step 10 (`Exercise component and packaged-route accessibility in Chromium`) | 178, 178, 171 | 178 |
| Frontend Accessibility Journey (Chromium) | Job minus the sum of steps 10–15 (all journeys) | 418−362, 420−364, 412−337 | 56 |

The job-minus-step estimates include teardown and unlabelled time; the Bun
setup estimate counts only the setup prefix. The remaining Chromium work is
an allocation of the median job: 418−56−178 = 184s.

## Hypotheses

- Fix training medians and inventory across variants. Baseline keeps packages
  and two services lanes. A balances services' combined time across two lanes
  and divides packages into three equal-work lanes, repeating 16s setup and
  120s compilation on each. Setup is median time outside the measurement step;
  whole-package compile is unknown (rounded service compile proxy). This is
  optimistic: package walls may overlap and shards may not balance. `--cold`
  adds a hypothetical 60s per race lane, not an observed cache miss.
- B adds two Bun lanes (350s unit step split evenly, 7s setup each), retaining
  diagnostics, lint and build, and splits Chromium into accessibility (178s)
  and remaining journeys (184s), each with 56s overhead. These estimates use
  training job step timestamps, not sharded runs.
- C equals B for full or unknown changes. `eligible` assumes a verified
  `internal/**/*_test.go`-only change, optionally with knowledge Markdown;
  **only in this forecast** omit Chromium and Firefox/WebKit. No classifier is
  run. Default `mixed` alternates full then eligible. Separate `presentation`
  applies the existing verified race and Windows skips across all variants.
- FIFO per pool by readiness; ties by background, replica then job ID. Scope
  precedes race and Windows; the gate waits for all selected checks. Failure
  propagates to the gate; cancellation stops replica one immediately and charges
  elapsed execution only. Submissions coincide or `--stagger` by 60s. Assume
  20 hosted / 4 external slots (`--constrained`: 10 / 2), #1210 enabled on
  attempt one for lint-backend, mcp-coverage and test-windows-compile, unchanged
  durations. Synthetic traffic: CodeQL 300s hosted and build-inputs 240s external
  at zero, another repository 180s hosted at 90s. Actual limits, competing work,
  scheduling and billing are unknown; verify before any live campaign.

## Hypothetical results

Default warm mixed run: **mean developer wait / last gate**, minutes. Developer
wait starts at each submission; batch starts at the first. Cancelled gates
have no wait. Throughput counts successful replicas per elapsed batch hour.

| PRs | Baseline | A | B | C |
| ---: | ---: | ---: | ---: | ---: |
| 1 | 19.1 / 19.1 | 15.2 / 15.2 | 15.2 / 15.2 | 15.2 / 15.2 |
| 2 | 19.2 / 19.3 | 15.6 / 15.8 | 17.1 / 18.1 | 16.7 / 17.6 |
| 3 | 20.0 / 20.8 | 18.9 / 23.0 | 19.1 / 20.1 | 18.9 / 20.1 |
| 5 | 25.3 / 27.8 | 24.6 / 30.4 | 24.8 / 29.8 | 23.7 / 28.1 |
| 8 | 32.5 / 41.7 | 33.3 / 41.8 | 33.7 / 42.4 | 31.6 / 40.4 |

A/B first lose on mean between 5 and 8, on batch between 2–3 / 3–5.
C's mean stays ahead through 8; its batch loses at 5 but recovers at 8.
No fixed threshold. At three PRs, last gates (baseline/A/B/C minutes) are
21.8/24.0/21.1/21.1 cold, 22.0/23.1/23.0/22.6 staggered and
29.6/33.0/33.2/32.5 constrained; constrained B throughput falls about 11%.
One warm full PR costs 83.45/87.98/89.15/89.15 runner-minutes (B +6.8%);
eligible C costs 79.48. The 10–14 minute single and sub-20 minute triple
review targets are not met in the default mix.

JSON separates PR compute from background, including failed/cancelled time by
pool. `slowest_over_median` pools shard durations for a suite only from replicas
where all its siblings succeeded. A later gate cancellation does not discard a
complete group; a suite with no complete group is omitted.
Occupancy spans first submission through final work, finishes before
starts at ties. `last_queued_start_s` is the final delayed dispatch;
`unrelated_wait_s` is extra delay versus idle. At three PRs C delays the other
repository 232s vs baseline 210s. `lower_bound_s` is the maximum of critical
path and PR work divided by capacity per pool, **not observed queue time**.
