# Chromium journey comparison (OSS-600)

**Keep one Chromium job.** Both splits shortened the median browser path but
increased browser compute. A race lane finished last in every attempt (services
2 on attempt 7, packages on the other eight). The shorter browser path did not
remove any work from the gate's critical path. Revisit only if that changes.

[PR #1232, run 53254040183](https://github.com/carbon-mine/carbonpanel/actions/runs/53254040183)
used merge `d5f551936` of head `2ef9ffbbc` and base `4580ec7a0`. Nine full
attempts on GitHub Ubuntu 24.04 browser runners compared:

- A: one build, all six commands sequentially.
- B: independent builds for accessibility and the other five journeys.
- C: the same split with a producer and two consumers. Both verified the
  downloaded file tree (including hidden files) against the producer digest
  bound to the revision, run and attempt before serving it.

| Median seconds | Gate | All job-s | Chromium path | Chromium job-s | Longest browser lane |
| --- | ---: | ---: | ---: | ---: | ---: |
| A | 1350 | 4760 | 489 | 486 | 486 |
| B | 1687 | 5295 | 259 | 500 | 257 |
| C | 1211 | 4994 | 295 | 505 | 254 |

B had no gate saving. C's raw median difference was 234 extra job-seconds for
139 fewer gate seconds (1.68 extra runner-minutes per minute saved), **not**
a causal saving. The unsharded packages race lane and two services halves
stayed fixed, but race durations, pool routing and unrelated load varied.
The packages setup-go cache hit throughout. No p95 inference.

## Attempts

Gate is attempt start to gate completion. Minutes sum job durations, not billing.
All layouts waited for scope, unlike the original workflow at `4580ec7a0`.
The [browser pilot](../ci-frontend-selection.md) also waits for scope even
when selection is disabled. Path runs from scope completion
to the last Chromium consumer finishing; queue is the range of job creation to
start. Browser totals include any producer. Build, Chromium installation and
handoff are summed step seconds, not additive wall-time savings. Attempt 5
includes 362s installing Chromium and its dependencies on the journeys runner.

| Attempt | Layout | Gate s | Minutes | Path s | Slowest s | Browser job-s | Queue s | Build s | Install s | Handoff s |
| ---: | --- | ---: | ---: | ---: | ---: | ---: | --- | ---: | ---: | ---: |
| 1 | A | 1674 | 79.33 | 381 | 379 | 379 | 1 | 16 | 19 | 0 |
| 2 | B | 1694 | 88.23 | 247 | 244 | 486 | 2 | 38 | 59 | 0 |
| 3 | C | 1679 | 90.68 | 246 | 209 | 451 | 2 | 16 | 46 | 6 |
| 4 | C | 1165 | 81.57 | 328 | 259 | 505 | 2–30 | 23 | 47 | 5 |
| 5 | B | 1687 | 98.53 | 617 | 614 | 873 | 2–3 | 44 | 395 | 0 |
| 6 | A | 1350 | 83.50 | 495 | 493 | 493 | 1 | 25 | 27 | 0 |
| 7 | B | 1162 | 88.25 | 259 | 257 | 500 | 2 | 42 | 63 | 0 |
| 8 | A | 1279 | 77.15 | 489 | 486 | 486 | 3 | 25 | 26 | 0 |
| 9 | C | 1211 | 83.23 | 295 | 254 | 508 | 1–2 | 25 | 51 | 3 |

All gates passed. Actual command headers matched the [prior job](https://github.com/carbon-mine/carbonpanel/actions/runs/53251585800/job/164909979171):
accessibility, viewport, scope recovery, five-state matrix, OIDC and diagnostics
exactly once, with `OSS245_LIVE_BROWSER=1` confined to diagnostics. Separate
runners isolated ports, fixtures and browser caches. Firefox/WebKit remained
separate and passed each time. Failure, missing artifact and skip checks were
local fixtures, not intentional failures of hosted required checks. The trial
was reverted; no production artifact sharing or selection was enabled.
