# Historical version replacement (Nightly proposal)

**Status:** isolated Nightly proposal. Owner-approved display replacement prepared
locally; **not published**. The machine-readable source is
[`historical-version-replacement.json`](historical-version-replacement.json) and
the fail-closed audit is `python scripts/historical_version_proposal.py audit`.
Audit exit `0` means only that the proposal is internally consistent; it does
**not** mean the replacement is publication-ready. `preflight` is the no-go
publication gate and exits `1` while the replacement artifacts are absent.

This proposal does not move a Git ref, create or delete a tag, publish or delete
an asset, edit a release entry, change a registry alias, create a redirect or
compatibility alias, or touch the live site. It preserves every disputed and
upstream record in [`docs/release-history.json`](../release-history.json) with
attribution. No replacement artifact exists, so the proposed labels must not be
presented as downloadable releases.

## Approved mapping

| Proposed public display | Existing source identity | Source kind | Artifact identity |
| --- | --- | --- | --- |
| `1.0.0` | `v1.0.40` | Published GitHub release #448304811 | Unchanged `v1.0.40` |
| `2.0.0-preview.1` | `v3.0.0-alpha.1` | Verified GHCR-only preview | Unchanged `3.0.0-alpha.1` |
| `2.0.0` | `carbonpanel-v2.0.0` | Existing source-only annotated tag | Unchanged `carbonpanel-v2.0.0` |
| `2.0.1` | `carbonpanel-v2.0.1` | Retained, unchanged | `carbonpanel-v2.0.1` |
| `2.1.0` | `carbonpanel-v2.1.0` | Retained, unchanged | `carbonpanel-v2.1.0` |
| `2.2.0` | `Unreleased` candidate | Retained, unchanged | None claimed |

The display label is not a tag. In particular, `1.0.0` must not become a second
name for the published `v1.0.40` release, and `2.0.0-preview.1` is not a valid
product tag under the current `carbonpanel-vMAJOR.MINOR.PATCH[-alpha|beta|rc].N`
grammar. Both are presentation-only labels until a genuinely new, qualified
artifact set exists.

## Removed from the public Carbon Panel timeline

These four entries disappear from the public timeline. They remain in the
provenance catalog with their original repositories and references. The
canonical remote identity (object, peeled commit, ancestry and catalog
classification/provenance) of each entry is recorded in the JSON and validated;
duplicate displays, duplicate tags and any fifth removed entry are rejected. A
clean checkout resolves each ref to that canonical identity. If a retired or
inherited ref is absent from a clean public clone, validation uses the recorded
canonical identity and prints an explicit `tag not present in this repository`
note; a live ref always wins, and current source tags never fall back.

| Removed display | Tag | Evidence | Retained attribution |
| --- | --- | --- | --- |
| `1.0.38` | `v1.0.38` | Canonical remote identity: lightweight object `fed0ca10…` (an ancestor of the audit base). A worker-local annotated ref `68ce7f95…` peels to `ea2f9731…` (not an ancestor); it is retained as separate anomaly evidence, never as the identity. | `carbonpanel-source-only`, origin-only, canonical/local discrepancy recorded. |
| `3.0.0-beta.4` | `v3.0.0-beta.4` | Origin annotated `e1fa3679…` peels to `896ea7a1…` (an ancestor); upstream `discohaus/discopanel` uses lightweight `a550598d…` for the same name. Origin has no release. | `upstream-name-collision`; upstream assets stay attributed upstream. |
| `2.0.15` | `v2.0.15` | Inherited upstream commit `ba7eb27c…`; not an ancestor of the audit base; no Carbon Panel release. | `upstream-identical`, upstream repository named. |
| `3.0.0-beta.3` | `v3.0.0-beta.3` | Inherited upstream commit `d212d112…`; not an ancestor of the audit base; no Carbon Panel release. | `upstream-identical`, upstream repository named. |

`v1.0.0` already exists as the inherited 2025 Go-module tag object
`c92a9d68…` at `33b5bb5d…`. It is provenance, not an alias for this proposal. It
must never be moved, retargeted or used as the `1.0.0` download identity.

## Audit evidence

All facts below are read-only from the checkout at the audited `HEAD`. The
canonical remote tag identity is the source of truth; the worker-local `v1.0.38`
anomaly is recorded only as evidence and must match the live ref exactly if it is
present. Ancestry is evaluated against the recorded audit base `origin/main` =
`388ca544…`, never a transient `HEAD`, and the base must still be on
`origin/main`. Registry and
GitHub asset facts are the recorded inventory in
[`release-history.json`](../release-history.json); this worker made **no live
registry or release query**.

### Tag ancestry

