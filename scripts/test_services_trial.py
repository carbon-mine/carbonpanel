# SPDX-License-Identifier: MPL-2.0
from pathlib import Path
import unittest
from unittest.mock import patch

from scripts import race_ci
from scripts.race_matrix import race_matrix
from scripts.services_trial import matrix


class ServicesTrialTests(unittest.TestCase):
    trial = dict(GITHUB_EVENT_NAME="pull_request", GITHUB_HEAD_REF="ci/oss-597-services-experiment",
                 GITHUB_BASE_REF="ci/oss-595-package-experiment", GITHUB_RUN_ATTEMPT="1")

    def test_no_changes_outside_the_experiment(self):
        for override in (dict(GITHUB_EVENT_NAME="push"), dict(GITHUB_EVENT_NAME="merge_group"),
                         dict(GITHUB_HEAD_REF="topic"), dict(GITHUB_BASE_REF="main"),
                         dict(GITHUB_RUN_ATTEMPT="0"), dict(GITHUB_RUN_ATTEMPT="13")):
            with self.subTest(override=override):
                self.assertEqual(matrix({**self.trial, **override}), race_matrix())

    def test_attempt_order_and_fixed_package_lanes(self):
        for attempt, variant in enumerate("ABCCBABACABC", 1):
            with self.subTest(attempt=attempt):
                rows = matrix(dict(self.trial, GITHUB_RUN_ATTEMPT=str(attempt)))
                count = 3 if variant == "C" else 2
                args = ["packages-1 --count 2 --parallel 2", "packages-2 --count 2 --parallel 2"]
                args += (["services-1", "services-2"] if variant == "A" else
                         [f"split services {i} {count}" for i in range(1, count + 1)])
                self.assertEqual(rows, [dict(row, trial=True, args=command) for row, command in
                                        zip(race_matrix(2, count), args, strict=True)])

    def test_trial_commands_parse_with_timing_path_keyed_by_matrix_lane(self):
        for attempt in (1, 2, 3):
            for row in matrix(dict(self.trial, GITHUB_RUN_ATTEMPT=str(attempt))):
                lane = row["lane"]
                path = Path(f"race-{lane}.json")
                argv = ["race_ci.py", *row["args"].split(), "--timings", str(path)]
                with self.subTest(argv=argv), patch("sys.argv", argv), patch.object(race_ci, "run") as run:
                    race_ci.main()
                    if lane.startswith("packages-"):
                        run.assert_called_once_with(lane=lane, count=2, parallel=2, timings=path)
                    elif attempt == 1:
                        run.assert_called_once_with(lane=lane, timings=path)
                    else:
                        run.assert_called_once_with(lane="split", target="services", index=row["index"],
                                                    count=row["total"], timings=path)
