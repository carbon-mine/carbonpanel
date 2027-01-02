---
type: Architecture
title: "Proxmox controller CT — How to check"
description: "Verification entry points for the controller CT artifact"
status: stable
owners: [oss-runtime]
code_refs: [deploy/panel/ct/test_proxmox_controller_ct.py, deploy/panel/ct/test_ct_release_draft_gate.py, .github/workflows/proxmox-controller-ct.yml]
sources:
  - title: Parent concept
    resource: proxmox-controller-ct.md
---
# Check

- Run `python3 -m unittest deploy.panel.ct.test_proxmox_controller_ct deploy.panel.ct.test_ct_release_draft_gate -v`
  on Linux for archive root shape, modes/links, guest evidence, failed-pull
  retry, sticky success, refusals, pin drift and publication gates. The
  ownership fixture skips without root in a disposable runner.
- `python3 scripts/proxmox_controller_ct.py verify-manifest` checks the controller
  version/digest against `docs/version-index.json` Stable (legacy path) or an
  explicit versioned approved pin under `deploy/panel/ct/approved-pins/`
  when the legacy index has not yet advanced, and validates the Debian base
  profile against the manifest.
- The PR workflow builds the real signed rootfs and uploads the verified
  artifact; the publish job re-verifies its digest with `--require-real` and the
  publish gate requires live current canonical Stable version/commit/immutable
  platform digest proof matching the approved pin, plus the public Stable marker
  and product release record, before attaching assets.
- Attachment targets the existing public Stable product release by immutable
  release-id API URL from `gh release view --json` (never `/releases/tags`).
  `scripts/ct_release_draft_gate.py` checks for a public, non-prerelease target
  at the exact product tag+commit, plans uploads (fail closed on incompatible existing
  CT assets; resume only identical missing assets), and verifies all three CT
  asset bytes/digests and preserved non-CT product assets after upload.
- A successful fixture run is not a live `pct` import/boot proof. No such
  runner exists in this lane; record the limitation rather than claiming one.
