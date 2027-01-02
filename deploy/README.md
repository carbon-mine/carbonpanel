# Deployment sources

Keep [Compose](../docker-compose.yml) and the [configuration example](../config.example.yaml)
at the repository root. Moving a recipe does not migrate an installation.
Use the same project name, overrides, bind sources and volumes as before.
Check the resolved configuration before recreating services. If a mount or
identity differs, stop and restore the previous checkout and invocation.
Never delete volumes to reconcile a path change.

## Existing OIDC examples

Before switching from `oidc/<provider>/` to `deploy/examples/oidc/<provider>/`,
record the old project's name, volume names and absolute bind sources with
`docker compose config` in the original directory. Keep the output private.
Git does not move local `.env` files, Compose overrides or generated TLS keys.
Preserve these inputs and the matching certificates outside version control.
Supply the same environment, project name and overrides in the new location;
adjust relative binds to point at the original data. Run the same configuration
check there before starting anything. A different project name can select an
empty Keycloak database volume even when the service name is unchanged.

## Source map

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
