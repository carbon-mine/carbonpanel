---
type: Decision
title: "Homepage UI fragments — Decision (part 2)"
description: "Prerendered declarative shadow roots contain the actual component HTML and"
status: stable
owners: [oss-runtime]
sources:
  - title: Parent concept
    resource: homepage-fragments.md
---
Prerendered declarative shadow roots contain the actual component HTML and
scoped application styles. Controls are disabled until hydration, while
installation and documentation links work independently. The console's
`web/homepage-fragments/` build imports shared Svelte components and stages
static assets in `.website-build/landing/` and markup plus asset URLs in
`.website-build/fragment-render/fragments.json`. Astro renders the homepage;
serve `.website-build/site/`, not the staging directory.

The build scopes canonical token root selectors to `:host` in a content-hashed
stylesheet. This supplies the same font, control-size and motion roles inside
shadow roots without changing the shared source. Do not assume a `:root`
declaration inside a shadow stylesheet reaches its host.

The homepage's own `styles.css` and `script.js` references use the same
build-time SHA-256 keying: identical bytes keep the same query and a change
rewrites only that asset's reference. In `website/src/pages/index.astro`,
use one `fragments.assets` binding per asset. Missing bindings, duplicate
paths and manual query strings fail the fragment build.
