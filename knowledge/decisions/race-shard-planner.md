---
type: Decision
title: Go race timing and shard coverage
description: Plan opt-in splits from compiled inventory, not a timing snapshot.
status: stable
owners: [oss-runtime]
code_refs:
  - scripts/race_ci.py
  - scripts/test_race_ci.py
  - scripts/race_timings.json
  - scripts/race_timings.md
sources:
  - title: Race splits and timing snapshot
    resource: ../../scripts/race_timings.md
---

# Decision

- Opt-in race timing reports separate package and top-level test elapsed
  seconds. Do not add overlapping durations or infer zero from missing events.
  The deployed matrix and publication do not depend on timings. Only the
  [opt-in race planner](../../scripts/race_timings.md) uses reviewed medians.
  Partition each delegated package's compiled inventory, verify selected
  passes or skips, and exclude only exact delegated paths from whole-package
  execution. Keep all indices on the same revision, build environment and count.

Keep the [PR and publication policy](ci-scope-and-publication-queues.md)
unchanged until paired hosted runs prove coverage and timing improvements.
