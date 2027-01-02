# Script index

Run commands from the repository root. Paths below are relative to `scripts/`.
Use Python 3 for `.py`, Bash for `.sh`, PowerShell for `.ps1`, Bun for
`.ts` and Node for `.mjs` unless noted. For example:

```sh
bash scripts/verify.sh fast
python3 -m unittest scripts.ci.test_check_lint_report
```

The **oss-runtime** team owns the commands below, including forwarding
launchers. The area column identifies the responsible subsystem. Existing
documented build and installer paths are supported entry points, not
temporary aliases. Keep launchers with their implementation and test both
when changing arguments, working directories or packaging. An old checkout
must use the scripts and layout at its own revision. See the
[deployment map](../deploy/README.md) for the implementation behind each
product command.

## Development and verification

| Area | Entry points | Purpose |
| --- | --- | --- |
| Development | [dev.sh](dev.sh), [dev.ps1](dev.ps1), [dev.ts](dev.ts) | Start the development processes through Bun. |
| Development | [Update-CarbonPanelDev.ps1](Update-CarbonPanelDev.ps1) | Preview a nightly update to the existing local WSL Compose installation. Dry-run by default; `-Apply` backs up its database and recreates the scoped service. |
| CI | [verify.sh](verify.sh), [check-toolchain-policy.mjs](check-toolchain-policy.mjs) (Bun), [test-ignore-policies.py](test-ignore-policies.py) | Local gates, toolchain pins and ignore policies. |
| CI | [check_rulesets.py](check_rulesets.py), [check_acceptance_matrix.py](check_acceptance_matrix.py) | Check repository rules and evidence paths. |
| Build | [go_mod_download.py](go_mod_download.py), [proto-generate.mjs](proto-generate.mjs) (Bun), [generate-docs-service-catalog.mjs](generate-docs-service-catalog.mjs) | Module downloads, clients and service metadata. |
| Console | [web-build.sh](web-build.sh), [web-demo-build.sh](web-demo-build.sh) | Ordinary and public-demo builds are separate. |
| Review | [manual-review/review.sh](manual-review/README.md), [review/run.mjs](review/README.md), [demo-gate/run.mjs](demo-gate/README.md) | See the linked guides for dependencies, fixtures and supported options. |

## Verification fixtures

