# Opt-in race splits

The PR matrix still runs `packages`, `services-1` and `services-2`. Main uses
`full`. None of these commands reads the snapshot. For an experiment, run from
the repository root on identical revisions and Go build environments:

```sh
set -e
python scripts/race_ci.py split-packages scheduler rpc services
for package in scheduler rpc services; do
  python scripts/race_ci.py split "$package" 1 2
  python scripts/race_ci.py split "$package" 2 2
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
        for package, result in report["packages"].items():
            if not package.endswith(("/internal/rpc", "/internal/scheduler", "/internal/rpc/services")):
                continue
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
replacing `scripts/race_timings.json` and updating the provenance. Never add
package walls, compile times, subtests, raw logs or missing elapsed values.
