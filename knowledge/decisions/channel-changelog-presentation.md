---
type: Decision
title: Channel changelog is generated presentation, not pinned prose
description: The public changelog is rendered from the one version contract plus hash-attested GitHub release notes, with a separate channel-presentation fingerprint for docs-only publication.
status: stable
owners: [oss-runtime]
code_refs:
  - scripts/changelog_page.py
  - scripts/website/changelog_page.py
  - scripts/build_website.py
  - scripts/website/build_website.py
  - scripts/docs_publication_gate.py
  - scripts/releases/docs_publication_gate.py
  - scripts/website/test_website.py
  - scripts/changelog_browser_check.py
  - scripts/website/changelog_browser_check.py
  - scripts/manual-review/e2e/changelog-switcher-dom.mjs
  - .github/workflows/docs.yml
  - docs/changelog-source.json
  - docs/release-notes/carbonpanel-v2.0.1.md
  - website/src/components/VersionBanner.astro
  - .github/workflows/docs-only-publish.yml
sources:
  - title: Website and documentation publication
    resource: ../../docs/deployment/website-publishing.md
  - title: Maintained operational guides (ADR 0050)
    resource: ../../docs/adr/0050-maintained-operational-guides.md
---

# Decision

- The pinned `changelog.md` was development-preview prose (second H1, stale
  1.0.40 note, inherited tag names that are not Carbon Panel releases). It is
  removed from each built snapshot and replaced by a generated `changelog.mdx`
  with exactly one H1 from frontmatter. Canonical and immutable archive routes
  receive the same channel-correct presentation.
- Identity, tag, revision, digest, channels and counterpart routes come only
  from the generated version contract. Every validated Stable tag gets its exact
  canonical GitHub release-notes link; a local body is included only when the
  source declaration attests its SHA-256, and upgrade guidance is linked only
  where that tag has a validated anchor. A future or tracked 1.0.40 Stable with
  no local body never aborts the website build.
- Nightly shows its exact qualified revision, digest and promotion state, a
  comparison to the verified Stable, and the Stable baseline notes without
  claiming a GitHub release or retired/colliding tag history.
- Changelog source, release notes, generator and `VersionBanner.astro` form a
  SEPARATE channel-presentation fingerprint. It is stamped into the built
  `presentation.json` and compared by the docs-only publication gate, so a
  switcher-only fix reconciles Pages. It is never folded into the maintained
  operational guide declaration or receipt (ADR 0050).
- Text inputs are normalized to LF before hashing so a checkout's line endings
  cannot change the fingerprint; the tab label shows the tag verbatim with no
  CSS truncation. Notes come from the raw GitHub API as strict UTF-8.

# Read next

- [Channel presentation integrity](channel-presentation-integrity.md)
- [Website and documentation publication](website-docs.md)
- [Maintained guide publication](maintained-guide-publication.md)
