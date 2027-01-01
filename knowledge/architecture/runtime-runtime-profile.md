---
type: Architecture
title: "Runtime model — Runtime profile"
description: "Before the daemon is asked to create a container, docker.PreflightRuntime"
status: stable
owners: [oss-runtime]
code_refs: [cmd/carbon-panel, internal/rpc, internal/proxy, internal/db, internal/docker, internal/docker/resource_enforcement.go, pkg/runtimeprofile, web/src/lib/utils/resource-enforcement.ts, pkg/files, internal/scheduler, internal/operation, internal/reconciler, web]
sources:
  - title: Parent concept
    resource: runtime.md
---
# Runtime profile

Before the daemon is asked to create a container, `docker.PreflightRuntime`
describes the request that was actually resolved: the user the container runs
as, whether the root is read-only, the writable paths, the capability set, the
tmpfs mounts and the network mode. A fatal finding refuses the create with
`ErrRuntimeIncompatible` and a named reason, so an unsupported image, mount or
override fails before it replaces a working container. A warning is logged and
does not block. A moving Minecraft image tag is a warning (`image_unpinned`),
not a boot refusal; pin `name@sha256:<digest>` to keep recreates stable. The
profile records `ImageDigest` and `ImagePinned` only when the reference is
pinned. On a rootless daemon, the default root-then-drop bootstrap is refused
when the world directory is still owned by host uid 0 (`rootless_host_root_data`);
chown the data to the game user first. Daemon rootless mode is read from Engine
`GET /info` during create preflight. The rules and their remedies live in `pkg/runtimeprofile`. Panel's
`CreateContainer` path builds a `RuntimeSpec` after overrides and calls that
package through `docker.DescribeRuntime` / `docker.PreflightRuntime`. Other
callers import the same package; they do not copy the checks. Supported and unsupported combinations
are encoded as a table against the same resolved request `CreateContainer`
builds (`DescribeRuntime` / `PreflightRuntime`): root-then-drop versus an
explicit non-root uid, a read-only root with and without the nsswitch skip,
`CapDrop ALL` with bootstrap capabilities removed, a missing writable `/data`,
rootless plus host-root-owned data, and an unpinned image warning. Existing
`/data` that already belongs to the game uid gets `SKIP_CHOWN=TRUE` so a
restart does not recursively chown; a fresh root-owned directory keeps
bootstrap chown. Root-then-drop with a uid/gid other than the image's
1000:1000 is refused on a read-only root (`read_only_root_blocks_usermod`)
because usermod/groupmod cannot rewrite `/etc`. Start as that numeric user
instead, or keep 1000:1000. Extra override mounts that shadow `/etc`, `/proc`,
`/sys`, `/dev`, or the Docker socket are fatal (`sensitive_mount_target`); a
bind that replaces `/tmp` is a warning (`tmpfs_replaced`). The last `/data`
mount is the effective world bind. Mount support is an explicit matrix
(`pkg/runtimeprofile/capability_matrix.go`): `/data` and `/data/.tmp` must stay
writable, while tmpfs is accepted only at `/tmp`, `/run`, and `/var/tmp`. A
read-only bind below `/data` is accepted when the game does not write there; a
read-only `/data` or `/data/.tmp` is fatal (`data_mount_read_only`,
`work_temp_read_only`), as is a tmpfs at `/data` (`data_mount_volatile`) or an
undeclared tmpfs path (`tmpfs_unsupported_path`). `SKIP_CHOWN=TRUE` with a
`/data` owner that differs from the game uid is fatal
(`skip_chown_owner_mismatch`) because the bootstrap would skip the fix.
Operator security options extend the default `no-new-privileges` instead of
replacing it; disabling no-new-privileges, setting `SKIP_NSSWITCH_CONF=false`,
or combining `read_only=true` with `CARBON_WRITABLE_ROOTFS=1` is refused as a
mandatory-protection conflict. Preflight
must not enable privileged mode, disable no-new-privileges, or make the root
writable to recover. Live game-readiness on an isolated daemon is OSS-247;
the in-repo matrix still runs without that daemon.

