---
type: Overview
title: Repository map
description: Top-level directory owners and locations for operations runbooks, acceptance matrices and publication data.
status: stable
owners: [oss-runtime]
code_refs: [.agents, cmd, go.mod, internal, gen/go, proto, web, website, docs, deploy, scripts]
sources:
  - title: Design specification
    resource: ../DESIGN.md
  - title: Documentation ownership
    resource: ../docs/README.md
---

# Layout

See [ADR 0061](../docs/adr/0061-repository-layout.md) for proposed owners; keep this map, DESIGN.md §4.5–4.6 and their checks on live paths.

| Path | Owns |
| --- | --- |
| `.agents/skills` | Procedures for coding agents, one folder each, with test prompts in `evals.json`. Rules stay in the documents they link to. `AGENTS.md` lists the skills for agents that do not load this folder |
| `cmd/carbon-panel` | Daemon entrypoint and exit status |
| `internal/app/panel` | Command handling, daemon composition and resource lifetime |
| `cmd/carbon-fault-harness` | Fault-injection harness for tests |
| `cmd/carbon-storage` | Worldstore JSON worker and nodestorage accessor mode for remote transport |
| `cmd/carbonpanel-mcp` | stdio MCP server binary for bounded operator workflows |
| `cmd/geyser`, `cmd/status` | Auxiliary binaries |
| `internal` | Private controllers and subsystems; `internal/mcp` owns the MCP tool catalog and typed Connect clients |
| `gen/go/carbonpanel/v1` | Generated protobuf types and `carbonpanelv1connect` clients and handlers for `carbonmine.dev/panel`; see [Go module boundary](decisions/go-module-boundary.md) |
| `proto/carbonpanel/v1` | Connect-RPC contracts |
| `web` | SvelteKit console, Go embed package, standalone demo profile, generated TypeScript in `web/src/lib/proto` and marketing homepage fragments |
| `website` | Astro project for the public pages, shared presentation, Starlight guides and version-scoped documentation assets |
| `docs` | [Documentation map](../docs/README.md), design system and backports. Use `operations/` for runbooks, `deployment/` for installation and publishing, `development/` and `releases/` for contributor workflows, `testing/` for acceptance matrices and action inventories |
| [Deployment map](../deploy/README.md) | Product recipes, distribution checks and `deploy/examples/oidc`; `scripts/proxmox/install-carbon-panel.sh` installs/updates the controller in an existing guest via shipped Compose/image seams; `scripts/ct_release_draft_gate.py` guards draft-only controller-ct publication |
| [Script index](../scripts/README.md) | Command owners and supported launchers; import family packages instead. `scripts/review/fixtures` holds qualification fixtures including the disposable rootless Docker rehearsal. |
| `deploy/node` | Node installer and VM QCOW2/cloud-init build definitions |
| `deploy/node/lxc` | Unprivileged LXC rootfs artifact lane (see [Node LXC artifact](architecture/node-lxc-artifact.md)) |
| `deploy/panel/ct` | Debian 13 unprivileged system CT rootfs for the controller (see [Proxmox controller CT](architecture/proxmox-controller-ct.md)) |

# Rule

Do not add a top-level directory without a concept that names its owner and
boundary. If a directory exists only for one subsystem, document that subsystem
under `architecture/` instead.

Internal packages must have a runtime caller or an explicitly supported tool
or test seam. Keep unimplemented feature requirements in Jira; an uncalled
placeholder that returns synthetic credentials is not a provisioned capability.

Keep the release catalog (`release-history.json`), website pins (`website-source.json`)
and `maintained-guides.json` at the `docs/` root. Starlight holds user guides,
ADRs hold accepted design and knowledge holds governing concepts. Jira owns current work and status.
Dated plans, audits and research retain their recorded scope; handoff prompts,
checkout ledgers and workstation configuration are not durable project context.

# Read next

- [Runtime model](architecture/runtime.md)
- [RPC contract](architecture/rpc-contract.md)
- [Testing and verification](testing/verification.md)
