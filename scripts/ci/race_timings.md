# Opt-in race splits

The baseline PR matrix runs `packages`, `services-1` and `services-2`. Main
uses `full`. None of these commands reads the snapshot. Run experiments from
the repository root on identical revisions and Go build environments.

## Packages experiment

Compare the original `packages` lane with two or three `packages-N` lanes.
Use a fresh report path per invocation. For example, on the first runner of
three, with up to two child commands at a time:

```sh
python scripts/ci/race_ci.py packages-1 --count 3 --parallel 2 --timings /tmp/packages-1.json
```

Use `--count 2` or `--count 3` and run each one-based index once. Use
`--parallel 1` for serial execution or `--parallel 2` for bounded concurrency,
keeping both settings consistent across a trial. In both cases run the same
`services-1` and `services-2` commands separately. The limit is on commands
within a runner, not Go's internal parallelism. Both split binaries must build
and pass inventory checks before the scheduler, rpc and whole-package commands
run. A failed child fails the lane after its siblings finish.

Only exact scheduler, rpc and services paths are removed from `go list -race`.
Remaining packages, including new descendants, are assigned longest first to
the lightest lane, breaking ties by full path and lane number. `PACKAGE_MS` in
`race_ci.py` contains medians of `packages[path].seconds` in milliseconds for
these 12 packages from the same three OSS-590 attempts as the snapshot below.
Missing paths use the median of the matched weights, or equal weights if none
match. Package walls are not sums of individual tests.

The report retains `lane`, `revision` (`GITHUB_SHA` or `"unknown"`), `status`,
`lane_seconds` and `packages[path]` with `status`, `seconds` and `tests[name]`.
For `packages-N` it adds integer `count` and `parallel`, `compiled_inventory`
(including benchmarks) and `selected` maps keyed by full import path, and
`commands.scheduler`, `commands.rpc` and `commands.whole`. Each command records
its `packages`, `status`, execution `wall_seconds` and `peak_rss_kib`, plus
`compile_seconds` and `compile_peak_rss_kib` for a standalone build. Aggregate
`compile_seconds` and unmeasured values are `"unknown"`. On Linux with GNU
`/usr/bin/time`, RSS is its `%M` per invocation, **not** combined runner memory.
Do not sum overlapping times or peaks. Discovery and listing contribute to
`lane_seconds`; collect queue, setup and cache observations separately.

Compare passing reports with the unpartitioned packages report at the same
revision: require identical inventories across indices, each runnable split
name once, each whole path once and the same top-level `(path, name)` set with
terminal passes or skips. Services retain their original report shape. Treat
coverage differences, failures or inconclusive paired timings as no-go.

## Individual splits

```sh
set -e
python scripts/ci/race_ci.py split-packages scheduler rpc services
for package in scheduler rpc services; do
  python scripts/ci/race_ci.py split "$package" 1 2
  python scripts/ci/race_ci.py split "$package" 2 2
done
```

`split-packages` takes the **complete list of packages delegated elsewhere**.
It keeps descendants such as `services/sub`. For a packages-only pilot, use
the same remainder, split scheduler and rpc, and run `services-1` and
`services-2` instead of the weighted services pair. If only scheduler is
delegated, `split-packages scheduler` runs rpc and services whole. Run each
one-based index exactly once with the same count for that package; independent
processes cannot verify each other's configuration. Use isolated runners for
concurrent lanes. Subsets change process lifetime and can hide order or
shared-state failures. Retain the unsharded qualification run. Revert to the
original lanes and runner together on coverage, reliability or timing regression.

## Snapshot and refresh

`race_timings.json` contains median top-level seconds from the three successful
attempts of [OSS-590 run 53149802894](https://github.com/carbon-mine/carbonpanel/actions/runs/53149802894)
on `ubuntu-latest`, PR head `e8c5283fa`, tested merge
`20a7da98f504ebdcf5977c585eaf7b2272a46be4`. The nine race jobs had Go cache
hits. There are 95 rpc, 292 scheduler and 938 services entries, including
measured zeros. These are scheduling hints, not wall-time or speedup estimates.
The compiled inventory, not the snapshot, determines membership.

OSS-590 recorded `github.com/athNdev/carbon-panel` import paths. After the
[Go module migration](../../docs/development/go-module-migration.md), the
planner keys use `carbonmine.dev/panel`. Only the module prefix changed for
all 12 `PACKAGE_MS` entries and the three snapshot packages. The exact
`/internal/...` suffixes, test names and durations are unchanged. These are
historical measurements, not timings of the new module. Keep original reports
intact; use the same prefix mapping when comparing whole-package medians.

To reproduce, extract the three `race-<lane>-<attempt>` artifacts for each
attempt under `attempt1/`, `attempt2/`, `attempt3/` outside the checkout. For a
refresh, collect three passes at one revision with `GITHUB_SHA` set and append
`--timings <fresh-path>.json` to each **original** PR lane command, using the
same attempt directories. Record the revision, runner, cache conditions and
run links. Check the two service selections partition the same compiled
inventory each time. From the repository root, run:

```sh
python - /path/to/attempts <<'PY'
import json, sys
from pathlib import Path
from statistics import median

oss590 = "20a7da98f504ebdcf5977c585eaf7b2272a46be4"
current = "carbonmine.dev/panel"
runs = []
revisions = set()
for i in (1, 2, 3):
    samples = {}
    lanes = []
    for path in sorted((Path(sys.argv[1]) / f"attempt{i}").rglob("*.json")):
        report = json.loads(path.read_text())
        assert report["status"] == "pass"
        revisions.add(report["revision"])
        lanes.append(report["lane"])
        source = "github.com/athNdev/carbon-panel" if report["revision"] == oss590 else current
        for path, result in report["packages"].items():
            assert path.startswith(source + "/internal/")
            suffix = path.removeprefix(source)
            if suffix not in ("/internal/rpc", "/internal/scheduler", "/internal/rpc/services"):
                continue
            package = current + suffix
            for name, test in result["tests"].items():
                assert "/" not in name and (package, name) not in samples
                assert test["status"] in ("pass", "skip") and test["seconds"] >= 0
                samples[package, name] = test["seconds"]
    assert sorted(lanes) == ["packages", "services-1", "services-2"]
    runs.append(samples)
assert len(revisions) == 1 and "unknown" not in revisions
assert runs[0].keys() == runs[1].keys() == runs[2].keys()
weights = {}
for key in runs[0]:
    package, name = key
    weights.setdefault(package, {})[name] = median(run[key] for run in runs)
assert len(weights) == 3
print(json.dumps(weights, indent=2))
PY
```

Review the output against the compiled names and previous snapshot before
replacing `scripts/ci/race_timings.json` and updating the provenance. Never add
package walls, compile times, subtests, raw logs or missing elapsed values.
