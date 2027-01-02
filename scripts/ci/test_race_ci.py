# SPDX-License-Identifier: MPL-2.0
import io
import json
from pathlib import Path
import subprocess
import tempfile
import threading
import unittest
from unittest.mock import MagicMock, patch

from . import race_ci
from .race_matrix import race_matrix


class RaceMatrixTests(unittest.TestCase):
    def test_current_lane_arguments(self):
        self.assertEqual([row["lane"] for row in race_matrix()],
                         ["packages", "services-1", "services-2"])

    def test_asymmetric_lane_arguments_and_numbering(self):
        for packages, services in ((3, 2), (2, 3)):
            with self.subTest(packages=packages, services=services):
                rows = race_matrix(packages, services)
                self.assertEqual(len(rows), packages + services)
                for suite, total in (("Packages", packages), ("Services", services)):
                    self.assertEqual([row for row in rows if row["suite"] == suite], [
                        {"suite": suite, "lane": f"{suite.lower()}-{i}", "index": i, "total": total}
                        for i in range(1, total + 1)
                    ])

    def test_invalid_count_cannot_drop_a_suite(self):
        for count in (0, -1, True, 1.5, None):
            with self.subTest(count=count), self.assertRaises(ValueError):
                race_matrix(services=count)


class RaceCITests(unittest.TestCase):
    def test_default_test_inventory_partitions_exactly_once(self):
        source = "TestZ\nExample\nFuzzDecode\nBenchmarkLoad\nTestA\nExampleStore_Read\n"
        first, second = race_ci.service_shards(source)
        self.assertEqual(set(first) | set(second),
                         {"TestA", "TestZ", "FuzzDecode", "Example", "ExampleStore_Read"})
        self.assertFalse(set(first) & set(second))
        self.assertEqual((first, second), race_ci.service_shards("\n".join(reversed(source.splitlines()))))

    def test_invalid_inventory_cannot_silently_skip_tests(self):
        for source in ("", "BenchmarkOnly\n", "TestA\n", "TestA\nTestA\n", "TestA\nstartup log\nTestB\n"):
            with self.subTest(source=source), self.assertRaises(ValueError):
                race_ci.service_shards(source)

    def test_branches_preserve_full_packages_and_uncached_timeouts(self):
        with patch.object(subprocess, "run") as command:
            race_ci.run("full")
            command.assert_called_once_with(["go", "test", "-race", "-timeout", "35m", "-count=1",
                                             *race_ci.PACKAGE_PATTERNS], check=True)
        listing = ("panel/internal/rpc\npanel/internal/rpc/services\npanel/internal/rpc/services/sub\n"
                   "panel/internal/app/panel\n")
        with patch.object(subprocess, "check_output",
                          side_effect=[listing, "panel/internal/rpc/services\n"]) as list_cmd, \
             patch.object(subprocess, "run") as command:
            race_ci.run("packages")
            discovery = list_cmd.call_args_list[0].args[0]
            self.assertEqual(discovery, ["go", "list", "-race", *race_ci.PACKAGE_PATTERNS])
            # The mocked listing must not hide a selector that drops RPC or panel tests.
            self.assertIn("./internal/rpc/...", discovery)
            self.assertIn("./internal/app/panel/...", discovery)
            self.assertIn("./internal/integration/routing/", discovery)
            self.assertIn("./internal/platform/logger/", discovery)
            self.assertIn("./internal/operation/", discovery)
            for package in ("command", "serverruntime", "worldlib", "playeradapters", "platform/download", "platform/upload"):
                self.assertIn(f"./internal/{package}/", discovery)
            command.assert_called_once_with(["go", "test", "-race", "-timeout", "35m", "-count=1",
                                             "panel/internal/rpc", "panel/internal/rpc/services/sub",
                                             "panel/internal/app/panel"], check=True)

    def test_shards_list_and_run_from_the_package_directory(self):
        for lane, pattern in (("services-1", "^(Example|TestA)$"), ("services-2", "^(FuzzRead|TestB)$")):
            with self.subTest(lane=lane), patch.object(subprocess, "check_output",
                     return_value="TestA\nTestB\nFuzzRead\nExample\n") as inventory, \
                 patch.object(subprocess, "run") as command:
                race_ci.run(lane)
                compile_cmd, run_cmd = [call.args[0] for call in command.call_args_list]
                binary = Path(compile_cmd[5])
                self.assertEqual(compile_cmd[:5], ["go", "test", "-race", "-c", "-o"])
                self.assertEqual(compile_cmd[-1], race_ci.SERVICE)
                inventory.assert_called_once_with([binary, "-test.list", "."], cwd=race_ci.SERVICE, text=True)
                self.assertEqual(run_cmd, [binary, "-test.run", pattern, "-test.timeout", "35m", "-test.count=1",
                                           "-test.paniconexit0"])
                self.assertEqual(command.call_args.kwargs, {"cwd": race_ci.SERVICE, "check": True})


