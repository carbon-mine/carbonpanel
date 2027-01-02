---
type: Decision
title: Go race timing and shard coverage
description: Plan opt-in splits from compiled inventory, not a timing snapshot.
status: stable
owners: [oss-runtime]
code_refs:
  - scripts/ci/race_ci.py
  - scripts/ci/test_race_ci.py
  - scripts/ci/race_timings.json
  - scripts/ci/race_timings.md
sources:
  - title: Race splits and timing snapshot
    resource: ../../scripts/ci/race_timings.md
---

# Decision

- Opt-in race timing reports separate package and top-level test elapsed
  seconds. Do not add overlapping durations or infer zero from missing events.
  The deployed matrix and publication do not depend on timings. Only the
  [opt-in race planner](../../scripts/ci/race_timings.md) uses reviewed medians.
  Partition each delegated package's compiled inventory, verify selected
  passes or skips, and exclude only exact delegated paths from whole-package
  execution. Keep all indices on the same revision, build environment and count.
- Key both weight tables by current full Go import paths. OSS-590 predates
  the [module migration](../../docs/development/go-module-migration.md); only
  the module prefix changed, not the package suffixes, tests or measurements.
- The packages experiment balances whole paths separately from the scheduler
  and rpc test splits. Keep services on their original halves. Require each
  assigned package's terminal result and propagate every child failure, even
  with bounded concurrency. Compare the union against baseline events; command
  times and per-process peak RSS are not additive runner costs.

- [Hosted package comparisons](../../docs/research/race-packages.md) favor two
  package lanes with two workers for the next trial, not a default rollout.
  Keep the original single packages lane as the contention control and retain
  [main and publication behavior](ci-scope-and-publication-queues.md).
- [Paired service runs](../../docs/research/race-services.md) favor weighted
  thirds for contention testing only. Compare against alternating halves under
  multi-PR load before changing the default.
