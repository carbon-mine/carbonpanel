# Package race experiment (OSS-595)

**Carry two package lanes with two workers into the services comparison.
Do not change the default yet.** This was the smallest layout that beat its
control in each block. It saved 160 seconds between medians for 399 more
job-seconds (2.49 extra runner-minutes per minute saved). Three parallel lanes
saved another 72 seconds at a marginal cost of 408 job-seconds (5.67 per
minute). Neither median met the 14-minute target. Retain the original control
for contention testing; these are not estimates of p95 or billing.

## Paired comparisons

[PR #1220, run 53177212830](https://github.com/carbon-mine/carbonpanel/actions/runs/53177212830)
used head `baad60fdf`, merge `7e443669d`, GitHub ubuntu-latest race runners,
and unchanged alternating services halves. Compare by block, not by best run.
Use controls 1, 10 and 14 except for two serial lanes, where 16/17 replace
the rejected pair 1/2. Differences below are differences of medians. Including
the extra control yields 1,320.5s and 4,856.5 job-seconds, same decision.

| Lanes/workers | Attempts | Median gate s | Median job-s | Slowest race median s | Extra minutes per minute saved |
| --- | --- | ---: | ---: | ---: | ---: |
| Original | 1,10,14 | 1301 | 4942 | 1269 | — |
| Two serial control | 16,10,14 | 1340 | 4942 | 1324 | — |
| 2/1 | 17,9,15 | 1544 | 6131 | 1482 | slower |
| 2/2 | 3,8,11 | 1141 | 5341 | 1090 | 2.49 |
| 3/1 | 4,7,12 | 1248 | 6487 | 1049 | 29.15 |
| 3/2 | 5,6,13 | 1069 | 5749 | 1000 | 3.48 |

## Attempts

Gate runs from attempt start to gate completion; compute sums individual
job wall times including setup, not queued time. Queue range and highest
sampled process-tree RSS (MiB) cover race jobs. Sampling every ~0.5s can miss
spikes and counts shared pages per process. Compile lists scheduler/RPC seconds
in lane order; workers can overlap, so do not add them. Whole-package builds
are included in go test, not separately timed. All race setup-go caches hit.
Other workflows competed for capacity; reruns can change non-race routing.

| Attempt | Lanes/workers | Gate s | Job-s | Minutes | Longest race s | Queue s | RSS | Compile s |
| ---: | --- | ---: | ---: | ---: | ---: | --- | ---: | --- |
| 1 | 1/1 | 1301 | 4619 | 76.98 | 1269 | 15-25 | 2507 | n/a |
| 3 | 2/2 | 1049 | 5225 | 87.08 | 1012 | 2-20 | 2955 | 151/175, 97/112 |
| 4 | 3/1 | 1068 | 6487 | 108.12 | 1049 | 1-20 | 1964 | 65/40, 74/45, 82/48 |
| 5 | 3/2 | 1116 | 5685 | 94.75 | 1000 | 53-97 | 2881 | 148/177, 102/121, 111/129 |
| 6 | 3/2 | 861 | 5749 | 95.82 | 821 | 2-2 | 2818 | 125/147, 130/153, 148/173 |
| 7 | 3/1 | 1248 | 6224 | 103.73 | 971 | 2-32 | 2023 | 56/36, 74/46, 63/39 |
| 8 | 2/2 | 1180 | 5652 | 94.20 | 1156 | 2-7 | 2818 | 155/180, 118/139 |
| 9 | 2/1 | 1635 | 6131 | 102.18 | 1483 | 25-159 | 2000 | 51/31, 84/49 |
| 10 | 1/1 | 1645 | 5554 | 92.57 | 1626 | 2-2 | 2963 | n/a |
| 11 | 2/2 | 1141 | 5341 | 89.02 | 1090 | 26-60 | 2603 | 98/116, 151/177 |
| 12 | 3/1 | 1286 | 6572 | 109.53 | 1257 | 12-93 | 1961 | 82/48, 63/39, 56/35 |
| 13 | 3/2 | 1069 | 6187 | 103.12 | 1050 | 2-7 | 2969 | 155/181, 97/114, 157/183 |
| 14 | 1/1 | 1168 | 4942 | 82.37 | 1149 | 2-2 | 2738 | n/a |
| 15 | 2/1 | 1221 | 5830 | 97.17 | 1204 | 2-18 | 2013 | 54/34, 66/40 |
| 16 | 1/1 | 1340 | 4771 | 79.52 | 1324 | 2-18 | 2736 | n/a |
| 17 | 2/1 | 1544 | 6443 | 107.38 | 1482 | 2-11 | 1992 | 84/50, 83/48 |

[Attempt 2](https://github.com/carbon-mine/carbonpanel/actions/runs/53177212830/attempts/2)
failed the ordinary Docker suite and gate (1496s, 6214 job-s, 103.57 minutes,
longest race 1466s, race queues 2–20s). All four race jobs passed.
The fake stop handler cancels before recording receipt; the assertion can
overtake it. The same failure reproduced twice in 1,000 unchanged Linux
base runs of the affected subtest. No assertion was disabled or retried in
place. The failure is excluded from successful pairs, not from campaign cost.

Before each full rerun we downloaded timing-only artifacts and reconciled
all 15 packages and 2,573 top-level outcomes (including the same five explicit
skips) against [OSS-590 attempt 1](https://github.com/carbon-mine/carbonpanel/actions/runs/53149802894/attempts/1).
Each split inventory matched across runners, selected sets were disjoint and
exhaustive and both service halves retained 469 outcomes. See the
[runner contract](../../scripts/ci/race_timings.md). The temporary attempt
selector and monitor were reverted. To roll back a future trial, restore
`packages`, `services-1`, `services-2` and the matching runner together.
