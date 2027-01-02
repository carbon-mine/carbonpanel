# CI contention benchmark

**No hosted batches yet. Retain the existing PR layout.** The manual workflow
must first be reviewed and present on the default branch. A branch push cannot
register it. Do not substitute PR traffic, a release workflow or a production
check rerun. The [offline simulator](ci-simulator.md) is not hosted evidence.

| Layout | Scope | Status |
| --- | --- | --- |
| baseline | One packages lane, two alternating services lanes | Validate against one real full PR first |
| A | [Two package lanes, two workers](race-packages.md), [three weighted services lanes](race-services.md) | Contention candidate only |
| B | A plus Bun and Chromium splits | Unavailable: [Bun](bun-sharding.md) and [Chromium](chromium-sharding.md) did not improve the critical path reliably |
| C | B plus approved selection | Unavailable: B not retained; [pilot](../ci-frontend-selection.md) not approved |

Both available layouts run full scope, including MCP. Neither exercises
selection. Do not use simulated eligibility as approval. A future C needs
verified merge-tree fixtures, real eligible PRs and matched full-scope controls.

## Offline checks

From the repository root, with a new output directory outside the checkout:

```sh
python3 -m scripts.ci.benchmark --revision "$(git rev-parse HEAD)" --variant A --replicas 3
python3 -m scripts.ci.benchmark_report ../unrun-grid
python3 -m unittest scripts.ci.test_benchmark scripts.ci.test_benchmark_workflow scripts.ci.test_benchmark_report
```

The first command plans only. With no receipts, `report.json` and `report.html`
show the unrun grid, not synthetic timings. Regenerate the benchmark mirror with
`python3 -m scripts.ci.benchmark_workflow` after editing `ci.yml`. Review the
generated change, especially permissions, job names, triggers and PR-only steps.
It has a separate workflow name, concurrency namespace and `Benchmark / Gate`.
There is no publication, required check, automatic fallback or selection.

## Operator procedure after approval

1. Pin the current reviewed `main` SHA. The operator must separately set
   `CI_BENCHMARK_REVISION` to that full SHA for the approved window; unset
   otherwise. Use the dry-run ID for a single batch. Require an operator to
   approve its exact `CI_BENCHMARK_BATCH` value (`EXPERIMENT:VARIANT:COUNT`,
   for example the generated 32-character lowercase hex ID followed by
   `:baseline:1`). Never reuse approvals. Run from the matching checkout with `gh`
   authenticated for Actions read/write, contents read and variable read.
   Do not give those management permissions to the replica workflow.
2. Before **each** batch check the live organisation limit, competing workloads
   across repositories, runner routing, cache state and current main. A Free plan
   or 20-runner planning assumption does not establish spare capacity. The
   controller checks this repository, not the organisation. Monitor unrelated
   required checks throughout. Reserve a quiet window and stop on contention.
3. Initially use one baseline. `--dispatch` **launches real jobs** and requires
   a new state path, `--revision SHA`, `--experiment ID`, `--confirm-prereqs`,
   `--confirm-capacity`
   and `--confirm-quiet`. Preserve the state file; do not retry a timed-out POST.
   Confirm the synthetic graph against a full PR with equivalent source and
   checks. The replica uses the first parent for lint and Buf, forces the full PR
   matrix and packaged browser routes, and uploads timing-only race evidence.
   It does not measure PR event delivery, the selector or the optional reporter.
   Treat source, topology, test outcome or routing mismatch as a stop condition.
4. Before scaling, compare the race artifacts for the same revision: union each
   package's top-level outcomes, reject duplicates, missing or extra outcomes and
   changed skips. Compare compiled inventories where available. Revalidate
   weights against current discovery, including new packages. Historical counts
   are not an allowlist. Stop on unexplained failures; record cancelled or failed
   work separately. Collect artifacts before the three-day retention expires.
5. Only after this comparison, add `--confirm-comparison`, `--variant` and
   `--replicas`. Rotate baseline/A order across at least three paired batches
   per load, starting at 1, 2 and 3. Consider 5 and 8 only with spare capacity.
   Using [one historical PR](https://github.com/carbon-mine/carbonpanel/actions/runs/53296643957)
   at 4,944 job-seconds as a scale estimate, 36 replicas at loads 1–3 cost
   about 2,966 runner-minutes before extra shard overhead. The two larger loads
   add 78 replicas (about 6,427 more minutes). These are not billing estimates.

To preview a stop, use `python3 -m scripts.ci.benchmark --stop STATE`. Add
`--cancel` immediately if unrelated checks are delayed. This records a stop
marker and targets only verified first attempts from that state. Recheck for
late-visible submissions. If identity is ambiguous, inspect matching runs in
Actions; never bulk-cancel by branch. Clear the batch approval after each batch and remove the revision approval
after the window. No changes to ordinary PR cancellation or production topology are needed.

Collect each completed batch with `python3 -m scripts.ci.benchmark --collect
STATE --output NEW.json`. Pass all matching receipts after a fresh output
directory to `python3 -m scripts.ci.benchmark_report`. Keep interrupted
observations separate from comparable batches. Review raw observations,
mean developer wait, last-finisher time, queue estimates, runner totals by pool,
skew and throughput alongside the medians. Check the proposed 10–14 minute
single-PR and under-20-minute three-PR targets, no sustained throughput loss
above 10%, and compute budgets of less than +20% for B and +10% for C only
if those layouts become available. No p95, crossover or rollout conclusion
without sufficient matched evidence. Missing data is not zero.