class RacePlannerTests(unittest.TestCase):
    def test_reviewed_timings_match_current_go_import_paths(self):
        manifest = Path(__file__).resolve().parents[2] / "go.mod"
        lines = manifest.read_text(encoding="utf-8").splitlines()
        module = next(line.split()[1] for line in lines if line.startswith("module "))
        base = module + "/internal/"
        whole = ("activity", "auth", "db", "docker", "metrics", "module", "proxy", "reconciler",
                 "rpc/handlers", "s3", "snapshot", "ws")
        self.assertEqual(set(race_ci.PACKAGE_MS), {base + name for name in whole})
        snapshot = json.loads(race_ci.SNAPSHOT.read_text(encoding="utf-8"))
        self.assertEqual({path: len(tests) for path, tests in snapshot.items()}, {
            base + "rpc": 95, base + "scheduler": 292, base + "rpc/services": 938,
        })

    def test_longest_first_uses_current_median_including_zero_and_stable_ties(self):
        names = ["TestC", "TestB", "Example", "BenchmarkLoad", "TestA", "TestZero", "FuzzRead"]
        weights = {"TestA": 10, "TestB": 6, "TestC": 4, "TestZero": 0, "TestGone": 200}
        # The two unmeasured tests get 5 seconds each, not 6 from including TestGone.
        for count, expected in (
            (2, [["TestA", "FuzzRead", "TestZero"], ["TestB", "Example", "TestC"]]),
            (3, [["TestA", "TestZero"], ["TestB", "TestC"], ["Example", "FuzzRead"]]),
        ):
            for order in (names, list(reversed(names)), names[2:] + names[:2]):
                with self.subTest(count=count, order=order):
                    inventory = "\n".join(order)
                    self.assertEqual(race_ci.weighted_shards(inventory, weights, count), expected)
                    runnable = sorted(set(names) - {"BenchmarkLoad"})
                    self.assertEqual(race_ci.weighted_shards(inventory, {"TestGone": 1}, count),
                                     [runnable[i::count] for i in range(count)])

    def test_zero_timings_still_seed_every_lane(self):
        weights = {"TestA": 0, "TestB": 0}
        for inventory in ("TestA\nTestB\nTestNew", "TestNew\nTestB\nTestA"):
            self.assertEqual(race_ci.weighted_shards(inventory, weights, 3),
                             [["TestA"], ["TestB"], ["TestNew"]])

    def test_invalid_or_empty_partitions_are_refused(self):
        source = "TestA\nTestB\n"
        for inventory in ("", "BenchmarkLoad\n", source + "TestA", source + "log", source + "\n"):
            with self.subTest(inventory=inventory), self.assertRaises(ValueError):
                race_ci.weighted_shards(inventory, {}, 2)
        for invalid in (-1, "unknown", True, float("nan"), float("inf")):
            with self.subTest(invalid=invalid), self.assertRaises(ValueError):
                race_ci.weighted_shards(source, {"TestA": invalid}, 2)
        with self.assertRaises(ValueError):
            race_ci.weighted_shards(source, {}, 3)
        for index, count in ((0, 2), (3, 2), (1, 1)):
            with self.subTest(index=index, count=count), patch.object(subprocess, "check_output") as listing:
                with self.assertRaises(ValueError):
                    race_ci.run("split", target="rpc", index=index, count=count)
                listing.assert_not_called()

    def test_exact_package_and_test_union_for_every_lane(self):
        targets = {"scheduler": "panel/scheduler", "rpc": "panel/rpc", "services": "panel/rpc/services"}
        nested = "panel/rpc/services/sub"
        listing = "\n".join([nested, *targets.values()])
        names = ["TestA", "FuzzRead", "TestNew", "Example", "TestB"]
        expected = {(package, name) for package in targets.values() for name in names} | {(nested, None)}
        for count in (2, 3):
            with self.subTest(count=count), patch.object(subprocess, "run") as command, \
                 patch.object(subprocess, "check_output", side_effect=[listing, "\n".join(targets.values())]) as ls:
                race_ci.run("split-packages", delegated=list(targets))
                self.assertEqual(ls.call_args.args[0], ["go", "list", "-race", "./internal/scheduler",
                                                        "./internal/rpc", "./internal/rpc/services"])
                command.assert_called_once_with(["go", "test", *race_ci.TEST_FLAGS, nested], check=True)
                seen = {(nested, None)}
                for target, package in targets.items():
                    for index in range(1, count + 1):
                        inventory = "\n".join(names[index:] + names[:index] + ["BenchmarkLoad"])
                        ls.side_effect = [listing, package, inventory]
                        with patch.object(race_ci, "observe") as observe:
                            race_ci.run("split", target=target, index=index, count=count)
                        binary = Path(command.call_args.args[0][5])
                        directory = race_ci.SPLIT_PACKAGES[target]
                        command.assert_called_with(["go", "test", "-race", "-c", "-o", str(binary), directory],
                                                   check=True)
                        ls.assert_called_with([binary, "-test.list", "."], cwd=directory, text=True)
                        selected = observe.call_args.kwargs["selected"]
                        self.assertEqual(observe.call_args.kwargs["cwd"], directory)
                        self.assertEqual(observe.call_args.args[0], [
                            "go", "tool", "test2json", "-t", "-p", package, binary, "-test.run",
                            "^(" + "|".join(selected) + ")$", "-test.timeout", "35m", "-test.count=1",
                            "-test.paniconexit0", "-test.v=test2json"])
                        self.assertTrue(selected)
                        for name in selected:
                            self.assertNotIn((package, name), seen)
                            seen.add((package, name))
                self.assertEqual(seen, expected)

    def test_partial_delegation_keeps_services_and_rejects_bad_package_lists(self):
        listing = "panel/scheduler\npanel/rpc\npanel/rpc/services"
        with patch.object(subprocess, "check_output", side_effect=[listing, "panel/scheduler"]), \
             patch.object(subprocess, "run") as command:
            race_ci.run("split-packages", delegated=["scheduler"])
            command.assert_called_once_with(["go", "test", *race_ci.TEST_FLAGS, "panel/rpc", "panel/rpc/services"],
                                             check=True)
        for packages, separate in (("", ""), (listing + "\npanel/rpc", "panel/rpc"), (listing, "panel/other"),
                                   (listing, ""), (listing, "panel/rpc\npanel/rpc"), ("panel/rpc", "panel/rpc")):
            with self.subTest(packages=packages, separate=separate), patch.object(subprocess, "run") as run, \
                 patch.object(subprocess, "check_output", side_effect=[packages, separate]):
                with self.assertRaises(ValueError):
                    race_ci.run("split-packages", delegated=["rpc"])
                run.assert_not_called()