| Area | Entry points | Purpose |
| --- | --- | --- |
| Windows | [windows-verification-evidence.ps1](windows-verification-evidence.ps1), [test-windows-verification-evidence.ps1](test-windows-verification-evidence.ps1) | Dot-source the first file in PowerShell; see [Windows evidence](../docs/testing/windows-verification.md) for collection and policy tests. |
| Windows | [windows-clean-profile-ci.ps1](windows-clean-profile-ci.ps1), [test-windows-clean-profile-ci.ps1](test-windows-clean-profile-ci.ps1), [test-update-carbonpaneldev.ps1](test-update-carbonpaneldev.ps1) | The first is [workflow-only](../.github/workflows/windows-clean-profile.yml) on an opted-in disposable GitHub-hosted Windows runner. The other two are test fixtures. |
| Node | [`python3 -m deploy.node.installer.test_node_installer_fixture`](../deploy/node/installer/test_node_installer_fixture.py), [qualify-node-installer-systemd.sh](qualify-node-installer-systemd.sh) | Offline installer checks; the second requires an owned, disposable [Linux systemd environment](../docs/deployment/node-installer.md#linux-systemd-qualification-fixture). |
| Console | [dev.test.ts](dev.test.ts), [web-build-selector.test.mjs](web-build-selector.test.mjs) | Run with `bun test` and `node --test`, respectively. |
| Review | [a11y](manual-review/e2e/a11y-check.mjs), [changelog](manual-review/e2e/changelog-switcher-dom.mjs), [worldview](manual-review/e2e/worldview-five-state-matrix.mjs) | Use the [CI browser setup](../.github/workflows/ci.yml). Packaged accessibility routes need production assets; World View uses Vite by default. Run the changelog helper through its [Python driver after building the site](../docs/deployment/website-publishing.md#build-and-verify). |

## Distribution and operations

These are interfaces, **not** a sequence to run. Follow the
[operations and release guides](../docs/README.md) before invoking commands
that alter data, deploy services or publish artifacts.

| Area | Entry points | Purpose |
| --- | --- | --- |
| Panel | [build.sh](build.sh), [docker-cd.sh](docker-cd.sh) | Build and delivery tooling. |
| Panel | [snapshot-panel-db.sh](snapshot-panel-db.sh), [compose-upgrade.sh](compose-upgrade.sh), [compose-upgrade-rollback.sh](compose-upgrade-rollback.sh) | Database snapshot, upgrade and rollback. |
| Panel | [proxmox/install-carbon-panel.sh](proxmox/install-carbon-panel.sh) | Install or update an existing guest. |
| Node | [install-node.sh](install-node.sh), [build-runtime-installer.sh](build-runtime-installer.sh), [build-runtime-lxc.sh](build-runtime-lxc.sh), [build-runtime-qcow2.sh](build-runtime-qcow2.sh) | Install a node or prepare distribution artifacts. |
| Versions | [version_contract.py](version_contract.py), [version_bump.py](version_bump.py), [openapi_version.py](openapi_version.py) | Shared version and schema contracts. |
| Node | [node_vm_arm64_acceptance.py](node_vm_arm64_acceptance.py), [node_vm_boot_qual.py](node_vm_boot_qual.py), [node_vm_build.py](node_vm_build.py), [node_vm_integrity.py](node_vm_integrity.py), [node_vm_upgrade.py](node_vm_upgrade.py), [node_vm_verify_image.py](node_vm_verify_image.py) | Arm64 workflow orchestration and VM qualification tools. |
| Panel | [proxmox_controller_ct.py](proxmox_controller_ct.py), [ct_release_draft_gate.py](ct_release_draft_gate.py), [qualify_packaged_panel_restore.py](../deploy/panel/compose/qualify_packaged_panel_restore.py), [qualify_panel_systemd.py](../deploy/panel/compose/qualify_panel_systemd.py) | Controller distribution checks. Qualification requires disposable GitHub-hosted runners and workflow arguments: [`python3 -m deploy.panel.compose.qualify_packaged_panel_restore`](../.github/workflows/panel-restore-qualification.yml) and [`python3 -m deploy.panel.compose.qualify_panel_systemd`](../.github/workflows/qualify-panel-systemd.yml). |
| Artifacts | [runtime_artifacts.py](runtime_artifacts.py) | Runtime artifact checks. |
| Website | [build_website.py](build_website.py), [check_website.py](check_website.py), [check_website_headers.py](check_website_headers.py), [browser_version_check.py](browser_version_check.py) | Build and validate routes, headers and browser behavior. |
| Website | [changelog_page.py](changelog_page.py), [changelog_browser_check.py](changelog_browser_check.py), [wait_pages_artifact.py](wait_pages_artifact.py) | Changelog and Pages checks. |
| Website | [check_brand_assets.py](check_brand_assets.py), [generate_brand_icons.py](generate_brand_icons.py), [generate_social_cards.py](generate_social_cards.py), [sync_brand_assets.py](sync_brand_assets.py), [showcase_assets.py](showcase_assets.py) | Asset generation and verification. |
| Demo | [cloudflare_workers_promotion.py](cloudflare_workers_promotion.py), [cloudflare_workers_legacy_bootstrap.py](cloudflare_workers_legacy_bootstrap.py) | Restricted operations; follow the [demo runbook](../docs/deployment/public-demo-artifact.md). |
| Demo | [public_demo_artifact.py](public_demo_artifact.py), [public_demo_worker_rollout.py](public_demo_worker_rollout.py) | Pinned artifact checks and recovery via `python3 -m scripts.public_demo_worker_rollout`. |
| Release | [release.py](release.py), [docs_publication_gate.py](docs_publication_gate.py), [historical_version_proposal.py](historical_version_proposal.py), [dockerhub_description.py](dockerhub_description.py), [docker_readable_aliases.py](docker_readable_aliases.py) | See the [release command reference](releases/README.md) for package imports, recovery and archive rehearsals. |
| MCP | [validate_mcp_server_json.py](validate_mcp_server_json.py), [mcp_ghcr_preflight.py](mcp_ghcr_preflight.py), [mcp_build_only_packaged_smoke.py](mcp_build_only_packaged_smoke.py), [mcp_stdio_smoke.py](mcp_stdio_smoke.py), [test_mcp_real_binary.py](test_mcp_real_binary.py) | See [MCP checks](mcp/README.md) for required arguments. |
| MCP | [mcp-full-coverage-gate.sh](mcp-full-coverage-gate.sh), [mcp-generated-artifacts-check.sh](mcp-generated-artifacts-check.sh), [mcp-smoke.mjs](mcp-smoke.mjs) | Coverage, generated output and knowledge checks. |

## Family checks

The implementation packages are [ci](ci/), [website](website/),
[releases](releases/), [mcp](mcp/), [node](node/) and [demo](demo/).
Prefer `python3 -m scripts.<family>.<module>` for internal Python commands.
Use a nested file path only when its workflow or runbook explicitly does so.
For instance, use the flat launchers or dotted modules for the website builder
and Arm64 acceptance driver; their nested files require package imports.
Import implementations rather than the compatibility launchers. For example,
use `from scripts.releases import release`. The [CI scope](ci/ci_scope.py),
[module selector](ci/module_build_scope.py), [race driver](ci/race_ci.py),
[race matrix](ci/race_matrix.py) and [lint report check](ci/check_lint_report.py)
are internal workflow tools. See [race splits](ci/race_timings.md) and the
[offline CI simulator](../docs/research/ci-simulator.md) for research commands.


Keep a test beside the implementation it exercises. Use dotted module names
from the root without setting `PYTHONPATH`. Update the explicit workflow
commands **and** path filters when moving files. A path filter alone does
not run a test. Run `bun test scripts/ci/python-discovery.test.mjs` to compare
tracked Python suites with workflow commands; also compare the tests collected
before and after a move. For changes to race coverage, check the compiled Go
test inventory rather than counting workflow jobs.
