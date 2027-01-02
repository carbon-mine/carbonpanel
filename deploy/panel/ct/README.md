# Controller CT artifact (OSS-415)

Traditional **amd64 unprivileged Proxmox system CT** rootfs for the Carbon
Panel **controller**. It is not a managed-node LXC, not an OCI application CT,
not a live host provisioning tool, and not a Carbon Panel product release.

## What is shipped

`carbonpanel-controller-ct.tar.zst` is a Debian 13 (`trixie`) minbase rootfs:
signed `debootstrap --force-check-gpg`, Docker Engine/Compose v2 from the signed
Docker apt repository, the first-party controller installer, and a first-boot
systemd unit. Upstream `/usr/share/doc/*/copyright` metadata is retained and a
checksum-bound package/receipt is embedded under
`/usr/share/carbon-panel/`. No database, world, secret, SSH host key or machine
ID is baked in. The controller image is pinned by immutable digest from an
explicit versioned approved pin (`deploy/panel/ct/approved-pins/`)
that must match the live canonical Stable contract (`docs/version-index.json`)
before publication.

## Import contract (run on a Proxmox host you control)

```
CT_STORAGE=local-lvm   # storage holding the CT root disk and template cache
pct create <VMID> "${CT_STORAGE}:vztmpl/carbonpanel-controller-ct.tar.zst" \
  --arch amd64 --ostype debian --unprivileged 1 --features nesting=1,keyctl=1 \
  --net0 name=eth0,bridge=<bridge>,ip=dhcp --memory 2048 --cores 2
pct start <VMID>
```

- Keep the default AppArmor profile. Do **not** set `privileged=1`,
  `unrestricted`, or a host Docker socket mount. No `/dev/kvm` or device
  passthrough is required. `nesting=1,keyctl=1` are the minimal Proxmox
  features for unprivileged nested Docker; no host security setting is changed.
- `carbon-panel-ct-firstboot.service` runs once after `network-online.target`
  and `docker.service`, retries on failure with a 30 s backoff and a 900 s
  bound, and delegates all existing-state decisions to the bundled installer.
  A failed pull leaves resume state and is never reported as success; an
  operator's existing compose/data is never replaced.
- Nested Docker and controller health run inside the guest only. No live
  enrollment, public port, registry push or host edit occurs in this lane.

## Build / verification / publication

PR and branch qualification runs build the real rootfs, archive it with GNU tar
(`--numeric-owner --acls --xattrs`, standard zstd frames), verify root shape
(`./etc`, `./usr`, `./sbin`), ownership/modes/links, the enabled first-boot
`multi-user.target.wants` symlink, guest OS/init/Docker evidence, pin agreement
and first-boot success/refusal/idempotence, then upload the exact verified
artifact.

Publication attaches the verified CT archive, `.sha256` and package receipt to
the **existing public Stable product release** (exact product tag/release id,
commit and digest) from exact `main` only, gated on the live main API SHA,
successful exact-commit main CI, `publish=true`, live public Stable marker,
independently verified product release record, immutable OCI distribution and
amd64 child digests matching the approved pin, and re-verification of the
same-run artifact digest with `--require-real`. It never creates a standalone
`controller-ct-v*` prerelease and never updates product tags, aliases or images.
Existing release assets are preserved; CT assets are uploaded only when missing
and fail closed if an existing CT asset digest differs.

## Receipt

The existing public Stable product release attaches `package-receipt.json`
alongside the archive and its `.sha256`. Read what actually shipped with the
exact digest-bound asset:

```
gh release download carbonpanel-vX.Y.Z -p package-receipt.json
python3 -m json.tool package-receipt.json
```

It records the signed base `InRelease` digest, Docker upstream key fingerprint,
exact package names, versions and per-file SHA-256 values.

`pct` import/boot qualification is **not run** in this repository lane: no safe
suitable Proxmox runner is available. Archive/fixture gates are evidence of
artifact shape and first-boot contract only, not of a live Proxmox import.
