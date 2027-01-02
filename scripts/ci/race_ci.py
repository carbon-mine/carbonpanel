# SPDX-License-Identifier: MPL-2.0
"""Run the existing race suite unsharded on main or as three PR lanes.

Use --timings PATH for a single observation outside the checkout. Package and
test seconds are Go's elapsed values, not additive costs. Only standalone
builds have an isolated compile time. See scripts/ci/race_timings.md for the
opt-in split commands and timing snapshot.
"""

import argparse
from concurrent.futures import ThreadPoolExecutor
from contextlib import contextmanager
from decimal import Decimal
import html
import json
import math
import os
from pathlib import Path
import re
from statistics import median
import subprocess
import sys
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
    "./internal/app/panel/...", "./internal/integration/routing/", "./internal/platform/logger/",
    "./internal/operation/", "./internal/worldlib/", "./internal/playeradapters/",
    "./internal/command/", "./internal/serverruntime/",
    "./internal/platform/download/", "./internal/platform/upload/",
)
TEST_FLAGS = ("-race", "-timeout", "35m", "-count=1")
GNU_TIME = "/usr/bin/time" if sys.platform == "linux" and os.access("/usr/bin/time", os.X_OK) else None
SUMMARY_SLOW_TEST_LIMIT = 5
SUMMARY_PR_EVENTS = {"pull_request"}

# OSS-590 median whole-package elapsed milliseconds, not sums of test events.
# These hints neither select packages nor match descendants by prefix.
PACKAGE_MS = {
    "carbonmine.dev/panel/internal/activity": 1355,
    "carbonmine.dev/panel/internal/auth": 404180,
    "carbonmine.dev/panel/internal/db": 384259,
    "carbonmine.dev/panel/internal/docker": 173897,
    "carbonmine.dev/panel/internal/metrics": 45011,
    "carbonmine.dev/panel/internal/module": 293138,
    "carbonmine.dev/panel/internal/proxy": 89404,
    "carbonmine.dev/panel/internal/reconciler": 8206,
    "carbonmine.dev/panel/internal/rpc/handlers": 213750,
    "carbonmine.dev/panel/internal/s3": 2382,
    "carbonmine.dev/panel/internal/snapshot": 94573,
    "carbonmine.dev/panel/internal/ws": 49662,
}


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
    return balanced_shards(runnable_tests(inventory), weights, count)


def balanced_shards(names, weights, count):
    if not 2 <= count <= len(names):
        raise ValueError("Need at least two shards and one item per shard")
    if not isinstance(weights, dict):
        raise ValueError("Expected a map of durations")
    known = [weights[name] for name in names if name in weights]
    if any(type(value) not in (int, float, Decimal) or not 0 <= value < float("inf") for value in known):
        raise ValueError("Expected finite non-negative durations")
    fallback = median(known) if known else 1
    lanes = [[] for _ in range(count)]
    loads = [0] * count
    ordered = sorted(names, key=lambda name: (-weights.get(name, fallback), name))
    for i, name in enumerate(ordered):
        # Seed each lane even when all observed timings round to zero.
        lane = i if i < count else loads.index(min(loads))
        lanes[lane].append(name)
        loads[lane] += weights.get(name, fallback)
    if not all(lanes) or sorted(name for lane in lanes for name in lane) != sorted(set(names)):
        raise ValueError("Inconsistent race partition")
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


def new_report(lane):
    return {"lane": lane, "revision": os.environ.get("GITHUB_SHA", "unknown"),
            "compile_seconds": "unknown", "status": "fail", "packages": {}}


def summary_path(lane):
    if lane == "full" or os.environ.get("CI_RACE_SUMMARY") != "1":
        return None
    if os.environ.get("GITHUB_EVENT_NAME") not in SUMMARY_PR_EVENTS:
        return None
    destination = os.environ.get("GITHUB_STEP_SUMMARY")
    return Path(destination) if destination else None


def summary_cell(value):
    text = html.escape(str(value), quote=True)
    text = text.replace("\\", "\\\\")
    for marker in "`[]()!":
        text = text.replace(marker, "\\" + marker)
    text = text.replace("@", "&#64;")
    return text.replace("|", "&#124;").replace("\r\n", "\n").replace("\r", "\n").replace("\n", "<br>")


def status_label(status):
    return "missing/cancelled" if status == "unknown" else status


def seconds_value(value):
    if type(value) not in (int, float, Decimal):
        return None
    seconds = float(value)
    if not math.isfinite(seconds) or seconds < 0:
        return None
    return seconds


def format_seconds(value):
    seconds = seconds_value(value)
    return "unknown" if seconds is None else f"{seconds:.3f}s"


