# Frontend quality comparison (OSS-601)

**Keep frontend quality sequential.** Median time to finish quality fell from
511s to 207s but median quality compute rose from 507 to 534 job-seconds.
The full gate did not improve: the packages race job finished last in all six
attempts. There is no gate minute saved against which to price extra compute.
Keep the [opt-in runner](../../scripts/ci/bun-shards.md) for remeasurement.

[PR #1234, run 53279444548](https://github.com/carbon-mine/carbonpanel/actions/runs/53279444548)
used one merge `01d04ec8b` of `c7f999a32` onto `4580ec7a0`, GitHub-hosted
`ubuntu-latest` quality jobs, Bun 1.4.2 and frozen installs. A ran diagnostics,
tests, lint and production build sequentially. B ran diagnostics, two native
weighted test shards, lint and production build as five matrix children with
fail-fast disabled. Each attempt checked `build/index.html` and `version.json`.
The `test-frontend` aggregate remained mandatory, including on merge groups.

| Attempt | Layout | Gate s | All job-s | Minutes | Quality finish s | Longest lane s | Quality job-s | Queue s | Setup s | Test s | Build s |
| ---: | --- | ---: | ---: | ---: | ---: | ---: | ---: | --- | ---: | ---: | ---: |
| 1 | A | 1332 | 4547 | 75.78 | 594 | 592 | 592 | 1 | 8 | 412 | 25 |
| 2 | B | 1693 | 5751 | 95.85 | 207 | 203 | 532 | 2 | 37 | 360 | 24 |
| 3 | B | 1475 | 4985 | 83.08 | 213 | 210 | 588 | 2–18 | 47 | 395 | 24 |
| 4 | A | 1476 | 4927 | 82.12 | 411 | 408 | 408 | 2 | 10 | 293 | 14 |
| 5 | A | 1153 | 4606 | 76.77 | 511 | 507 | 507 | 2 | 11 | 356 | 20 |
| 6 | B | 1703 | 5006 | 83.43 | 169 | 165 | 534 | 2 | 42 | 304 | 25 |

Gate and quality finish start at attempt start. Queue ranges from creation
to job start for quality lanes. Setup, test and build are summed quality step
times, not latency. Minutes sum all job durations, not billing. A/B median
gate times were 1,332/1,693s and compute was 4,606/5,006 job-seconds.
Do not attribute that difference to quality alone or extrapolate p95.

All six attempts passed. For each split the executed files matched the
control exactly once: 114 + 113 files, 1,015 + 720 passes and 6 + 0 skips.
The diagnostics spec stayed on the first shard, with the live browser flag
off. Both layouts preserved `--conditions=browser --isolate`. Failure fixtures
exercised a nonzero child and failed, cancelled or skipped aggregate results.
There was no approved whole-quality skip, so no live skipped-quality claim.
The experiment was reverted without enabling a new skip or changing publication.
