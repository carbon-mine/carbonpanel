---
type: Decision
title: Manual contributor review triage
description: Surface external contributions and substantial project changes for owner review on request.
status: stable
owners: [oss-runtime]
code_refs:
  - scripts/contributor_review.py
  - scripts/test_contributor_review.py
sources:
  - title: Contributor review harness
    resource: ../../docs/testing/contributor-review.md
---

# Decision

- Invoke contributor triage only at the owner's request. It reads GitHub
  metadata and changed paths and records no contributor identities.
- External contributions and changes to shared patterns, architecture,
  public contracts or project direction require the owner's review.
- Owner-confirmed contributor exceptions are private and apply per invocation.
  They do not bypass escalation for substantial changes or normal review gates.
- Report incomplete evidence and recheck the exact head before acting. When the
  caller supplies a full head SHA, refuse a different revision. Link the pinned
  base and head comparison only after confirming the file scope is complete.
