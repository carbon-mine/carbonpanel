---
type: Decision
title: "Website and documentation publication — Decision"
description: "One Astro build combines current presentation with version-scoped product snapshots in a single Pages artifact."
status: stable
owners: [oss-runtime]
sources:
  - title: Parent concept
    resource: website-docs.md
---
# Decision

- `website/` builds marketing pages and Starlight in one Astro invocation.
  Stage each pin under its own route prefix using its content and public assets.
  Keep original backport paths, including `oidc/` or `deploy/examples/oidc/`.
- Validation does not publish. Manual site-only deployment requires `workflow_dispatch`
  with `deploy=true` on trusted `refs/heads/main` and exact-commit main CI.
  Build and indexing stay read-only; only deploy gets `pages: write` and `id-token: write`.
  After a successful Pages deployment, the workflow may submit mapped URLs to IndexNow
  (ten-minute cooldown). The diff starts at the previous successful deployment SHA,
  not necessarily the source of rollback content. See [release operations](../workflows/release.md).
- Website CI pins the same Bun version as the frontend CI so frozen installs
  can read the application's checked-in lockfile format.
- The source-build guide installs frontend dependencies with the frozen lockfile
  before generation, which requires the pinned local formatter. It names the
  explicit container builder image overrides and version-policy record.
- The homepage's interactive examples compile from shared Svelte feature
  components with browser-local fixtures; the combined build includes their
  prerendered HTML and hashed assets. See [Homepage UI fragments](homepage-fragments.md).
- Start from the same pinned commit for product prose, imported examples and
  API schema. Apply reviewed backports and declared maintained guides without
  changing product pins, aliases or schema (ADR 0050).
- Maintained operational guides publish automatically on trusted main CI; see
  [maintained guide publication](maintained-guide-publication.md) and the
  [website publishing runbook](../../docs/deployment/website-publishing.md).
- `docs/website-source.json` is the single build contract; channel and
  availability are derived from the classified catalog
  `docs/release-history.json`, never from a `v` prefix. The generated
  `docs/version-index.json` is shared by the banner, version switcher, direct
  URL validation and Pages metadata. Every entry is validated against the
  catalog peel and the real Git tag; a disagreement fails closed before packaging.
  See ADR 0045. One byte-identical index serves both URLs; mirror loss fails closed.
- Stable defaults to `/docs/`, mirrored at `/docs/versions/<version>/`.
  Nightly lives at `/docs/nightly/`. Historical tags in the catalog do not
  by themselves create public routes. The switcher carries the current page
  when the target channel has it, otherwise it lands on that channel's home.
- `scripts/version_bump.py prepare`/`bump` is the one atomic workflow; it
  derives or validates every surface on the same commit, checks rendered and
  packaged output, and never tags, publishes or marks a candidate published.
- The proto's `2.x` is the independent Connect-OpenAPI schema family, not a
  product version. Bundled and website OpenAPI copies stamp `info.version`
  with the exact normalized product version (matching CLI/UI/release manifest)
  and are verified fail-closed; the `carbonpanel.v1` protocol stays unchanged.
- The shared design system is published with the homepage from the current
  branch, including its canonical tokens. It shares site branding, local fonts
  and navigation with the website and docs, while keeping its component
  specimens and theme preview independent. It is not pinned application content.
- The website theme and docs navigation can evolve independently of the source
  pin. Display the pin on every documentation page.
- Homepage closing-banner columns divide the capped content frame. Do not
