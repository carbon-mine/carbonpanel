# SPDX-License-Identifier: MPL-2.0
"""Run the existing race suite unsharded on main or as three PR lanes.

Use --timings PATH for a single observation outside the checkout. Package and
test seconds are Go's elapsed values, not additive costs. Only the standalone
services build has an isolated compile time. Attach cache conditions, runner
labels and queue/gate times from the workflow separately.
"""

import argparse
import json
import os
from pathlib import Path
import re
import subprocess
import tempfile
import time


SERVICE = "./internal/rpc/services"
PACKAGE_PATTERNS = (
    "./internal/rpc/...", "./internal/auth/", "./internal/reconciler/",
    "./internal/scheduler/", "./internal/docker/", "./internal/activity/",
    "./internal/metrics/", "./internal/proxy/", "./internal/db/", "./internal/ws/",
    "./internal/s3/", "./internal/snapshot/", "./internal/module/",
)
TEST_FLAGS = ("-race", "-timeout", "35m", "-count=1")


def service_shards(inventory):
    """Partition top-level tests, fuzz seeds and examples."""
    names = inventory.splitlines()
    if len(names) != len(set(names)) or any(
        not re.fullmatch(r"(?:Test|Fuzz|Example|Benchmark)\w*", name) for name in names
    ):
        raise ValueError("Unexpected test binary inventory")
    runnable = sorted(name for name in names if not name.startswith("Benchmark"))
    if len(runnable) < 2:
        raise ValueError("Too few runnable tests for two service shards")
    return runnable[::2], runnable[1::2]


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
        missing = [name for name in selected if tests[name]["status"] == "unknown"]
        unexpected = tests.keys() - set(selected)
        if missing or unexpected:
            raise ValueError(f"Service test events: {len(missing)} missing terminal events, "
                             f"{len(unexpected)} unexpected tests")


def run(lane, timings=None):
    if timings is None:
        return run_lane(lane, None)
    report = {"lane": lane, "revision": os.environ.get("GITHUB_SHA", "unknown"),
              "compile_seconds": "unknown", "status": "fail", "packages": {}}
    # Reserve a fresh destination before running a potentially long suite.
    with timings.open("x", encoding="utf-8") as output:
        started = time.monotonic()
        try:
            run_lane(lane, report)
            report["status"] = "pass"
        finally:
            report["lane_seconds"] = time.monotonic() - started
            print(json.dumps(report, indent=2, sort_keys=True), file=output)


def run_lane(lane, report):
    if lane == "full" and report is None:
        subprocess.run(["go", "test", *TEST_FLAGS, *PACKAGE_PATTERNS], check=True)
    elif lane in ("packages", "full"):
        packages = subprocess.check_output(["go", "list", "-race", *PACKAGE_PATTERNS],
                                           text=True).splitlines()
        if lane == "packages":
            service = subprocess.check_output(["go", "list", "-race", SERVICE], text=True).strip()
            if packages.count(service) != 1 or len(packages) < 2:
                raise ValueError("Race package list must include services and the remaining packages")
            packages = [package for package in packages if package != service]
        if report is None:
            subprocess.run(["go", "test", *TEST_FLAGS, *packages], check=True)
        else:
            targets = PACKAGE_PATTERNS if lane == "full" else packages
            observe(["go", "test", "-json", *TEST_FLAGS, *targets], report, packages)
    else:
        with tempfile.TemporaryDirectory(prefix="carbonpanel-race-") as tmp:
            binary = Path(tmp) / "services.test"
            started = time.monotonic()
            subprocess.run(["go", "test", "-race", "-c", "-o", str(binary), SERVICE], check=True)
            if report is not None:
                report["compile_seconds"] = time.monotonic() - started
            # go test normally runs the binary with the package directory as cwd.
            inventory = subprocess.check_output([binary, "-test.list", "."], cwd=SERVICE, text=True)
            tests = service_shards(inventory)[int(lane[-1]) - 1]
            pattern = "^(" + "|".join(map(re.escape, tests)) + ")$"
            print(f"Race lane {lane}: {len(tests)} top-level tests", flush=True)
            command = [binary, "-test.run", pattern, "-test.timeout", "35m", "-test.count=1",
                       "-test.paniconexit0"]
            if report is None:
                subprocess.run(command, cwd=SERVICE, check=True)
            else:
                service = subprocess.check_output(["go", "list", "-race", SERVICE], text=True).strip()
                report["compiled_inventory"] = sorted(inventory.splitlines())
                report["selected"] = tests
                observe(["go", "tool", "test2json", "-t", "-p", service, *command, "-test.v=test2json"],
                        report, [service], cwd=SERVICE, selected=tests)


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("lane", choices=("full", "packages", "services-1", "services-2"))
    parser.add_argument("--timings", type=Path, metavar="PATH", help="create a new log-free JSON timing report (must not exist)")
    args = parser.parse_args()
    run(args.lane, args.timings)