| Tag | Object | Peeled commit | Ancestor of audit base |
| --- | --- | --- | --- |
| `v1.0.40` | annotated `85a0b2c7…` | `f88748be…` | yes |
| `v3.0.0-alpha.1` | lightweight | `5bbc06fe…` | yes |
| `carbonpanel-v2.0.0` | annotated `e5de7def…` | `69ddb46d…` | yes |
| `carbonpanel-v2.0.1` | lightweight | `46d2cbc7…` | yes |
| `carbonpanel-v2.1.0` | lightweight | `7b17d06d…` | yes |
| `v1.0.38` (canonical identity) | lightweight | `fed0ca10…` | yes |
| `v1.0.38` (worker-local anomaly, evidence only) | annotated `68ce7f95…` | `ea2f9731…` | **no** |
| `v3.0.0-beta.4` | annotated `e1fa3679…` | `896ea7a1…` | yes |
| `v2.0.15` | lightweight | `ba7eb27c…` | **no** |
| `v3.0.0-beta.3` | lightweight | `d212d112…` | **no** |
| `v1.0.0` (inherited provenance) | annotated `c92a9d68…` | `33b5bb5d…` | **no** |

### Rollback references

The tracked rollback identity is still `1.0.40` / `f88748be…` /
`sha256:ead260ef…` in:

- `scripts/releases/release.py` (`LEGACY_STABLE_TAG`, `LEGACY_STABLE_COMMIT`,
  `LEGACY_STABLE_DIGEST`, `ROLLBACK_MINOR`, `ROLLBACK_VERSION`);
- `docs/website-source.json` and `docs/version-index.json`
  (`artifacts.compatibility.rollback_version`);
- `docs/releases/README.md` upgrade notes and container table;
- `.github/workflows/upgrade-rehearsal.yml`,
  `.github/workflows/qualify-panel-systemd.yml` and `.github/workflows/cd.yml`;
- `scripts/releases/docker_readable_aliases.py`, `scripts/releases/upgrade_rehearsal_ci.py`;
- `packaging/proxmox-controller-ct/manifest.json`.

### Published assets and metadata

`v1.0.40` is release `#448304811`: non-draft, non-prerelease, eight recorded
assets (five native archives, `checksums.txt`, `openapi.yaml`,
`release-manifest.json`), manifest digests recorded in the catalog, and stable
image digest `sha256:ead260ef33c9a9fa8929097e4e50db02243e8889a74efeb95c8fda622862c001`.
The proposed `1.0.0` display must continue to resolve to these exact assets; no
`1.0.0` archive, manifest or image exists.

### Registry-known tags

Recorded inventory only: GHCR tags `1.0.40`, `1.0`, `latest`,
`3.0.0-alpha.1`; Docker Hub moving aliases `latest`, `1.0`, `1.0.40`, `edge`,
`nightly`. The verified preview is GHCR-only at
`sha256:5c909828…`, revision `5bbc06fe…`. No `1.0.0` or
`2.0.0-preview.1` registry tag is recorded or claimed.

### Retained manifests and the CT dependency

`packaging/proxmox-controller-ct/manifest.json` sets `controller.source` to
`docs/version-index.json` and pins `version: 1.0.40`, `commit: f88748be…`,
`image: atharvnaphade/carbonpanel@sha256:ead260ef…` and the matching GHCR digest.
`scripts/proxmox_controller_ct.py:verify_manifest_against_repo()` fails closed
unless the CT manifest version and commit equal the generated version index and
its digest is present in both image references. A display-only edit that changes
the index without a replacement release would therefore break the CT consumer.
The CT lane stays at `1.0.40` until a qualified replacement artifact exists.

## Blockers

1. **No replacement assets.** There is no `1.0.0` archive, manifest, GitHub
   release or image, and no new preview artifact. The display-only mapping cannot
   be presented as a released replacement.
2. **No attested `1.0.40` changelog body.** `docs/changelog-source.json` only
   attests `carbonpanel-v2.0.1`, so a truthful `1.0.0` changelog section cannot be
   generated yet.
3. **Public timeline labels.** At the audited revision, the changelogs and
   homepage included removed labels (`1.0.38`, `3.0.0-beta.3`, `3.0.0-beta.4`
   and/or `2.0.15`), including `v3.0.0-beta.4` as the homepage `softwareVersion`.
   Recheck `CHANGELOG.md`, `website/src/content/docs/changelog.md`,
   `web/src/lib/changelog.md` and `website/src/pages/index.astro` on the target revision.
4. **Rollback and consumer pins.** The version contract, version index, release
   tooling, upgrade rehearsal and CT manifest pin `1.0.40`. They cannot be moved
   independently.
