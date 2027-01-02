---
type: Workflow
title: Model pull request CI demand
description: Compare runner costs and gate delays using a pinned trace and explicit pool assumptions.
status: stable
owners: [oss-runtime]
code_refs:
  - scripts/ci/ci_simulator.py
  - scripts/ci/test_ci_simulator.py
  - scripts/ci/testdata/ci_timings.csv
sources:
  - title: Offline PR concurrency model and assumptions
    resource: ../../docs/research/ci-simulator.md
---

# Replay

Run `python scripts/ci/ci_simulator.py --raw` to inspect per-job timelines.
Observed timings start at the attempt, not the PR event; developer wait is unknown.
Compare the held-out baseline before interpreting forecasts. Refresh timings
and the dependency model together when updating the baseline. The pinned
browser jobs were independent roots; the [current browser policy](../decisions/ci-frontend-selection.md)
adds a scope wait that the historical simulation does not include.

- The offline PR simulator replays a pinned baseline. Compare shard balance
  only for complete, successful sibling groups within a replica. Forecast variants
  and eligibility labels do not authorize skips, routing changes or live runs.

See [CI scope and publication](../decisions/ci-scope-and-publication-queues.md).
