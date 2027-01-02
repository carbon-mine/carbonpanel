# Ordinary backend critical path (OSS-599)

**Keep `make test` intact.** `internal/scheduler` was the longest ordinary
package in all nine attempts, followed by `internal/rpc/services` (medians
249.904s and 137.188s). Yet the backend job finished 392–807s before the last
[gate dependency](https://github.com/carbon-mine/carbonpanel/blob/93859ad0b99f48d474973a4722282abc1c959587/.github/workflows/ci.yml#L777-L799),
a race lane each time. Even when backend finished last among non-race jobs
(attempts 2 and 9), it did not hold up the gate.

## Same-revision observations

[OSS-597](race-services.md) varied race layouts in [PR #1228, run 53227692451](https://github.com/carbon-mine/carbonpanel/actions/runs/53227692451).
All nine successful ordinary jobs checked out merge `93859ad0b99f48d474973a4722282abc1c959587`
(PR head `c4bfbf276`). Each ran [the unchanged target](https://github.com/carbon-mine/carbonpanel/blob/93859ad0b99f48d474973a4722282abc1c959587/Makefile#L156-L158)
on GitHub-hosted `ubuntu-latest` (Ubuntu 26.04, Go 1.26.12). `setup-go` restored
its cache each time, but `go test ./...` reported 74 timed passes, zero
`(cached)` results and 15 packages without tests per attempt. Test results
were uncached without `-count=1`; this was not a cold-cache benchmark.

Times in seconds from the **Backend / Unit & Integration Tests** logs (attempt
links) and Actions API timestamps. Go package times can overlap; do not sum
them. `make test` and Job are step and whole-job wall times. Finish and Gate
measure from attempt start to backend and gate completion, including queue.
Last identifies the final dependency by race lane (P = packages, S = services)
and gives its wall time. Lead is its completion time minus backend completion.

| Attempt | Scheduler | Services | `make test` | Job | Finish | Last (wall) | Lead | Gate |
| ---: | ---: | ---: | ---: | ---: | ---: | --- | ---: | ---: |
| [1](https://github.com/carbon-mine/carbonpanel/actions/runs/53227692451/job/164833123166) | 242.986 | 125.769 | 399 | 407 | 498 | [S2](https://github.com/carbon-mine/carbonpanel/actions/runs/53227692451/job/164833254284) (1082) | 807 | 1351 |
| [2](https://github.com/carbon-mine/carbonpanel/actions/runs/53227692451/job/164841479885) | 236.387 | 118.043 | 387 | 397 | 647 | [P2](https://github.com/carbon-mine/carbonpanel/actions/runs/53227692451/job/164842929409) (995) | 636 | 1288 |
| [3](https://github.com/carbon-mine/carbonpanel/actions/runs/53227692451/job/164849112281) | 263.693 | 167.622 | 480 | 488 | 492 | [P1](https://github.com/carbon-mine/carbonpanel/actions/runs/53227692451/job/164849161941) (1110) | 637 | 1134 |
| [4](https://github.com/carbon-mine/carbonpanel/actions/runs/53227692451/job/164856456940) | 236.572 | 119.214 | 390 | 397 | 408 | [P1](https://github.com/carbon-mine/carbonpanel/actions/runs/53227692451/job/164856507711) (760) | 392 | 805 |
| [5](https://github.com/carbon-mine/carbonpanel/actions/runs/53227692451/job/164861501945) | 249.904 | 137.188 | 421 | 429 | 432 | [P1](https://github.com/carbon-mine/carbonpanel/actions/runs/53227692451/job/164861544145) (1101) | 680 | 1117 |
| [6](https://github.com/carbon-mine/carbonpanel/actions/runs/53227692451/job/164867774892) | 243.490 | 126.148 | 392 | 400 | 404 | [S2](https://github.com/carbon-mine/carbonpanel/actions/runs/53227692451/job/164867820616) (1159) | 767 | 1191 |
| [7](https://github.com/carbon-mine/carbonpanel/actions/runs/53227692451/job/164874970052) | 263.130 | 158.761 | 476 | 485 | 489 | [P1](https://github.com/carbon-mine/carbonpanel/actions/runs/53227692451/job/164875016025) (1111) | 634 | 1128 |
| [8](https://github.com/carbon-mine/carbonpanel/actions/runs/53227692451/job/164881579215) | 260.357 | 156.875 | 469 | 482 | 486 | [P1](https://github.com/carbon-mine/carbonpanel/actions/runs/53227692451/job/164881621551) (1108) | 634 | 1136 |
| [9](https://github.com/carbon-mine/carbonpanel/actions/runs/53227692451/job/164888046854) | 263.868 | 168.355 | 479 | 488 | 492 | [P1](https://github.com/carbon-mine/carbonpanel/actions/runs/53227692451/job/164888130689) (1085) | 614 | 1111 |
| Median | 249.904 | 137.188 | 421 | 429 | 489 | — | 636 | 1134 |

Queueing varied (backend started 250s into attempt 2). These are repeated
full PR attempts, not independent PRs, merge groups or a measurement of
[`main` at `f5390e029`](https://github.com/carbon-mine/carbonpanel/commit/f5390e029d0719a2fe23dbb6eff2327516869e76)
after the web and Go path changes. Recheck when the race lanes get faster or
on runs without them before proposing a coverage-preserving backend split.
