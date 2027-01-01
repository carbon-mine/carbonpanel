# SPDX-License-Identifier: MPL-2.0
from pathlib import Path
import subprocess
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
