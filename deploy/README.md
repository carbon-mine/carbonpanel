# Deployment sources

Keep [Compose](../docker-compose.yml) and the [configuration example](../config.example.yaml)
at the repository root. Moving a recipe does not migrate an installation.
Use the same project name, overrides, bind sources and volumes as before.
Check the resolved configuration before recreating services. If a mount or
identity differs, stop and restore the previous checkout and invocation.
Never delete volumes to reconcile a path change.

| Product | Source and build context |
| --- | --- |
| Panel | [Image](panel/Dockerfile.carbon-panel) built from the repository root; [Compose helpers](panel/compose/), [existing guest installer](panel/proxmox/) and [controller CT](panel/ct/) |
| Node | [Installer](node/installer/), [VM](node/vm/) and [LXC](node/lxc/) distribution inputs, builders and checks |
| MCP | [Image](mcp/Dockerfile.mcp) built from the repository root and [server metadata](mcp/mcp.server.json); the [mock](../scripts/review/fixtures/mcp/) is an integration fixture only |
| Modules | [Geyser](geyser/Dockerfile.geyser) and [status](status/Dockerfile.status) built from the repository root |
| Release | [Assembly recipe](release/Dockerfile.release) built from a staged context of binaries and configuration, not the checkout |
| Website | [Deployment rules and Worker](website/); site sources stay in [website/](../website/) |
| Examples | [OIDC configurations](examples/oidc/) are optional, not release inputs |

The **oss-runtime** team maintains these sources and the
[supported commands](../scripts/README.md). Keep standalone installer copies
usable without the checkout. Use the product packages above for Python imports,
not the command launchers. Build historical versions with the recipes and
artifacts from that revision. Keep generated images outside the source tree.

See the [operator guides](../docs/README.md) for installation, qualification
and recovery procedures.