class PackageExperimentTests(unittest.TestCase):
    base = "carbonmine.dev/panel/internal/"
    scheduler, rpc = base + "scheduler", base + "rpc"
    services = rpc + "/services"
    inventory = ["TestA", "FuzzNew", "TestB", "Example", "BenchmarkLoad"]

    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.path = Path(tmp.name) / "trial.json"
        self.unweighted_whole = [
            self.base + name
            for name in ("app/panel", "integration/routing", "operation", "platform/logger", "rpc/new")
        ]
        self.whole = [*race_ci.PACKAGE_MS, *self.unweighted_whole, self.services + "/sub"]
        self.delegated = [self.scheduler, self.rpc, self.services]
        self.listing = [*self.whole, *self.delegated]
        self.failure = None
        self.barrier = None
        self.enterContext(patch.object(race_ci, "GNU_TIME", None))
        self.enterContext(patch.object(subprocess, "check_output", side_effect=self.discover))
        self.compile = self.enterContext(patch.object(subprocess, "run"))
        self.launch = self.enterContext(patch.object(subprocess, "Popen", side_effect=self.child))
        self.pool = self.enterContext(patch.object(race_ci, "ThreadPoolExecutor", wraps=race_ci.ThreadPoolExecutor))

    def discover(self, command, *, text, cwd=None):
        self.assertTrue(text)
        if command == ["go", "list", "-race", *race_ci.PACKAGE_PATTERNS]:
            return "\n".join(self.listing)
        if command == ["go", "list", "-race", "./internal/scheduler", "./internal/rpc", "./internal/rpc/services"]:
            return "\n".join(self.delegated)
        self.assertIn(cwd, ("./internal/scheduler", "./internal/rpc"))
        self.assertEqual(command[1:], ["-test.list", "."])
        self.assertEqual(command[0].stem, Path(cwd).name)
        return "\n".join(self.inventory)

    def child(self, command, *, cwd, stdout):
        self.assertEqual(stdout, subprocess.PIPE)
        events = [{"Action": "output", "Output": "child diagnostic\n"}]
        if cwd:
            package = self.base + Path(cwd).name
            self.assertEqual(command[:6], ["go", "tool", "test2json", "-t", "-p", package])
            self.assertEqual(command[6].stem, Path(cwd).name)
            self.assertEqual(command[7], "-test.run")
            self.assertRegex(command[8], r"^\^\([\w|]+\)\$$")
            self.assertEqual(command[9:], ["-test.timeout", "35m", "-test.count=1",
                                            "-test.paniconexit0", "-test.v=test2json"])
            if self.barrier:
                self.barrier.wait(timeout=5)
            for name in command[8][2:-2].split("|"):
                events.append({"Action": "skip", "Test": name, "Package": package})
            events.append({"Action": "pass", "Package": package})
        else:
            prefix = ["go", "test", "-json", *race_ci.TEST_FLAGS]
            self.assertEqual(command[:len(prefix)], prefix)
            paths = command[len(prefix):]
            self.assertTrue(paths)
            if self.failure == "missing":
                paths = paths[1:]
            for package in paths:
                events.append({"Action": "pass", "Package": package, "Test": "TestWhole", "Elapsed": 0})
                events.append({"Action": "pass", "Package": package, "Elapsed": 1.5})
        process = MagicMock()
        process.__enter__.return_value = process
        process.stdout = [json.dumps(event).encode() for event in events]
        process.wait.return_value = process.returncode = 7 if cwd and self.failure == cwd else 0
        return process

    def report(self):
        return json.loads(self.path.read_text(encoding="utf-8"))

    def test_cli_partitions_both_inventories_and_exact_whole_paths_in_both_modes(self):
        self.assertTrue(set(self.unweighted_whole).isdisjoint(race_ci.PACKAGE_MS))
        self.assertIn("./internal/app/panel/...", race_ci.PACKAGE_PATTERNS)
        self.assertIn("./internal/integration/routing/", race_ci.PACKAGE_PATTERNS)
        self.assertIn("./internal/operation/", race_ci.PACKAGE_PATTERNS)
        self.assertIn("./internal/platform/logger/", race_ci.PACKAGE_PATTERNS)
        for count in (2, 3):
            serial = []
            for parallel in (1, 2):
                self.barrier = threading.Barrier(2) if parallel == 2 else None
                assignments = []
                seen = []
                for index in range(1, count + 1):
                    lane = f"packages-{index}"
                    self.listing.reverse()
                    self.inventory.reverse()
                    args = ["race_ci.py", lane, "--count", str(count), "--parallel", str(parallel),
                            "--timings", str(self.path)]
                    with self.subTest(args=args), patch("sys.argv", args):
                        race_ci.main()
                    self.pool.assert_called_with(max_workers=parallel)
                    report = self.report()
                    self.path.unlink()
                    self.assertEqual((report["lane"], report["count"], report["parallel"], report["status"]),
                                     (lane, count, parallel, "pass"))
                    self.assertEqual(report["compiled_inventory"],
                                     {path: sorted(self.inventory) for path in (self.scheduler, self.rpc)})
                    self.assertEqual(set(report["selected"]), {self.scheduler, self.rpc})
                    whole = report["commands"]["whole"]["packages"]
                    assignments.append((whole, report["selected"]))
                    self.assertEqual(set(report["packages"]), {*whole, self.scheduler, self.rpc})
                    for path, result in report["packages"].items():
                        self.assertEqual(set(result["tests"]), set(report["selected"].get(path, ["TestWhole"])))
                        seen.extend((path, name) for name in result["tests"])
                    for target in ("scheduler", "rpc", "whole"):
                        child = report["commands"][target]
                        self.assertEqual(child["status"], "pass")
                        self.assertGreaterEqual(child["wall_seconds"], 0)
                        self.assertEqual(child["peak_rss_kib"], "unknown")
                        if target == "whole":
                            self.assertEqual(child["compile_seconds"], "unknown")
                        else:
                            self.assertGreaterEqual(child["compile_seconds"], 0)
                expected = [(p, "TestWhole") for p in self.whole]
                expected += [(p, n) for p in (self.scheduler, self.rpc) for n in self.inventory if n != "BenchmarkLoad"]
                self.assertCountEqual(seen, expected)
                self.assertEqual([paths[0] for paths, _ in assignments],
                                 [self.base + name for name in ("auth", "db", "module")[:count]])
                if parallel == 1:
                    serial = assignments
                else:
                    self.assertEqual(assignments, serial)

    def test_failed_child_and_zero_exit_missing_package_fail_the_lane_and_keep_diagnostics(self):
        for failure, exception, target in (("./internal/rpc", subprocess.CalledProcessError, "rpc"),
                                           ("missing", ValueError, "whole")):
            self.failure = failure
            with self.subTest(failure=failure), patch("sys.stdout", new_callable=io.StringIO) as console, \
                 patch("sys.stderr", new_callable=io.StringIO) as errors, self.assertRaises(exception) as caught:
                race_ci.run("packages-2", self.path, count=2, parallel=2)
            self.assertIn("child diagnostic", console.getvalue())
            self.assertIn(target, errors.getvalue())
            if failure == "missing":
                self.assertIn("missing package pass or skip", str(caught.exception))
            else:
                self.assertEqual(caught.exception.returncode, 7)
            report = self.report()
            self.path.unlink()
            self.assertNotIn("diagnostic", json.dumps(report))
            self.assertEqual(report["status"], "fail")
            self.assertEqual({t: d["status"] for t, d in report["commands"].items()},
                             {t: "fail" if t == target else "pass" for t in ("scheduler", "rpc", "whole")})

    def test_failed_preparation_prevents_all_test_execution(self):
        def build(command, *, check):
            self.assertTrue(check)
            self.assertEqual(command[:5], ["go", "test", "-race", "-c", "-o"])
            if command[-1] == "./internal/rpc":
                raise subprocess.CalledProcessError(2, command)

        self.compile.side_effect = build
        for parallel in (1, 2):
            with self.subTest(parallel=parallel), patch("sys.stderr", new_callable=io.StringIO), \
                 self.assertRaises(subprocess.CalledProcessError) as caught:
                race_ci.run("packages-1", self.path, count=2, parallel=parallel)
            self.assertEqual(caught.exception.returncode, 2)
            self.launch.assert_not_called()
            report = self.report()
            self.path.unlink()
            self.assertEqual(report["status"], "fail")
            self.assertEqual(report["commands"]["rpc"]["status"], "fail")
            self.assertGreaterEqual(report["commands"]["rpc"]["compile_seconds"], 0)
            self.assertEqual(report["commands"]["whole"]["status"], "unknown")
            self.assertEqual(set(report["compiled_inventory"]), {self.scheduler})
            self.assertFalse(report["packages"])

    def test_invalid_lanes_and_missing_delegated_package_refused_before_compile(self):
        for lane, count, parallel in (("packages-3", 2, 1), ("packages-1", 1, 1), ("packages-1", 3, 3)):
            with self.assertRaises(ValueError):
                race_ci.run(lane, count=count, parallel=parallel)
        self.listing.remove(self.rpc)
        with self.assertRaisesRegex(ValueError, "Delegated packages"):
            race_ci.run("packages-1", count=2, parallel=1)
        self.compile.assert_not_called()
        self.launch.assert_not_called()

    def test_gnu_time_collects_separate_compile_and_execution_peaks_even_on_failure(self):
        details = {"peak_rss_kib": "unknown", "compile_peak_rss_kib": "unknown"}
        with patch.object(race_ci, "GNU_TIME", "/usr/bin/time"):
            with race_ci.measured(["go"], details, compile_only=True) as command:
                self.assertEqual(command[:4], ["/usr/bin/time", "-f", "%M", "-o"])
                self.assertEqual(command[5:], ["go"])
                Path(command[4]).write_text("123\n", encoding="utf-8")
            with self.assertRaises(ValueError), race_ci.measured(["go"], details) as command:
                Path(command[4]).write_text("Command exited with non-zero status 1\n456\n", encoding="utf-8")
                raise ValueError("failed child")
        self.assertEqual(details["peak_rss_kib"], 456)
        self.assertEqual(details["compile_peak_rss_kib"], 123)


