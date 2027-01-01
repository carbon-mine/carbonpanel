# SPDX-License-Identifier: MPL-2.0
"""Run the existing race suite unsharded on main or as three PR lanes.

Use --timings PATH for a single observation outside the checkout. Package and
test seconds are Go's elapsed values, not additive costs. Only standalone
builds have an isolated compile time. See scripts/race_timings.md for the
opt-in split commands and timing snapshot.
"""

import argparse
from decimal import Decimal
import json
import os
from pathlib import Path
import re
from statistics import median
import subprocess
import tempfile
import time


SERVICE = "./internal/rpc/services"
SPLIT_PACKAGES = {"scheduler": "./internal/scheduler", "rpc": "./internal/rpc", "services": SERVICE}
SNAPSHOT = Path(__file__).with_name("race_timings.json")
PACKAGE_PATTERNS = (
    "./internal/rpc/...", "./internal/auth/", "./internal/reconciler/",
    "./internal/scheduler/", "./internal/docker/", "./internal/activity/",
    "./internal/metrics/", "./internal/proxy/", "./internal/db/", "./internal/ws/",
    "./internal/s3/", "./internal/snapshot/", "./internal/module/",
)
TEST_FLAGS = ("-race", "-timeout", "35m", "-count=1")


def runnable_tests(inventory):
    """List top-level tests, fuzz seeds and examples."""
    names = inventory.splitlines()
    if len(names) != len(set(names)) or any(
        not re.fullmatch(r"(?:Test|Fuzz|Example|Benchmark)\w*", name) for name in names
    ):
        raise ValueError("Unexpected test binary inventory")
    return sorted(name for name in names if not name.startswith("Benchmark"))


def service_shards(inventory):
    runnable = runnable_tests(inventory)
    if len(runnable) < 2:
        raise ValueError("Too few runnable tests for two service shards")
    return runnable[::2], runnable[1::2]


def weighted_shards(inventory, weights, count):
    """Assign longest tests first; the lightest lane's first index wins ties."""
    names = runnable_tests(inventory)
    if not 2 <= count <= len(names):
        raise ValueError("Need at least two shards and one runnable test per shard")
    if not isinstance(weights, dict):
        raise ValueError("Expected a map of test seconds")
    known = [weights[name] for name in names if name in weights]
    if any(type(value) not in (int, float, Decimal) or not 0 <= value < float("inf") for value in known):
        raise ValueError("Expected finite non-negative test seconds")
    fallback = median(known) if known else 1
    lanes = [[] for _ in range(count)]
    loads = [0] * count
    ordered = sorted(names, key=lambda name: (-weights.get(name, fallback), name))
    for i, name in enumerate(ordered):
        # Seed each lane even when all observed timings round to zero.
        lane = i if i < count else loads.index(min(loads))
        lanes[lane].append(name)
        loads[lane] += weights.get(name, fallback)
    if not all(lanes) or sorted(name for lane in lanes for name in lane) != names:
        raise ValueError("Inconsistent race test partition")
    return lanes


def list_packages(*patterns):
    packages = subprocess.check_output(["go", "list", "-race", *patterns], text=True).splitlines()
    if not packages or len(packages) != len(set(packages)) or any(
        not re.fullmatch(r"\S+", package) for package in packages
    ):
        raise ValueError("Unexpected race package list")
    return packages


def delegated_packages(packages, delegated):
    if not delegated or len(set(delegated)) != len(delegated):
        raise ValueError("Expected distinct delegated packages")
    separate = list_packages(*(SPLIT_PACKAGES[name] for name in delegated))
    if len(separate) != len(delegated) or not set(separate) <= set(packages):
        raise ValueError("Delegated packages must match the race package list")
    return separate


def pending():
    return {"status": "unknown", "seconds": "unknown"}


def record_event(packages, event):
    """Keep only terminal timings; never put Go output or nested tests in the report."""
    action = event.get("Action")
    name = event.get("Test", "")
    if action not in ("run", "pass", "fail", "skip") or "/" in name:
        return
    package = packages[event["Package"]]
    result = package["tests"].setdefault(name, pending()) if name else package
    if action != "run":
        if name and result["status"] != "unknown":
            raise ValueError(f"Duplicate terminal event for {event['Package']}.{name}")
        result.update(status=action, seconds=event.get("Elapsed", "unknown"))


def observe(command, report, packages, *, cwd=None, selected=()):
    results = report["packages"] = {
        package: {**pending(), "tests": {name: pending() for name in selected}}
        for package in packages
    }
    # JSON mode implies verbose output. Replay diagnostics on failure, like
    # ordinary go test, without retaining raw logs in the timing artifact.
    with tempfile.TemporaryFile(mode="w+", encoding="utf-8") as diagnostics, \
         subprocess.Popen(command, cwd=cwd, stdout=subprocess.PIPE) as process:
        for line in process.stdout:
            event = json.loads(line)
            if event.get("Action") in ("output", "build-output"):
                diagnostics.write(event.get("Output", ""))
            record_event(results, event)
        if process.wait():
            diagnostics.seek(0)
            for line in diagnostics:
                print(line, end="")
            raise subprocess.CalledProcessError(process.returncode, command)
    if selected:
        tests = results[packages[0]]["tests"]
        missing = [name for name in selected if tests[name]["status"] not in ("pass", "skip")]
        unexpected = tests.keys() - set(selected)
        if missing or unexpected:
            raise ValueError(f"{packages[0]}: {len(missing)} missing terminal passes or skips, "
                             f"{len(unexpected)} unexpected tests")


