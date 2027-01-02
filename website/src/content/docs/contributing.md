---
title: Contributing
description: Build, test and submit changes to Carbon Panel.
---
<!--
SPDX-License-Identifier: MIT AND MPL-2.0
This file includes DiscoPanel material under the MIT License,
Copyright (c) 2025 Nicholas W. Heyer. The MIT license text is in LICENSE
and still applies to that inherited material.
Maintainer changes are licensed under the Mozilla Public License, v. 2.0.
If a copy of the MPL was not distributed with this file, You can obtain
one at https://mozilla.org/MPL/2.0/.
-->


Carbon Panel is an open-source project. Contributions, bug reports and
documentation fixes are welcome.

## Prerequisites

- Go 1.26 for the backend.
- Node.js and Bun 1.4.2 for the console.
- Docker for anything that starts a server container or exercises the daemon.
- Buf 1.50.0 for protobuf changes.

## Repository layout

| Path | Contents |
| --- | --- |
| `cmd/`, `internal/` | Go backend: RPC services, Docker runtime, storage, scheduler, proxy. |
| `proto/` | Protobuf definitions for the Go and TypeScript bindings. |
| `gen/go/` | Generated Go messages and Connect clients. |
| `web/` | SvelteKit console (Svelte 5, Bun, Carbon design tokens) and Go embed package. |
| `website/`, `docs/` | Website and documentation sources. |
| `knowledge/` | Agent-facing context base. |
| `scripts/` | Build, review and verification tooling. |

For existing Go integrations, read the
[Go module migration notice](https://github.com/carbon-mine/carbonpanel/blob/main/docs/development/go-module-migration.md)
before changing imports. The TypeScript bindings stay in `web/src/lib/proto/`.

## Build and verify

Run the narrowest check while iterating. Before opening a pull request, run
`make verify` from the repository root, in Bash (Git Bash on Windows). It runs
the Go and console static checks and tests, and the protobuf and `knowledge/`
lint. `make verify-fast` leaves out the tests.
[CONTRIBUTING.md](https://github.com/carbon-mine/carbonpanel/blob/main/CONTRIBUTING.md#checks-to-run)
says what to fetch first, including in a fork clone, and lists by area what else
to run.

Build the embedded console before producing a binary:

```bash
(cd web && bun install --frozen-lockfile)
bash scripts/web-build.sh
go build -o carbon-panel ./cmd/carbon-panel
```

After changing protobuf definitions, run `make proto` to regenerate the code. It
needs Docker and the console dependencies installed above. After changing
`knowledge/`, run `make knowledge-index` to regenerate its indexes.

## Development loop

`make dev` (or `bun run dev`, `scripts/dev.sh`, `scripts/dev.ps1`) starts the
backend and the console together. The frontend runs at
<http://localhost:5174> and proxies API and RPC requests to the backend at
<http://localhost:8080>. `make clean`, the production web build, and Compose
up/down keep `./data` (worlds and the controller database). Resetting a
disposable review stack is the separately named
`scripts/review/devstack.sh clean`. Snapshot the controller database before an
upgrade with `make snapshot-panel-db`.

The default development profile binds controller, proxy and Vite listeners to
loopback. Use `bun run dev --lan` only for intentional LAN exposure. Ctrl+C
stops the owning session's process trees; child startup/exit failure stops its
peer and returns failure. `make kill-dev` no longer kills tools by process name
across unrelated checkouts. Test the launcher with `bun test scripts/dev.test.ts`.

## What a change needs

- A regression test at the closest practical seam for any fixed bug.
- Authentication and authorization fail closed. A new RPC without a permission
  mapping is incomplete.
- No secrets, credentials, generated state, customer data, server worlds or
  workstation paths in tracked source.
- Container privileges stay at what the server image needs, including operator
  overrides.
- Configuration instead of machine-specific paths or addresses.
- Compose, Docker and release documentation updated when their behavior changes.

## Documentation

- Stable architectural decisions go in `docs/adr/`; user-facing operations go in
  `docs/`.
- Agent-facing context lives in `knowledge/`. Update the governing concept in the
  same commit as a behavior change, then run `make knowledge-lint`.
- The site takes most pages under `website/src/content/docs/` from an
  application commit and the presentation from the current branch. `/docs/`
  follows the Stable release and `/docs/nightly/` the Nightly build, so an edit
  usually appears on each when that channel next moves to a commit that includes
  it.

Validate changes to the website or this docs site with the commands below. The
[publishing guide](https://github.com/carbon-mine/carbonpanel/blob/main/docs/deployment/website-publishing.md#build-and-verify)
lists the tools they need.

```bash
python3 -m unittest scripts.website.test_website scripts.test_version_contract scripts.website.test_maintained_guides scripts.website.test_landing_page scripts.website.test_design_system_page
python3 scripts/version_bump.py prepare --check
python3 scripts/build_website.py
python3 scripts/check_website.py
```

By default the build uses the commits recorded in `docs/website-source.json`, so
it does not render most page edits. CI runs a few more checks, listed in
[docs.yml](https://github.com/carbon-mine/carbonpanel/blob/main/.github/workflows/docs.yml).

Use `make dev-docs` to build and serve the pinned site at
<http://127.0.0.1:4321/docs/>. Check that links land on the intended headings.
To verify unpublished page edits, use a disposable local pin to the commit
containing them. Do not commit the preview pin. Write links to other pages
without `/docs/`, as in `/api/`: publishing adds the version prefix.

## Pull requests

- Keep commits focused and use an imperative subject line.
- Fill in the template. Say what changed for users and how you verified it.
- Let CI finish. **Merge Queue Gate** is the only required status check on
  `main`. It covers the backend, console, protobuf, landing page and knowledge
  jobs, among others.
- Changes to the website, this docs site and some console files also start
  **Website Checks**. It is not part of the gate, so check its result yourself.

[CONTRIBUTING.md](https://github.com/carbon-mine/carbonpanel/blob/main/CONTRIBUTING.md)
covers pull request size, review and the merge queue.

## License

Carbon Panel is licensed under the Mozilla Public License 2.0. Parts inherited
from the DiscoPanel project remain under the MIT License; see `LICENSE` and
`LICENSING.md`. New source files carry an SPDX header.
