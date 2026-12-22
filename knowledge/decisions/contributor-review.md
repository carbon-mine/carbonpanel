---
type: Decision
title: Manual contributor review triage
description: Surface external contributions and substantial project changes for owner review on request.
status: stable
owners: [oss-runtime]
code_refs:
  - scripts/contributor_review.py
  - scripts/test_contributor_review.py
  - scripts/contributor_review_watch.py
  - scripts/test_contributor_review_watch.py
sources:
  - title: Contributor review harness
    resource: ../../docs/testing/contributor-review.md
---

# Decision

- Invoke contributor triage only at the owner's request. The default scan reads
  GitHub metadata and changed paths and records no contributor identities.
- Route unknown or external contributions and broad changes to owner review.
  Treat shared patterns, architecture, opinionated design, project philosophy,
  public contracts, homepage and promotional material as restricted regardless
  of the author. Read the diff and escalate changes missed by path rules.
- Owner-confirmed contributor exceptions are private and apply per invocation.
  They do not bypass escalation for substantial changes or normal review gates.
- Report incomplete evidence and recheck the exact head before acting. When the
  caller supplies a full head SHA, refuse a different revision. Link the pinned
  base and head comparison only after confirming the file scope is complete.
- An explicit single-PR action may request a review from the owner named for
  that invocation, with the head pinned and an escalated report. The tool never
  grants approval, adds to a merge queue, or merges. Hold restricted changes
  until the owner approves.
- A temporary watch requires owner opt-in and a private, expiring session.
  Each run is read-only without explicit apply mode. The watch remembers
  requests by exact ready head, waits for included CodeRabbit quota after a
  refusal, and leaves findings for the contributor to address in a new revision.
- On a GitHub CLI timeout, the watcher reports the method and resource category
  without exposing command arguments or retrying a potentially accepted write.