def status_counts(results):
    counts = {"pass": 0, "skip": 0, "fail": 0, "unknown": 0}
    for result in results:
        status = result.get("status", "unknown")
        counts[status if status in counts else "unknown"] += 1
    return counts


def counts_text(counts):
    return ", ".join(f"{counts[status]} {status_label(status)}" for status in ("pass", "skip", "fail", "unknown"))


def top_level_tests(report):
    tests = []
    for package, result in report.get("packages", {}).items():
        for name, test in result.get("tests", {}).items():
            tests.append((package, name, test))
    return tests


def slow_tests(report, limit=SUMMARY_SLOW_TEST_LIMIT):
    tests = []
    for package, name, result in top_level_tests(report):
        seconds = seconds_value(result.get("seconds"))
        if seconds is not None:
            tests.append((seconds, package, name, result))
    return sorted(tests, key=lambda item: (-item[0], item[1], item[2]))[:limit]


def race_summary(report):
    packages = report.get("packages", {})
    tests = top_level_tests(report)
    package_counts = status_counts(packages.values())
    test_counts = status_counts(test for _, _, test in tests)
    lines = [
        f"### Go race shard: {summary_cell(report.get('lane', 'unknown'))}",
        "",
        "| Metric | Value |",
        "| --- | --- |",
        f"| Status | {summary_cell(status_label(report.get('status', 'unknown')))} |",
        f"| Revision | {summary_cell(report.get('revision', 'unknown'))} |",
        f"| Elapsed | {summary_cell(format_seconds(report.get('lane_seconds')))} |",
        f"| Packages | {len(packages)} ({summary_cell(counts_text(package_counts))}) |",
        f"| Top-level tests | {len(tests)} ({summary_cell(counts_text(test_counts))}) |",
        "",
        "#### Packages",
        "",
    ]
    if packages:
        lines.extend(["| Package | Top-level tests | Elapsed | Status |", "| --- | ---: | ---: | --- |"])
        for package, result in sorted(packages.items()):
            lines.append("| " + " | ".join([
                summary_cell(package),
                str(len(result.get("tests", {}))),
                summary_cell(format_seconds(result.get("seconds"))),
                summary_cell(status_label(result.get("status", "unknown"))),
            ]) + " |")
    else:
        lines.append("No package results were captured; the shard may have failed before test execution or been cancelled.")
    lines.extend(["", "#### Slowest top-level tests", ""])
    slow = slow_tests(report)
    if slow:
        lines.extend(["| Package | Test | Elapsed | Status |", "| --- | --- | ---: | --- |"])
        for seconds, package, name, result in slow:
            lines.append("| " + " | ".join([
                summary_cell(package),
                summary_cell(name),
                summary_cell(format_seconds(seconds)),
                summary_cell(status_label(result.get("status", "unknown"))),
            ]) + " |")
    else:
        lines.append("No top-level test durations were captured.")
    lines.append("")
    return "\n".join(lines)


def write_step_summary(path, report):
    with Path(path).open("a", encoding="utf-8") as output:
        output.write(race_summary(report))


def write_step_summary_best_effort(path, report):
    if path is None:
        return
    try:
        write_step_summary(path, report)
    except Exception:
        pass


def record_event(packages, event):
    """Keep only terminal timings; never put Go output or nested tests in the report."""
    action = event.get("Action")
    name = event.get("Test", "")
    if action not in ("run", "pass", "fail", "skip") or "/" in name:
        return
    if event.get("Package") not in packages:
        raise ValueError(f"Unexpected package event: {event.get('Package')}")
    package = packages[event["Package"]]
    result = package["tests"].setdefault(name, pending()) if name else package
    if action != "run":
        if result["status"] != "unknown":
            raise ValueError(f"Duplicate terminal event for {event['Package']}.{name}")
        result.update(status=action, seconds=event.get("Elapsed", "unknown"))


