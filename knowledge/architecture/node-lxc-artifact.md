---
type: Architecture
title: Unprivileged LXC node artifact lane
description: Separate rootfs artifact lane for unprivileged LXC managed nodes; shares the ADR0019 contract and gates on nested-runtime capabilities.
status: draft
owners: [oss-runtime]
code_refs: [deploy/node/lxc, deploy/node/lxc/node_lxc_artifact.py, deploy/node/lxc/config/provenance.json, deploy/node/lxc/config/provenance.fixture.json, deploy/node/lxc/qualification/QUALIFICATION.md, deploy/node/lxc/qualification/SIGNED-ARCHIVE-EVIDENCE.md, deploy/node/lxc/tests/test_node_lxc.py, docs/deployment/node-lxc-mode.md, .github/workflows/lxc-boot-qualification.yml]
sources:
  - title: ADR 0036 unprivileged LXC node template
    resource: ../../docs/adr/0036-node-lxc-template.md
  - title: Node LXC mode operations
    resource: ../../docs/deployment/node-lxc-mode.md
---

# Parts

- [Unprivileged LXC node artifact lane — Rule](node-lxc-artifact-rule.md) — The unprivileged LXC / Proxmox rootfs template is a separate artifact lane at
- [Unprivileged LXC node artifact lane — Qualification and boot evidence](node-lxc-artifact-qual.md) — Fail-closed boot qualification and runtime evidence boundaries for the LXC artifact lane.
