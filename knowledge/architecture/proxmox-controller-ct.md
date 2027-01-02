---
type: Architecture
title: "Proxmox controller CT"
description: "Importable Debian 13 system CT rootfs for the Carbon Panel controller"
status: stable
owners: [oss-runtime]
code_refs: [deploy/panel/ct, scripts/proxmox_controller_ct.py, scripts/ct_release_draft_gate.py, .github/workflows/proxmox-controller-ct.yml]
sources:
  - title: Artifact runbook
    resource: ../../deploy/panel/ct/README.md
---
# Shape

OSS-415 ships one traditional amd64 **unprivileged system CT** rootfs for the
controller. It is distinct from the managed-node LXC lane and from OCI app
CTs. The base is signature-verified Debian 13 `trixie` from `debootstrap`;
Docker/Compose come from the signed Docker apt repo; the controller image is
digest-pinned by an explicit versioned approved pin and publication requires
live current canonical Stable / immutable platform digest proof.

The archive root is a real rootfs (`./etc`, `./usr`, `./sbin`). Build metadata
lives in `/usr/share/carbon-panel`. First boot is
`carbon-panel-ct-firstboot.service`, ordered after guest network and Docker,
retrying on failure, and delegating all existing-state decisions to the
bundled installer. Qualify changes to both the source under `deploy/panel/proxmox/`
and its standalone copy under `scripts/proxmox/`; the CT must contain the same
installer bytes. No host socket, privileged CT, baked identity or secret is
shipped. Publication attaches the verified CT assets to the existing public
Stable product release (independently verified tag/release id/commit/digest);
it never creates a standalone `controller-ct-v*` prerelease. The internal
`controller-ct-v*` version remains only for manifest/OCI metadata. Uploads
fail closed on incompatible existing assets and resume only identical missing
assets without clobbering release notes, aliases or product assets.