def observe(command, report, packages, *, cwd=None, selected=()):
    results = report["packages"] = {
        package: {**pending(), "tests": {name: pending() for name in selected}}
        for package in packages
    }
    if report.get("summary_only"):
        # Drain even malformed streams. Only the child process determines
        # success; explicit timing captures below still require exact evidence.
        with subprocess.Popen(command, cwd=cwd, stdout=subprocess.PIPE) as process:
            for line in process.stdout:
                try:
                    event = json.loads(line)
                    if event.get("Action") in ("output", "build-output"):
                        # Keep diagnostics in the step log, even on cancellation.
                        print(event.get("Output", ""), end="", flush=True)
                    record_event(results, event)
                except (AttributeError, KeyError, TypeError, ValueError, RecursionError):
                    report["incomplete"] = True
            if process.wait():
                raise subprocess.CalledProcessError(process.returncode, command)
        for result in results.values():
            tests = result["tests"]
            if (result["status"] not in ("pass", "skip")
                    or any(t["status"] not in ("pass", "skip") for t in tests.values())
                    or (selected and tests.keys() != set(selected))):
                report["incomplete"] = True
        return
    # JSON mode implies verbose output. Replay diagnostics on failure, like
    # ordinary go test, without retaining raw logs in the timing artifact.
    with tempfile.TemporaryFile(mode="w+", encoding="utf-8") as diagnostics, \
         subprocess.Popen(command, cwd=cwd, stdout=subprocess.PIPE) as process:
        try:
            for line in process.stdout:
                event = json.loads(line)
                if event.get("Action") in ("output", "build-output"):
                    diagnostics.write(event.get("Output", ""))
                record_event(results, event)
            if process.wait():
                raise subprocess.CalledProcessError(process.returncode, command)
            for package, result in results.items():
                if result["status"] not in ("pass", "skip"):
                    raise ValueError(f"{package}: missing package pass or skip")
                tests = result["tests"]
                missing = [name for name, test in tests.items() if test["status"] not in ("pass", "skip")]
                unexpected = tests.keys() - set(selected) if selected else set()
                if missing or unexpected:
                    raise ValueError(f"{package}: {len(missing)} missing terminal passes or skips, "
                                     f"{len(unexpected)} unexpected tests")
        except Exception:
            diagnostics.seek(0)
            for line in diagnostics:
                print(line, end="")
            raise


def run(lane, timings=None, **options):
    summary = None if timings is not None else summary_path(lane)
    if timings is None and summary is None:
        return run_lane(lane, None, **options)
    report = new_report(lane)
    if summary is not None:
        report["summary_only"] = True
    output = None
    try:
        # Reserve a fresh destination before running a potentially long suite.
        if timings is not None:
            output = timings.open("x", encoding="utf-8")
        started = time.monotonic()
        try:
            run_lane(lane, report, **options)
            report["status"] = "incomplete evidence" if report.get("incomplete") else "pass"
        finally:
            report["lane_seconds"] = time.monotonic() - started
            if output is not None:
                print(json.dumps(report, indent=2, sort_keys=True), file=output)
            write_step_summary_best_effort(summary, report)
    finally:
        if output is not None:
            output.close()


def run_lane(lane, report, *, delegated=(), target=None, index=None, count=None, parallel=None):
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
    elif lane in ("packages-1", "packages-2", "packages-3"):
        run_package_trial(lane, report, count, parallel)
    elif lane == "split":
        if count < 2 or not 1 <= index <= count:
            raise ValueError("Invalid split lane index or count")
        package, = delegated_packages(list_packages(*PACKAGE_PATTERNS), [target])
        run_binary(f"{target}-{index}/{count}", report, target, index, count, package)
    elif lane in ("services-1", "services-2"):
        run_binary(lane, report, "services", int(lane[-1]))
    else:
        raise ValueError(f"Unknown race lane: {lane}")


@contextmanager
def measured(command, details, *, compile_only=False):
    """Time one process, keeping GNU time's stderr separate from Go's JSON."""
    seconds = "compile_seconds" if compile_only else "wall_seconds"
    peak = "compile_peak_rss_kib" if compile_only else "peak_rss_kib"
    with tempfile.TemporaryDirectory(prefix="carbonpanel-rss-") as tmp:
        rss = Path(tmp) / "peak"
        if peak in details and GNU_TIME:
            command = [GNU_TIME, "-f", "%M", "-o", str(rss), *command]
        started = time.monotonic()
        try:
            yield command
        finally:
            details[seconds] = time.monotonic() - started
            if rss.is_file():
                # A failed command can also produce a non-zero status line.
                for line in rss.read_text(encoding="utf-8", errors="replace").splitlines():
                    if line.isdecimal():
                        details[peak] = int(line)


def prepare_binary(tmp, lane, details, target, index, count, package):
    directory = SPLIT_PACKAGES[target]
    binary = Path(tmp) / f"{target}.test"
    build = ["go", "test", "-race", "-c", "-o", str(binary), directory]
    with measured(build, details, compile_only=True) as command:
        subprocess.run(command, check=True)
    # go test normally runs the binary with the package directory as cwd.
    inventory = subprocess.check_output([binary, "-test.list", "."], cwd=directory, text=True)
    if count is None:
        tests = service_shards(inventory)[index - 1]
    else:
        # Exact decimal sums keep equal loads tied regardless of addition order.
        weights = json.loads(SNAPSHOT.read_text(encoding="utf-8"), parse_float=Decimal, parse_int=Decimal)
        tests = weighted_shards(inventory, weights.get(package, {}), count)[index - 1]
    details["compiled_inventory"] = sorted(inventory.splitlines())
    details["selected"] = tests
    pattern = "^(" + "|".join(map(re.escape, tests)) + ")$"
    print(f"Race lane {lane}: {len(tests)} top-level tests", flush=True)
    return [binary, "-test.run", pattern, "-test.timeout", "35m", "-test.count=1", "-test.paniconexit0"]