def run(lane, timings=None, **options):
    if timings is None:
        return run_lane(lane, None, **options)
    report = {"lane": lane, "revision": os.environ.get("GITHUB_SHA", "unknown"),
              "compile_seconds": "unknown", "status": "fail", "packages": {}}
    # Reserve a fresh destination before running a potentially long suite.
    with timings.open("x", encoding="utf-8") as output:
        started = time.monotonic()
        try:
            run_lane(lane, report, **options)
            report["status"] = "pass"
        finally:
            report["lane_seconds"] = time.monotonic() - started
            print(json.dumps(report, indent=2, sort_keys=True), file=output)


def run_lane(lane, report, *, delegated=(), target=None, index=None, count=None):
    if lane == "full" and report is None:
        subprocess.run(["go", "test", *TEST_FLAGS, *PACKAGE_PATTERNS], check=True)
    elif lane in ("packages", "split-packages", "full"):
        packages = list_packages(*PACKAGE_PATTERNS)
        if lane != "full":
            separate = delegated_packages(packages, ("services",) if lane == "packages" else delegated)
            packages = [package for package in packages if package not in separate]
            if not packages:
                raise ValueError("No remaining race packages")
        if report is None:
            subprocess.run(["go", "test", *TEST_FLAGS, *packages], check=True)
        else:
            targets = PACKAGE_PATTERNS if lane == "full" else packages
            observe(["go", "test", "-json", *TEST_FLAGS, *targets], report, packages)
    elif lane == "split":
        if count < 2 or not 1 <= index <= count:
            raise ValueError("Invalid split lane index or count")
        package, = delegated_packages(list_packages(*PACKAGE_PATTERNS), [target])
        run_binary(f"{target}-{index}/{count}", report, target, index, count, package)
    elif lane in ("services-1", "services-2"):
        run_binary(lane, report, "services", int(lane[-1]))
    else:
        raise ValueError(f"Unknown race lane: {lane}")


def run_binary(lane, report, target, index, count=None, package=None):
    directory = SPLIT_PACKAGES[target]
    with tempfile.TemporaryDirectory(prefix="carbonpanel-race-") as tmp:
        binary = Path(tmp) / f"{target}.test"
        started = time.monotonic()
        subprocess.run(["go", "test", "-race", "-c", "-o", str(binary), directory], check=True)
        if report is not None:
            report["lane"] = lane
            report["compile_seconds"] = time.monotonic() - started
        # go test normally runs the binary with the package directory as cwd.
        inventory = subprocess.check_output([binary, "-test.list", "."], cwd=directory, text=True)
        if count is None:
            tests = service_shards(inventory)[index - 1]
        else:
            # Exact decimal sums keep equal loads tied regardless of addition order.
            weights = json.loads(SNAPSHOT.read_text(encoding="utf-8"), parse_float=Decimal, parse_int=Decimal)
            tests = weighted_shards(inventory, weights.get(package, {}), count)[index - 1]
        pattern = "^(" + "|".join(map(re.escape, tests)) + ")$"
        print(f"Race lane {lane}: {len(tests)} top-level tests", flush=True)
        command = [binary, "-test.run", pattern, "-test.timeout", "35m", "-test.count=1",
                   "-test.paniconexit0"]
        if count is None and report is None:
            subprocess.run(command, cwd=directory, check=True)
            return
        if package is None:
            package, = list_packages(directory)
        if report is not None:
            report["compiled_inventory"] = sorted(inventory.splitlines())
            report["selected"] = tests
        observe(["go", "tool", "test2json", "-t", "-p", package, *command, "-test.v=test2json"],
                report if report is not None else {}, [package], cwd=directory, selected=tests)


def main():
    common = argparse.ArgumentParser(add_help=False)
    common.add_argument("--timings", type=Path, metavar="PATH", default=argparse.SUPPRESS,
                        help="create a new log-free JSON timing report (must not exist)")
    parser = argparse.ArgumentParser(description=__doc__, parents=[common])
    lanes = parser.add_subparsers(dest="lane", required=True)
    for lane in ("full", "packages", "services-1", "services-2"):
        lanes.add_parser(lane, parents=[common])
    remainder = lanes.add_parser("split-packages", parents=[common],
                                 help="run all packages except the named delegated packages")
    remainder.add_argument("delegated", nargs="+", choices=SPLIT_PACKAGES)
    split = lanes.add_parser("split", parents=[common], help="run one weighted test shard")
    split.add_argument("target", choices=SPLIT_PACKAGES)
    split.add_argument("index", type=int, help="one-based shard number")
    split.add_argument("count", type=int, help="total shards for this package")
    run(**vars(parser.parse_args()))


if __name__ == "__main__":
    main()