5. **The inherited `v1.0.0` tag exists.** It must not be reused as the new display
   identity. A future implementation needs an explicit display-layer mapping, not
   a tag alias.
6. **No live registry or release verification in this worker.** The digest and
   asset facts are the recorded inventory; a qualified rollout must re-read both
   registries and the release by digest/ID.

## Artifact replacement preflight

Run all of these before changing any public display, route or consumer:

1. Pin a replacement source commit that is an ancestor of `main` and has a
   successful exact-commit main CI run.
2. Build the complete native archive set (Linux amd64/arm64, macOS Intel/Apple
   Silicon, Windows amd64) and both Linux architectures from that exact commit
   with the final version string.
3. Produce and verify `checksums.txt`, `openapi.yaml` and `release-manifest.json`;
   the manifest version, source commit, revision and image digest must match the
   candidate.
4. Publish one immutable multi-architecture index to both Docker Hub and GHCR
   with the same digest and revision labels, then read both indexes back by
   digest.
5. Verify the private release draft has exactly the expected eight assets with
   matching SHA-256 digests before it becomes public.
6. Update the version contract, generated version index, changelog source and CT
   manifest together on one reviewed commit; run the version-surface checks.
7. Capture the private/local rollback manifest from the pre-change identity.
8. Verify the public Stable docs marker, selector, changelog, both registries and
   the CT manifest agree on the same commit and digest.

## Rollout order

1. Freeze the pre-change identity (stable tag, commit, digest, index, CT
   manifest, public timeline files) and write the private/local rollback manifest.
2. Publish the immutable replacement image to both registries; verify both
   indexes by digest.
3. Create and verify the private release draft with the complete asset set.
4. Land the coordinated source change (contract, index, changelog source, CT) on
   one reviewed commit.
5. Build and validate the candidate docs artifact, including the proposal marker
   and the no-redirect/no-alias checks.
6. Expose the release and move the documented display identity only after the
   preflight passes.
7. Verify both registry aliases, the public docs marker, the changelog, the CT
   manifest and the downloadable assets agree.
8. Retain the private rollback manifest and prior receipt. Never delete or
   overwrite an old tag, release, asset or image.

Until step 6 completes, the proposal stays on the Nightly side and the Stable
identity remains `1.0.40`.

## Rollback (private/local only)

Write the rollback manifest somewhere untracked, for example:

```sh
python scripts/historical_version_proposal.py rollback-manifest \
  --out .carbonpanel-local/historical-version-replacement.rollback.json
```

The command refuses a tracked destination and records the exact stable identity,
the SHA-256 hashes of the contract, version index, CT manifest and all four
public timeline files (including `web/src/lib/changelog.md`), the
tag peels and the restore order. It performs no ref, asset, registry or site
action. Do not commit the manifest.

## Publication gate

`validate` and `audit` fail closed on proposal drift, but an audit exit `0` is
**not** a publication decision. `preflight` is the go/no-go gate: it exits `1`
until the replacement artifacts are recorded and the external release/registry
verification succeeds. This worker never publishes.

## Safety invariants checked by the proposal tool

- exactly six public timeline entries with the approved displays;
- `1.0.0` maps to `v1.0.40` and keeps the unchanged artifact identity;
- `2.0.0-preview.1` maps to `v3.0.0-alpha.1` and keeps the verified preview
  identity;
- `2.0.0` uses the existing `carbonpanel-v2.0.0` source-only tag;
- `2.0.1`, `2.1.0` and `2.2.0` remain unchanged, with `2.2.0` still untagged;
- exactly four unique removed displays and tags stay in the provenance catalog
  with attribution, and each recorded object, peel, ancestry and source
  classification/provenance still matches live Git and catalog data;
- the canonical `v1.0.38` identity `fed0ca10…` is an ancestor of the audit base
  and is always compared with the provenance catalog; if the live ref instead
  matches the recorded worker-local anomaly (`68ce7f95…` / `ea2f9731…`), that
  anomaly must match exactly, and any undocumented divergence fails closed;
- the inherited `v1.0.0` tag exists at object `c92a9d68…` / commit `33b5bb5d…`
  and is never treated as an alias;
- ancestry is measured against the recorded `origin/main` base, not `HEAD`;
- no `v1.0.0` alias, `carbonpanel-v1.0.0` product tag, preview tag or version
  route is created or referenced;
- no replacement artifact set may be claimed while `artifact_replacement.status`
  is `absent`;
- the CT manifest still agrees with the generated version index, including its
  digest;
- `audit` exit `0` only means internally consistent; `preflight` remains the
  no-go publication gate.
