---
type: Decision
title: Read-only public demo artifact
description: Exact-main, host-neutral demo packaging with an immutable manifest, live Nightly recheck and retained last-good rollback.
status: stable
owners: [oss-runtime]
code_refs:
  - .github/workflows/public-demo-artifact.yml
  - scripts/public_demo_artifact.py
  - scripts/demo/public_demo_artifact.py
  - scripts/demo/public_demo_preflight.py
  - scripts/cloudflare_workers_promotion.py
  - scripts/cloudflare_workers_version_upload.py
  - scripts/demo-gate/workers-static-host.mjs
  - scripts/demo/test_public_demo_artifact.py
  - scripts/test_cloudflare_workers_promotion.py
  - scripts/web-demo-build.sh
  - scripts/demo-gate/write-manifest.mjs
  - docs/deployment/public-demo-artifact.md
sources:
  - { title: Public demo artifact contract, resource: ../../docs/deployment/public-demo-artifact.md }
  - { title: ADR 0059, resource: ../../docs/adr/0059-public-demo-nightly-artifact.md }
---

# Decision

- Only `CARBONPANEL_BUILD_PROFILE=demo` selects the publication build:
  `scripts/web-demo-build.sh` writes `web/demo-build` and refuses a
  tree without `demo.json`/`demo-manifest.json`; the normal build refuses demo.
- `demo-manifest.json` binds source and profile to a digest of `carbon-panel-demo-gate/v2`
  and sorted path, size and hash records. Packaging verifies it before and after adding `public-demo-manifest.json`.
- Use `scripts/public_demo_artifact.py` from the pinned checkout for packaging and the trusted workflow revision for preflight.
- Packaging checks out a full 40-hex trusted-main commit, verifies exact-commit
  push CI, builds with an empty base/SPA fallback, and records green-CI evidence
  (run id, matching SHA, `push`, main ref, `completed`, `success`) plus Nightly.
- The publication manifest `asset_sha256` covers every compiled file except the
  manifest, with path, size and per-file hash; a deterministic ZIP sidecar pins
  all three hashes. Validation recomputes them and refuses tampering, traversal,
  symlinks, absolute paths, a non-empty base, a wrong profile/build/gate identity,
  or missing `index.html`, `version.json`, `demo.json` or `demo-manifest.json`.
- Promotion requires a fresh match to the latest eligible Nightly and descent from the retained checkpoint.
  Restore and revalidate its manifest, archive and receipt on failure; never rebuild as proof.
- Manual dispatch with the pinned pre-move console verifies the exact v2 selection (same profile and script,
  output `web/carbon-panel/demo-build`) and bytes but holds for inspection. Only retained rollback may use
  that selection in promotion verification; automatic and current candidates require `web/demo-build`.
- Read-only packaging retains staged bytes and a decision, separate from Pages, Stable and registry writes.
  A pinned checkpoint ties retained bytes and public version to an acknowledged deployment. Missing checkpoints and stale Nightlies hold; malformed evidence fails.
- Cloudflare Workers activation requires explicit numeric 100% traffic, prefers
  deployment ids, rolls back only its candidate, and reconciles ambiguous
  rollbacks read-only; callers serialize; provider and public must agree.
- Version creation uploads verified assets and reads back the UUID and annotations through an injected transport.
  Worker-first routing uses one ASSETS binding, routes from the candidate Git commit and candidate-derived CSP hashes. The uploader reads executable modules from the trusted host commit and verifies that pin on version readback.

# Read next

- [Public demo build profile](public-demo-build-profile.md)
- [Public demo browser gate](public-demo-browser-gate.md)
- [Channel promotion gates](channel-promotion.md)
- [Split Nightly recovery](nightly-recovery.md)
- [Release](../workflows/release.md)