def test_events(package, command):
    return ["go", "tool", "test2json", "-t", "-p", package, *command, "-test.v=test2json"]


def run_binary(lane, report, target, index, count=None, package=None):
    directory = SPLIT_PACKAGES[target]
    details = report if report is not None else {}
    details["lane"] = lane
    with tempfile.TemporaryDirectory(prefix="carbonpanel-race-") as tmp:
        command = prepare_binary(tmp, lane, details, target, index, count, package)
        if count is None and report is None:
            subprocess.run(command, cwd=directory, check=True)
            return
        if package is None and details.get("summary_only"):
            # The ordinary services command never needs an extra go list.
            package = directory.removeprefix("./")
        if package is None:
            package, = list_packages(directory)
        observe(test_events(package, command), details, [package], cwd=directory, selected=details["selected"])


def run_phase(pool, targets, task):
    # Do not let one failed child mask the others or outlive the temporary binaries.
    futures = {target: pool.submit(task, target) for target in targets}
    failures = []
    for target, future in futures.items():
        try:
            future.result()
        except Exception as error:
            print(f"{target}: {error}", file=sys.stderr)
            failures.append(error)
    if failures:
        raise failures[0]


def run_package_trial(lane, report, count, parallel):
    index = int(lane[-1])
    if count not in (2, 3) or not 1 <= index <= count or parallel not in (1, 2):
        raise ValueError("Invalid packages lane index, count or parallelism")
    if report is not None:
        report.update(count=count, parallel=parallel)
    packages = list_packages(*PACKAGE_PATTERNS)
    scheduler, rpc, services = delegated_packages(packages, ("scheduler", "rpc", "services"))
    whole = set(packages) - {scheduler, rpc, services}
    subsets = balanced_shards(whole, PACKAGE_MS, count)
    split = {"scheduler": scheduler, "rpc": rpc}
    assigned = {"scheduler": [scheduler], "rpc": [rpc], "whole": subsets[index - 1]}
    details = {target: {"packages": paths, "status": "unknown", "wall_seconds": "unknown",
                        "compile_seconds": "unknown", "peak_rss_kib": "unknown",
                        "compile_peak_rss_kib": "unknown"} for target, paths in assigned.items()}
    results = {target: {} for target in assigned}
    commands = {"whole": ["go", "test", "-json", *TEST_FLAGS, *assigned["whole"]]}

    def prepare(target):
        child = details[target]
        child["status"] = "fail"
        command = prepare_binary(tmp, f"{lane}/{target}", child, target, index, count, split[target])
        commands[target] = test_events(split[target], command)
        child["status"] = "unknown"

    def execute(target):
        child = details[target]
        child["status"] = "fail"
        with measured(commands[target], child) as command:
            observe(command, results[target], assigned[target], cwd=SPLIT_PACKAGES.get(target),
                    selected=child.get("selected", ()))
        child["status"] = "pass"

    try:
        with tempfile.TemporaryDirectory(prefix="carbonpanel-race-") as tmp, \
             ThreadPoolExecutor(max_workers=parallel) as pool:
            run_phase(pool, split, prepare)
            run_phase(pool, assigned, execute)
    finally:
        if report is not None:
            report["commands"] = details
            for key in ("compiled_inventory", "selected"):
                report[key] = {path: details[target].pop(key) for target, path in split.items()
                               if key in details[target]}
            for result in results.values():
                report["packages"].update(result.get("packages", {}))


def main():
    common = argparse.ArgumentParser(add_help=False)
    common.add_argument("--timings", type=Path, metavar="PATH", default=argparse.SUPPRESS,
                        help="create a new log-free JSON timing report (must not exist)")
    parser = argparse.ArgumentParser(description=__doc__, parents=[common])
    lanes = parser.add_subparsers(dest="lane", required=True)
    for lane in ("full", "packages", "services-1", "services-2"):
        lanes.add_parser(lane, parents=[common])
    for index in (1, 2, 3):
        trial = lanes.add_parser(f"packages-{index}", parents=[common], help="run one packages experiment lane")
        trial.add_argument("--count", type=int, choices=(2, 3), required=True)
        trial.add_argument("--parallel", type=int, choices=(1, 2), required=True)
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
