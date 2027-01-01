# SPDX-License-Identifier: MPL-2.0
import io
import json
from pathlib import Path
import subprocess
import tempfile
import unittest
from unittest.mock import patch

from scripts import race_ci
from scripts.race_matrix import race_matrix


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
        listing = "panel/internal/rpc\npanel/internal/rpc/services\npanel/internal/rpc/services/sub\n"
        with patch.object(subprocess, "check_output",
                          side_effect=[listing, "panel/internal/rpc/services\n"]) as list_cmd, \
             patch.object(subprocess, "run") as command:
            race_ci.run("packages")
            discovery = list_cmd.call_args_list[0].args[0]
            self.assertEqual(discovery, ["go", "list", "-race", *race_ci.PACKAGE_PATTERNS])
            # The mocked listing must not hide a selector that drops moved RPC tests.
            self.assertIn("./internal/rpc/...", discovery)
            command.assert_called_once_with(["go", "test", "-race", "-timeout", "35m", "-count=1",
                                             "panel/internal/rpc", "panel/internal/rpc/services/sub"], check=True)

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
