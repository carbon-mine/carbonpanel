# Opt-in Bun test split

Keep `bun run test` for ordinary checks. To compare one unsharded control with
two weighted jobs, run these commands with CI's Bun 1.4.2 on the same revision.
Use a fresh output path per job and copy the three reports together to verify.

```sh
out=$(mktemp -d)
cd web
bun install --frozen-lockfile
bun ../scripts/ci/bun-shards.mjs control "$out/control.json"
bun ../scripts/ci/bun-shards.mjs 1 "$out/one.json"
bun ../scripts/ci/bun-shards.mjs 2 "$out/two.json"
bun ../scripts/ci/bun-shards.mjs verify "$out/control.json" "$out/one.json" "$out/two.json"
```

All three run `bun test --conditions=browser --isolate` from `web/`. Bun
performs its own discovery, including `homepage-fragments/` and the skipped
Chromium scenarios in `e2e/oss-245-diagnostics-reconnect.spec.ts`. Do not set
`OSS245_LIVE_BROWSER=1`. No browser journeys run in these jobs. Each split
adds native `--shard=N/2` and the same [timing snapshot](bun-timings.json).
The snapshot weights discovery; it is not an allowlist. New tests do not need
entries and deleted files do not run.

The seed is one local Linux x64 (WSL) control on `4580ec7a0`, with Bun
1.4.2 (`744846f84`) and frozen dependencies. It measured 227 files, 1,735
passes and six explicit skips. These milliseconds are scheduling inputs,
not hosted-runner performance evidence or an expansion recommendation.

Bun's `--update-timings` writes the executed file set to a fresh temporary
file. Its size must match Bun's run summary and, on split jobs, selection
count. A successful report records `revision` (`GITHUB_SHA` or `local`),
`bun`, `lane`, `discovered`, `pass`, `skip` and a sorted `files` array of
`{path, ms}`. `verify` checks matching revisions and discovery counts, exact
file coverage including multiplicity, and total passes and skips. Check local
revisions separately if `GITHUB_SHA` is unset. Reject a failed job even if an
old report exists. Compare setup, queue, compute and gate elapsed time outside
these reports; the sum of file durations is not job time.

Refresh the snapshot from one successful unsharded profile, not from a shard.
From the repository root, with the control report above:

```sh
bun -e '
  const r = await Bun.file(process.argv[1]).json();
  if (r.lane !== "control") throw Error("expected control");
  const files = Object.fromEntries(r.files.map(f => [f.path, f.ms]));
  await Bun.write("scripts/ci/bun-timings.json", JSON.stringify({version: 1, files}, null, 2) + "\n");
' "$out/control.json"
bun test scripts/ci/bun-shards.test.mjs
```