class RaceTimingTests(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.path = Path(tmp.name) / "timings.json"
        popen = patch.object(subprocess, "Popen")
        self.popen = popen.start()
        self.addCleanup(popen.stop)
        self.process = self.popen.return_value.__enter__.return_value
        self.process.wait.return_value = 0

    def events(self, *events):
        self.process.stdout = io.BytesIO("".join(json.dumps(e) + "\n" for e in events).encode())

    def report(self):
        return json.loads(self.path.read_text(encoding="utf-8"))

    def test_invalid_report_path_fails_before_launching_go(self):
        self.path.write_text("previous", encoding="utf-8")
        with patch.object(race_ci, "run_lane") as launch:
            with self.assertRaises(FileExistsError):
                race_ci.run("full", self.path)
            with self.assertRaises(FileNotFoundError):
                race_ci.run("full", self.path.parent / "missing" / "result.json")
            launch.assert_not_called()
        self.assertEqual(self.path.read_text(encoding="utf-8"), "previous")

    def test_pr_summary_success_escapes_names_and_records_slowest_tests(self):
        summary = self.path.with_name("summary.md")
        package = "panel/[pkg](example.invalid)@team"
        malicious = "Test<script>`Code`[docs](example.invalid)![pic](image.png)@octo|Bad\nName"
        self.events(
            {"Action": "output", "Package": package, "Output": "private logs"},
            {"Action": "pass", "Package": package, "Test": "TestFast", "Elapsed": 0.25},
            {"Action": "pass", "Package": package, "Test": malicious, "Elapsed": 3.5},
            {"Action": "pass", "Package": package, "Elapsed": 4.25},
        )
        env = {"CI_RACE_SUMMARY": "1", "GITHUB_EVENT_NAME": "pull_request",
               "GITHUB_STEP_SUMMARY": str(summary), "GITHUB_SHA": "fixture"}
        with patch.object(subprocess, "check_output", side_effect=[package + "\npanel/services\n", "panel/services\n"]), \
             patch.dict("os.environ", env), patch.object(race_ci.time, "monotonic", side_effect=[10, 15]):
            race_ci.run("packages")
        self.assertFalse(self.path.exists())
        text = summary.read_text(encoding="utf-8")
        self.assertIn("### Go race shard: packages", text)
        self.assertIn("| Status | pass |", text)
        self.assertIn("| Revision | fixture |", text)
        self.assertIn("| Elapsed | 5.000s |", text)
        self.assertIn("| Packages | 1 (1 pass, 0 skip, 0 fail, 0 missing/cancelled) |", text)
        self.assertIn("| Top-level tests | 2 (2 pass, 0 skip, 0 fail, 0 missing/cancelled) |", text)
        self.assertIn("panel/\\[pkg\\]\\(example.invalid\\)&#64;team", text)
        self.assertIn("Test&lt;script&gt;\\`Code\\`\\[docs\\]\\(example.invalid\\)"
                      "\\!\\[pic\\]\\(image.png\\)&#64;octo&#124;Bad<br>Name", text)
        self.assertLess(text.index("Test&lt;script&gt;"), text.index("TestFast"))
        self.assertNotIn("<script>", text)
        self.assertNotIn("[docs](example.invalid)", text)
        self.assertNotIn("![pic](image.png)", text)
        self.assertNotIn("@octo", text)
        self.assertNotIn("private logs", text)

    def test_pr_summary_writer_errors_do_not_affect_success(self):
        self.events(
            {"Action": "pass", "Package": "panel/a", "Test": "TestA", "Elapsed": 1},
            {"Action": "pass", "Package": "panel/a", "Elapsed": 2},
        )
        env = {"CI_RACE_SUMMARY": "1", "GITHUB_EVENT_NAME": "pull_request",
               "GITHUB_STEP_SUMMARY": str(self.path.with_name("summary.md"))}
        with patch.object(subprocess, "check_output", side_effect=["panel/a\npanel/services\n", "panel/services\n"]), \
             patch.dict("os.environ", env), patch.object(race_ci, "write_step_summary", side_effect=OSError):
            race_ci.run("packages")

    def test_pr_summary_failure_keeps_exit_status_and_omits_raw_logs(self):
        summary = self.path.with_name("summary.md")
        self.events(
            {"Action": "output", "Package": "panel/a", "Output": "race diagnostic\n"},
            {"Action": "fail", "Package": "panel/a", "Test": "TestFail", "Elapsed": 1.5},
            {"Action": "fail", "Package": "panel/a", "Elapsed": 2},
        )
        self.process.wait.return_value = self.process.returncode = 7
        env = {"CI_RACE_SUMMARY": "1", "GITHUB_EVENT_NAME": "pull_request",
               "GITHUB_STEP_SUMMARY": str(summary)}
        with patch.object(subprocess, "check_output", side_effect=["panel/a\npanel/services\n", "panel/services\n"]), \
             patch.dict("os.environ", env), patch("sys.stdout", new_callable=io.StringIO) as log, \
             self.assertRaises(subprocess.CalledProcessError) as failure:
            def wait():
                self.assertIn("race diagnostic", log.getvalue())
                return 7
            self.process.wait.side_effect = wait
            race_ci.run("packages")
        self.assertEqual(failure.exception.returncode, 7)
        text = summary.read_text(encoding="utf-8")
        self.assertIn("| Status | fail |", text)
        self.assertIn("| Packages | 1 (0 pass, 0 skip, 1 fail, 0 missing/cancelled) |", text)
        self.assertIn("| Top-level tests | 1 (0 pass, 0 skip, 1 fail, 0 missing/cancelled) |", text)
        self.assertIn("TestFail", text)
        self.assertNotIn("race diagnostic", text)

    def test_pr_summary_bad_evidence_does_not_change_command_status(self):
        summary = self.path.with_name("summary.md")
        for code in (0, 7):
            self.process.stdout = io.BytesIO(b"not-json\n{}\n")
            self.process.wait.return_value = self.process.returncode = code
            with patch.object(subprocess, "check_output", side_effect=["a\ns\n", "s\n"]), \
                 patch.dict("os.environ", CI_RACE_SUMMARY="1", GITHUB_EVENT_NAME="pull_request",
                            GITHUB_STEP_SUMMARY=str(summary)):
                if not code:
                    race_ci.run("packages")
                    self.assertIn("incomplete evidence", summary.read_text(encoding="utf-8"))
                else:
                    with self.assertRaises(subprocess.CalledProcessError) as failure:
                        race_ci.run("packages")
                    self.assertEqual(failure.exception.returncode, code)

    def test_pr_summary_missing_terminals_do_not_fail_successful_child(self):
        summary = self.path.with_name("summary.md")
        service = "internal/rpc/services"
        self.events({"Action": "pass", "Package": service, "Elapsed": 2})
        env = {"CI_RACE_SUMMARY": "1", "GITHUB_EVENT_NAME": "pull_request",
               "GITHUB_STEP_SUMMARY": str(summary)}
        with patch.object(subprocess, "run") as compile_cmd, \
             patch.object(subprocess, "check_output", side_effect=["TestA\nTestB\n"]), \
             patch.dict("os.environ", env), patch.object(race_ci.time, "monotonic", side_effect=[1, 2, 3, 4]):
            race_ci.run("services-1")
        compile_cmd.assert_called_once()
        text = summary.read_text(encoding="utf-8")
        self.assertIn("| Status | incomplete evidence |", text)
        self.assertIn("| Packages | 1 (1 pass, 0 skip, 0 fail, 0 missing/cancelled) |", text)
        self.assertIn("| Top-level tests | 1 (0 pass, 0 skip, 0 fail, 1 missing/cancelled) |", text)

    def test_explicit_timings_do_not_append_pr_step_summary(self):
        summary = self.path.with_name("summary.md")
        self.events(
            {"Action": "pass", "Package": "panel/a", "Test": "TestA", "Elapsed": 1},
            {"Action": "pass", "Package": "panel/a", "Elapsed": 2},
        )
        env = {"CI_RACE_SUMMARY": "1", "GITHUB_EVENT_NAME": "pull_request",
               "GITHUB_STEP_SUMMARY": str(summary)}
        with patch.object(subprocess, "check_output", side_effect=["panel/a\npanel/services\n", "panel/services\n"]), \
             patch.dict("os.environ", env):
            race_ci.run("packages", self.path)
        self.assertTrue(self.path.is_file())
        self.assertFalse(summary.exists())

    def test_full_lane_ignores_pr_summary_environment_to_keep_main_command_unchanged(self):
        env = {"CI_RACE_SUMMARY": "1", "GITHUB_EVENT_NAME": "pull_request",
               "GITHUB_STEP_SUMMARY": str(self.path.with_name("summary.md"))}
        with patch.object(subprocess, "run") as command, patch.dict("os.environ", env):
            race_ci.run("full")
        command.assert_called_once_with(["go", "test", "-race", "-timeout", "35m", "-count=1",
                                         *race_ci.PACKAGE_PATTERNS], check=True)
        self.popen.assert_not_called()

    def test_full_uses_go_package_totals_not_nested_or_concurrent_test_sums(self):
        self.events(
            {"Action": "output", "Package": "panel/a", "Output": "private logs"},
            {"Action": "build-output", "Output": "private build logs"},
            {"Action": "pass", "Package": "panel/a", "Test": "TestA/child", "Elapsed": 3},
            {"Action": "pass", "Package": "panel/b", "Test": "TestA", "Elapsed": 0},
            {"Action": "pass", "Package": "panel/a", "Test": "TestA", "Elapsed": 4},
            {"Action": "pass", "Package": "panel/a", "Test": "TestB", "Elapsed": 4},
            {"Action": "pass", "Package": "panel/b", "Elapsed": 1},
            {"Action": "pass", "Package": "panel/a", "Elapsed": 5.125},
        )
        with patch.object(subprocess, "check_output", return_value="panel/a\npanel/b\n"), \
             patch.dict("os.environ", GITHUB_SHA="fixture"):
            race_ci.run("full", self.path)
        self.popen.assert_called_once_with(
            ["go", "test", "-json", *race_ci.TEST_FLAGS, *race_ci.PACKAGE_PATTERNS],
            cwd=None, stdout=subprocess.PIPE)
        report = self.report()
        self.assertEqual(report["revision"], "fixture")
        self.assertEqual(report["status"], "pass")
        self.assertEqual(report["compile_seconds"], "unknown")
        self.assertNotIn("private", json.dumps(report))
        a, b = report["packages"]["panel/a"], report["packages"]["panel/b"]
        self.assertEqual(a["seconds"], 5.125)
        self.assertEqual(set(a["tests"]), {"TestA", "TestB"})
        self.assertEqual(a["tests"]["TestA"]["seconds"], 4)
        self.assertEqual(b["tests"]["TestA"]["seconds"], 0)

    def test_packages_failure_retains_partial_timings_and_unknowns(self):
        self.events(
            {"Action": "build-output", "Output": "compiler diagnostic\n"},
            {"Action": "output", "Package": "panel/a", "Output": "race diagnostic\n"},
            {"Action": "run", "Package": "panel/a", "Test": "TestInterrupted"},
            {"Action": "fail", "Package": "panel/a", "Test": "TestFail", "Elapsed": 1.5},
            {"Action": "fail", "Package": "panel/a"},
        )
        self.process.wait.return_value = self.process.returncode = 2
        listing = "panel/a\npanel/services\npanel/services/sub\n"
        with patch.object(subprocess, "check_output", side_effect=[listing, "panel/services\n"]), \
             patch("sys.stdout", new_callable=io.StringIO) as console, \
             self.assertRaises(subprocess.CalledProcessError) as failure:
            race_ci.run("packages", self.path)
        self.assertEqual(console.getvalue(), "compiler diagnostic\nrace diagnostic\n")
        self.assertNotIn("diagnostic", self.path.read_text(encoding="utf-8"))
        self.assertEqual(failure.exception.returncode, 2)
        self.assertEqual(failure.exception.cmd, ["go", "test", "-json", *race_ci.TEST_FLAGS,
                                                "panel/a", "panel/services/sub"])
        report = self.report()
        self.assertEqual(report["status"], "fail")
        self.assertEqual(set(report["packages"]), {"panel/a", "panel/services/sub"})
        self.assertEqual(report["packages"]["panel/services/sub"]["seconds"], "unknown")
        a = report["packages"]["panel/a"]
        self.assertEqual(a["seconds"], "unknown")
        self.assertEqual(a["tests"]["TestInterrupted"]["seconds"], "unknown")
        self.assertEqual(a["tests"]["TestFail"], {"status": "fail", "seconds": 1.5})

    def test_services_observe_original_selection_and_isolate_compile_time(self):
        service = "panel/internal/rpc/services"
        inventory = "TestB\nBenchmarkLoad\nTestA\nFuzzRead\nExample\n"
        self.events(
            {"Action": "pass", "Package": service, "Test": "FuzzRead/seed#0", "Elapsed": 1},
            {"Action": "skip", "Package": service, "Test": "FuzzRead"},
            {"Action": "pass", "Package": service, "Test": "TestB", "Elapsed": 0.25},
            {"Action": "pass", "Package": service, "Elapsed": 3.25},
        )
        with patch.object(subprocess, "run") as compile_cmd, \
             patch.object(subprocess, "check_output", side_effect=[inventory, service + "\n"]), \
             patch.object(race_ci.time, "monotonic", side_effect=[1, 2, 7, 12]):
            race_ci.run("services-2", self.path)
        binary = Path(compile_cmd.call_args.args[0][5])
        compile_cmd.assert_called_once_with(["go", "test", "-race", "-c", "-o", str(binary),
                                             race_ci.SERVICE], check=True)
        self.popen.assert_called_once_with(
            ["go", "tool", "test2json", "-t", "-p", service, binary, "-test.run", "^(FuzzRead|TestB)$",
             "-test.timeout", "35m", "-test.count=1", "-test.paniconexit0", "-test.v=test2json"],
            cwd=race_ci.SERVICE, stdout=subprocess.PIPE)
        report = self.report()
        self.assertEqual(report["lane_seconds"], 11)
        self.assertEqual(report["compile_seconds"], 5)
        self.assertEqual(report["compiled_inventory"], sorted(inventory.splitlines()))
        self.assertEqual(report["selected"], ["FuzzRead", "TestB"])
        package = report["packages"][service]
        self.assertEqual(package["seconds"], 3.25)
        self.assertEqual(package["tests"], {
            "FuzzRead": {"status": "skip", "seconds": "unknown"},
            "TestB": {"status": "pass", "seconds": 0.25},
        })

    def test_services_event_mismatch_fails_even_on_zero_exit_and_keeps_report(self):
        service = "panel/internal/rpc/services"
        passed = {"Action": "pass", "Package": service, "Test": "TestA", "Elapsed": 1}
        for events, message in (
            ([], "1 missing terminal"),
            ([{"Action": "run", "Package": service, "Test": "TestA"}], "1 missing terminal"),
            ([passed, {**passed, "Test": "TestB"}], "1 unexpected"),
        ):
            with self.subTest(events=events), patch.object(subprocess, "run"), \
                 patch.object(subprocess, "check_output", side_effect=["TestA\nTestB\n", service]):
                self.events(*events, {"Action": "pass", "Package": service, "Elapsed": 2})
                with self.assertRaisesRegex(ValueError, message):
                    race_ci.run("services-1", self.path)
                report = self.report()
                self.path.unlink()
                self.assertEqual(report["status"], "fail")
                self.assertEqual(report["selected"], ["TestA"])
                package = report["packages"][service]
                self.assertEqual(package["seconds"], 2)
                if "missing" in message:
                    self.assertEqual(package["tests"]["TestA"]["status"], "unknown")
                else:
                    self.assertEqual(package["tests"]["TestB"]["status"], "pass")

    def test_split_cli_uses_full_path_weights_and_requires_pass_or_skip_without_report(self):
        package = "panel/rpc"
        snapshot = self.path.with_name("weights.json")
        snapshot.write_text(json.dumps({package: {"TestB": 7.5, "TestA": 1, "TestC": 2}}), encoding="utf-8")
        event = {"Action": "skip", "Package": package, "Test": "TestB"}
        with patch.object(race_ci, "SNAPSHOT", snapshot), patch.object(subprocess, "run"), \
             patch.object(subprocess, "check_output") as listing:
            for events in ([event], [], [event, event], [{**event, "Action": "fail"}],
                           [{**event, "Test": "TestB/child"}], [event, {**event, "Test": "TestC"}]):
                listing.side_effect = [package, package, "TestA\nTestB\nTestC"]
                self.events(*events, {"Action": "pass", "Package": package, "Elapsed": 1})
                args = ["race_ci.py", "split", "rpc", "1", "2"]
                with self.subTest(events=events):
                    if events == [event]:
                        with patch("sys.argv", args + ["--timings", str(self.path)]):
                            race_ci.main()
                        self.assertEqual(self.report()["selected"], ["TestB"])
                        self.assertEqual(self.report()["status"], "pass")
                    else:
                        with patch("sys.argv", args), self.assertRaises(ValueError):
                            race_ci.main()

    def test_split_propagates_failed_discovery_compile_listing_and_execution(self):
        failure = subprocess.CalledProcessError(1, "go")
        self.process.wait.return_value = self.process.returncode = 1
        package = "panel/rpc"
        for outputs, compile_error in (([failure], None), ([package, package], failure),
                                       ([package, package, failure], None),
                                       ([package, package, "TestA\nTestB"], None)):
            with self.subTest(outputs=outputs), patch.object(subprocess, "check_output", side_effect=outputs), \
                 patch.object(subprocess, "run", side_effect=compile_error):
                self.events({"Action": "pass", "Package": package, "Test": "TestA"})
                with self.assertRaises(subprocess.CalledProcessError):
                    race_ci.run("split", target="rpc", index=1, count=2)
