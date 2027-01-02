---
type: Decision
title: Isolated PR contention benchmark
description: Keep manual full-scope replicas separate from CI and publication.
status: stable
owners: [oss-runtime]
code_refs:
  - .github/workflows/ci.yml
  - .github/workflows/ci-benchmark.yml
  - scripts/ci/benchmark.py
  - scripts/ci/benchmark_report.py
  - scripts/ci/benchmark_workflow.py
  - scripts/ci/test_benchmark.py
  - scripts/ci/test_benchmark_report.py
  - scripts/ci/test_benchmark_workflow.py
sources:
  - title: Contention measurement and stop procedure
    resource: ../../docs/research/ci-contention.md
---

# Decision

- Generate the manual mirror with `python3 -m scripts.ci.benchmark_workflow`.
  It exercises the full PR topology, not main's unsharded race command. Keep
  its name, gate and concurrency groups separate from production checks.
- Dispatch only an approved current main SHA, one bounded batch at a time.
  Require the approved experiment ID, variant and replica bound at every root.
  Confirm capacity and monitor other checks; stop only verified replicas.
  Never dispatch from review branches or treat replica artifacts as release proof.
- Compare the retained layout and candidate A only. Keep both browser engines,
  frontend quality and MCP. Unavailable variants and missing measurements
  are not evidence of savings. Require real PR calibration, current inventory
  parity and matched batches before interpreting contention.
- See [PR demand simulation](../testing/ci-demand-simulation.md) for historical
  forecasts and [CI reporting](ci-reporting.md) for real PR summaries.
