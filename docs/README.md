# Documentation map

| Need | Authoritative source |
| --- | --- |
| Install the panel | [Docker Compose](../website/src/content/docs/getting-started/docker-compose.mdx), [prebuilt binaries](../website/src/content/docs/getting-started/prebuilt-binaries.mdx) and [deployment modes](deployment/deployment-modes.md) |
| Configure or use the panel | [User guides](../website/src/content/docs/index.mdx), authored in the Starlight content tree |
| Connect an AI assistant / MCP server | [MCP server guide](../website/src/content/docs/guides/mcp-server.mdx), [distribution smoke](testing/runbook-mcp-smoke.md) and [ADR 0034](adr/0034-mcp-server-distribution.md) |
| Operate a server or restore the panel database | [Server operations](operations/runbook-server-operations.md), [panel database recovery](operations/runbook-panel-db-restore.md), and [other runbooks](operations/) |
| Release or roll back | [Release operations](releases/README.md), [verify downloads](releases/README.md#downloads), [bundle installation](releases/release-bundle.md) and [Nightly recovery](releases/nightly-recovery.md) |
| Maintain a Go integration | [Go module migration and compatibility](development/go-module-migration.md) |
| Test a change | [Local checks](development/README.md#checking-a-change-locally), [validation policy](testing/validation.md) and [Windows verification](testing/windows-verification.md) |
| Check acceptance and feature coverage | [Acceptance matrix](testing/oss-406-acceptance-matrix.md), [live checks](testing/oss-live-acceptance-matrix.md), [feature inventory](testing/oss-feature-completeness-matrix.md) and [admin action inventory](testing/oss358-admin-action-audit-inventory.md) |
| Develop and verify a change | [Contributor guide](../AGENTS.md), [development commands](development/README.md), and [verification](../knowledge/testing/verification.md) |
| Review advisories with no patched release | [Dependency security review](development/dependency-security-review.md) — weekly owner/cadence and re-check steps |
| Understand accepted architecture | [ADR register](../knowledge/decisions/adrs.md) and the records in `adr/` |
| Find subsystem constraints and code ownership | [Knowledge index](../knowledge/index.md) and [repository map](../knowledge/repo-map.md) |
| Read a dated proposal or investigation | `plans/`, `research/` and `issues/`; check each document's scope, revision and evidence limits |
| Find a historical review or verification procedure | `audits/` for revision-scoped findings and `testing/` for reusable procedures and test budgets |
| Find current work, acceptance and status | [Carbon Panel OSS Jira board](https://carbonpanel.atlassian.net/jira/software/projects/OSS/boards/2) |

Plans, reviews and historical tracker identifiers preserve the context of their
recorded revision. Current implementation status lives in Jira; historical
handoffs and checkout ledgers do not establish current branch or runtime state.

## Published documentation

The [Astro project](../website/) builds the public pages and Starlight guides
with one presentation. Published product guides, examples and API schemas
follow the commits selected in [website-source.json](website-source.json), not
uncommitted guide edits. See [website publishing](deployment/website-publishing.md) for
snapshot isolation, backports, maintained operational guides and local previews.

The MCP server guide is available in the [Stable documentation](https://carbonpanel.dev/docs/guides/mcp-server/) and the [Nightly documentation](https://carbonpanel.dev/docs/nightly/guides/mcp-server/).

## Links from earlier distributions

Earlier release bundles link to the release guide on the default branch.
Authored guide links also use that branch, although the site builder pins
them to each snapshot's revision when rendering. These addresses still work: [releases](releases.md), [database restore](runbook-panel-db-restore.md),
[MCP smoke tests](runbook-mcp-smoke.md) and [website publishing](website-publishing.md).
These pages preserve links and headings, not duplicate procedures. Use the
destinations in the table above for new links. Release maintainers should
retain each pointer while a supported archive or guide source links to it.

## Machine-readable sources

The [release catalog](release-history.json), [alias map](docker-readable-aliases.json)
and [version index](version-index.json) keep their paths under `docs/`. See
[release history](releases/release-history.md) for how tags are classified.
The [changelog declaration](changelog-source.json) reads `release_notes` from
this checkout and verifies each digest. Its `upgrade_links` refer to the
original tag; do not rewrite those paths to follow a later checkout.
[Maintained guides](maintained-guides.json) and [website pins](website-source.json)
select different inputs. Keep backport paths relative to their original
application revision. The [acceptance evidence contract](acceptance/README.md)
describes how to record a verified result, separately from test instructions.

## Deployment scope

The [deployment matrix](deployment/deployment-modes.md) defines the installation modes
shipped by this repository. Features not listed there are not part of the
supported self-hosted deployment.
