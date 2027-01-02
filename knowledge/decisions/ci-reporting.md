---
type: Decision
title: Optional CI summaries
description: Keep attempt-specific observations downstream of the permissionless gate.
status: stable
owners: [oss-runtime]
code_refs:
  - .github/workflows/ci.yml
  - scripts/ci/ci_report.py
  - scripts/ci/test_ci_report.py
  - scripts/ci/race_ci.py
  - scripts/workflow-contract.test.mjs
sources:
  - title: Reading CI reports
    resource: ../../docs/ci-reporting.md
---

# Decision

- PR race lanes write best-effort step summaries. Preserve test exit status,
  explicit timing-file behavior and the unchanged unsharded main command.
- The read-only PR/queue reporter follows the gate. It is not a gate dependency,
  a publication signal or a required check. Use public job metadata without
  a token. Keep Actions permissions off both the gate and the reporter.
- Compare the expected job inventory to the exact attempt. Never substitute
  previous-attempt timings for missing jobs. Treat unknown data as unknown,
  not as a successful test, an approved skip or free compute.
- Report runner time, not billing. Historical skip estimates are not observed
  savings or wall-time predictions. See [CI scope](ci-scope-and-publication-queues.md).
