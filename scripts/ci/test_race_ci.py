# SPDX-License-Identifier: MPL-2.0
from pathlib import Path
import subprocess
import unittest
from unittest.mock import patch

from . import race_ci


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

    def test_transport_selectors_migrate_websocket_and_preserve_existing_packages(self):
        selectors = set(race_ci.PACKAGE_PATTERNS)
        self.assertEqual(len(race_ci.PACKAGE_PATTERNS), len(selectors))
        self.assertNotIn("./internal/ws/", selectors)
        for selector in (
            "./internal/transport/websocket/",
            "./internal/transport/connect/",
            "./internal/transport/connect/nodecontrol/",
            "./internal/transport/http/",
            "./internal/transport/http/frontend/",
        ):
            self.assertIn(selector, selectors)
        for selector in (
            "./internal/rpc/...", "./internal/auth/", "./internal/reconciler/",
            "./internal/scheduler/", "./internal/docker/", "./internal/activity/",
            "./internal/metrics/", "./internal/proxy/", "./internal/db/",
            "./internal/s3/", "./internal/snapshot/", "./internal/module/",
            "./internal/app/panel/...", "./internal/integration/routing/",
            "./internal/platform/logger/", "./internal/operation/", "./internal/worldlib/",
            "./internal/playeradapters/", "./internal/command/", "./internal/serverruntime/",
            "./internal/platform/download/", "./internal/platform/upload/",
        ):
            self.assertIn(selector, selectors)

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
