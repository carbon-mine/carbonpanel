---
type: Workflow
title: "Verification — Landing page + Proto + Knowledge + Local note"
description: "python3 -m unittest scripts.website.test_landing_page"
status: stable
owners: [oss-runtime]
sources:
  - title: Parent concept
    resource: verification.md
---
# Landing page

```sh
python3 -m unittest scripts.website.test_landing_page
python3 scripts/check_brand_assets.py
```

These check the homepage and distributed brand assets. For the combined Astro
site, follow [Build and verify](../../docs/deployment/website-publishing.md#build-and-verify).

# Proto

```sh
make proto-lint
```

With native Buf and the console dependencies installed, run
`bun scripts/proto-generate.mjs --check` for the tracked Go and TypeScript
outputs. For a [binding migration](../decisions/go-module-boundary.md), also
regenerate twice, comparing `web/static/schemav1.yaml` and
`website/public/schemav1.yaml` separately. Run `make proto-breaking` against a
verified local `main`.

# Knowledge

```sh
go run ./cmd/knowledge-lint -root . -fix
go run ./cmd/knowledge-lint -root .
node scripts/mcp/mcp-smoke.mjs
```

The linter runs the fixed queries in `knowledge/queries.yaml`. The MCP smoke
needs Node 24+ and network access on the first run.

`make verify` and `make verify-fast` run `buf lint` and the knowledge lint
without `-fix`, among other checks: see [Verification](verification.md).

# Local note

The lint script passes `--end-of-line auto` to Prettier so existing LF and CRLF
checkouts use the same entrypoint. It checks formatting without rewriting source
or changing the repository's tracked line-ending policy.
