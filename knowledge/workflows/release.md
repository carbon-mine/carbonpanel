---
type: Workflow
title: Release
description: The checks and artifacts required before a tagged Carbon Panel release.
status: stable
owners: [oss-runtime]
code_refs: [.github/workflows, Makefile, CHANGELOG.md, scripts/releases/README.md, scripts/release.py, scripts/releases/release.py, scripts/releases/registry_mirror.py, scripts/releases/test_registry_mirror.py, scripts/go_mod_download.py, scripts/ci/go_mod_download.py, scripts/ci/test_go_mod_download.py, scripts/releases/upgrade_rehearsal_ci.py, .github/workflows/upgrade-rehearsal.yml, internal/buildinfo, deploy/release/Dockerfile.release, deploy/panel/Dockerfile.carbon-panel, deploy/panel/build.sh, deploy/panel/docker-cd.sh, deploy/geyser/Dockerfile.geyser, deploy/status/Dockerfile.status, scripts/ci/module_build_scope.py]
sources:
  - title: Continuous integration
    resource: ../../.github/workflows/ci.yml
  - title: Release operations and versioning
    resource: ../../docs/releases/README.md
  - title: Release artifact decision
    resource: ../../docs/adr/0010-versioned-release-artifacts.md
  - title: Publication boundary and version domains
    resource: ../../docs/adr/0033-release-tag-and-publication-policy.md
  - title: Retrospective tag classification and product tag migration
    resource: ../../docs/releases/release-history.md
  - title: Disposable real-binary upgrade rehearsal decision
    resource: ../../docs/adr/0044-disposable-upgrade-rehearsal-ci.md
  - title: Verified runtime artifact installation
    resource: ../../docs/node-runtime/verified-artifacts-install.md
---

Before creating a tag, select the release guide and history together from the
target commit. Reject mixed layouts. Only the exact [navigation page](../../docs/releases.md)
may accompany the current pair at the former guide path; never publish it as
the guide. Preserve that page for links in older release bundles.

Panel publication writes the Carbon Mine GHCR package and the legacy Docker Hub
repository. The mirror copies approved Docker Hub manifests to the organization
repository by digest. It preserves existing version tags, checks public release
manifests for new versions, and verifies aliases against the public version index.
See [Mirroring published images](../../docs/releases/README.md#mirroring-published-images).
Release site qualification keeps exact commit pins valid through the approved
GitHub repository transfer redirect.
Nightly digest staging and new published Nightly docs use the organization
GHCR package. Site-only builds retain the recorded package and image digest.
Both Docker Hub overview pages follow the same verified Stable release.
Nightly verifies the first-party Proxmox installer link in the staged, final,
and served docs using the repository that owns the publication workflow.

# Parts

- [Release — Steps](release-steps.md) — Update CHANGELOG.md and any user-facing docs affected by the change.
- [Release — Rules](release-rules.md) — Publication is an explicit opt-in enforced by publication_allowed() in
- [Release — Rules (part 2)](release-rules-2.md) — the exact mod-vMAJOR.MINOR.PATCH ref; build uses git show-ref --verify,
- [Release — Rules (part 3)](release-rules-3.md) — the existing edge image is not a fresh nightly.
- [Release — Rules (part 4)](release-rules-4.md) — or reclassified as a successful check.
- [Release — Read next](release-read-next.md) — Detailed guidance on read next.

Make and the module workflow name only Geyser and Status, never other
products or fixtures. Historical builds use their own checkout's recipes.
Stamp Panel and storage using that revision's `internal/buildinfo` import path.
Check version, commit and date in both binaries. Verify [Go module availability](../decisions/go-module-boundary.md)
separately from product tags.
PR checks compare the verified base parent to the build's merge tree. Shared
controls or ambiguity rehearse both modules. Both launcher OS checks run unless
the verified diff touches only Geyser or Status source, recipes or their ignore
files. Triggered main pushes and publication retain full verification.
