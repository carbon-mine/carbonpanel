# Services race comparison (OSS-597)

**Advance weighted thirds to contention testing only.** With the [two-worker
package layout](race-packages.md) fixed, thirds beat both alternatives on gate
time in each block. The third service runner bought only 17 seconds against
weighted halves between medians. Its median compute was lower, but a third
runner can displace other PRs. Keep alternating halves as the deployed default
and roll back to them if the multi-PR advantage disappears.

[PR #1228, CI run 53227692451](https://github.com/carbon-mine/carbonpanel/actions/runs/53227692451)
used head `c4bfbf276`, merge `93859ad0b` and nine full attempts. A alternates
sorted names (469/469); B uses weighted halves (398/540); C uses weighted
thirds (224/416/298). All used two packages lanes with two workers each.

| Layout | Median gate s | Median job-s | Median slowest service s | Median slowest race s |
| --- | ---: | ---: | ---: | ---: |
| A | 1191 | 5497 | 1082 | 1108 |
| B | 1128 | 5725 | 966 | 1101 |
| C | 1111 | 5495 | 677 | 1085 |

B cost 3.62 extra runner-minutes per minute saved versus A. C saved 80s for
2 fewer job-seconds versus A (−0.025 extra minutes per minute saved, effectively
flat). Differences of medians are not causal estimates. A's first attempt had
200–254s of race queueing. Other workflows competed for capacity, and non-race
routing can change on reruns. Packages outlasted services on all three C runs.
The median gate still exceeds 14 minutes; do not infer p95 from three samples.

## Observations

Gate is attempt start through gate completion. Compute sums job wall times,
not queues or billing. Queue is the race job range; services show the longest
and median job time within the attempt, including setup. All race jobs ran on
GitHub `ubuntu-latest` with setup-go cache hits.

| Attempt | Layout | Gate s | Job-s | Minutes | Queue s | Services longest / median s | Slowest race s |
| ---: | --- | ---: | ---: | ---: | --- | --- | ---: |
| 1 | A | 1351 | 5326 | 88.77 | 200–254 | 1082 / 850 | 1082 |
| 2 | B | 1288 | 5590 | 93.17 | 29–85 | 966 / 864.5 | 995 |
| 3 | C | 1134 | 5495 | 91.58 | 3–46 | 635 / 484 | 1110 |
| 4 | C | 805 | 5364 | 89.40 | 5–29 | 677 / 561 | 760 |
| 5 | B | 1117 | 5725 | 95.42 | 2–13 | 671 / 668.5 | 1101 |
| 6 | A | 1191 | 5971 | 99.52 | 2–3 | 1159 / 967 | 1159 |
| 7 | B | 1128 | 6058 | 100.97 | 2–2 | 989 / 917 | 1111 |
| 8 | A | 1136 | 5497 | 91.62 | 2–17 | 785 / 762.5 | 1108 |
| 9 | C | 1111 | 5711 | 95.18 | 2–21 | 704 / 483 | 1085 |

All jobs and gates passed. Before each rerun we verified the ordinary race
step was skipped and the measured command succeeded, compared the compiled
services inventory across runners, recomputed the partition and checked the
selected names against terminal events. All 938 service tests ran exactly once;
there were no service examples or fuzz targets in this binary. Each attempt
matched [OSS-590](https://github.com/carbon-mine/carbonpanel/actions/runs/53149802894/attempts/1)
on all 2,573 outcomes, including the five explicit skips. Package assignments
matched OSS-595 attempt 3. The temporary harness was reverted. The opt-in
[runner](../../scripts/ci/race_timings.md) uses `split services INDEX COUNT` for
weighted lanes and `services-1` / `services-2` for the original halves.
