# SPDX-License-Identifier: MPL-2.0
# This Source Code Form is subject to the terms of the Mozilla Public
# License, v. 2.0. If a copy of the MPL was not distributed with this
# file, You can obtain one at https://mozilla.org/MPL/2.0/.

import json
import unittest

from scripts.ci_runner_fallback import handle_fallback


class CiRunnerFallbackTests(unittest.TestCase):
    def test_reruns_when_blacksmith_labeled_job_fails_before_start(self) -> None:
        calls: list[list[str]] = []

        def fake_gh(args: list[str]) -> str:
            calls.append(args)
            if "jobs" in args[-1]:
                return json.dumps([
                    {
                        "jobs": [
                            {
                                "id": 101,
                                "name": "Backend Test Suite",
                                "conclusion": "failure",
                                "runner_id": 0,
                                "runner_name": "",
                                "labels": ["blacksmith-4vcpu-ubuntu-2404"],
                                "steps": [],
                            },
                            {
                                "id": 102,
                                "name": "Merge Queue Gate",
                                "conclusion": "failure",
                                "runner_id": 55,
                                "runner_name": "GitHub Actions 1",
                                "labels": ["ubuntu-latest"],
                                "steps": [{"name": "Require every applicable CI result"}],
                            },
                        ]
                    }
                ])
            return ""

        self.assertTrue(handle_fallback("carbon-mine/carbonpanel", 42, 1, fake_gh))
        self.assertEqual(
            calls[-1],
            ["api", "--method", "POST", "repos/carbon-mine/carbonpanel/actions/runs/42/rerun-failed-jobs"],
        )

    def test_reruns_when_annotation_reports_spend_limit_without_blacksmith_label(self) -> None:
        calls: list[list[str]] = []

        def fake_gh(args: list[str]) -> str:
            calls.append(args)
            if "jobs" in args[-1]:
                return json.dumps([
                    {
                        "jobs": [
                            {
                                "id": 201,
                                "name": "Go Race Detector / packages",
                                "conclusion": "failure",
                                "runner_id": None,
                                "runner_name": None,
                                "labels": [],
                                "steps": [],
                            }
                        ]
                    }
                ])
            if "annotations" in args[-1]:
                return json.dumps([[{"title": "Not run", "message": "Not run: spend limit reached"}]])
            return ""

        self.assertTrue(handle_fallback("carbon-mine/carbonpanel", 99, 1, fake_gh))
        self.assertEqual(len(calls), 3)
        self.assertTrue(calls[-1][-1].endswith("/runs/99/rerun-failed-jobs"))

    def test_skips_real_test_failure_on_blacksmith_runner(self) -> None:
        calls: list[list[str]] = []

        def fake_gh(args: list[str]) -> str:
            calls.append(args)
            return json.dumps([
                {
                    "jobs": [
                        {
                            "id": 301,
                            "name": "Backend Test Suite",
                            "conclusion": "failure",
                            "runner_id": 8888,
                            "runner_name": "blacksmith-runner-abc",
                            "labels": ["blacksmith-4vcpu-ubuntu-2404"],
                            "steps": [{"name": "Run tests", "conclusion": "failure"}],
                        }
                    ]
                }
            ])

        self.assertFalse(handle_fallback("carbon-mine/carbonpanel", 55, 1, fake_gh))
        self.assertEqual(len(calls), 1)

    def test_skips_unrelated_github_hosted_prestart_failure(self) -> None:
        calls: list[list[str]] = []

        def fake_gh(args: list[str]) -> str:
            calls.append(args)
            if "jobs" in args[-1]:
                return json.dumps([
                    {
                        "jobs": [
                            {
                                "id": 401,
                                "name": "Backend Lint & Vet",
                                "conclusion": "failure",
                                "runner_id": 0,
                                "runner_name": "",
                                "labels": ["ubuntu-latest"],
                                "steps": [],
                            }
                        ]
                    }
                ])
            if "annotations" in args[-1]:
                return json.dumps([[{"title": "Runner", "message": "The job was not started."}]])
            return ""

        self.assertFalse(handle_fallback("carbon-mine/carbonpanel", 56, 1, fake_gh))
        self.assertEqual(len(calls), 2)

    def test_never_retries_after_first_attempt(self) -> None:
        called = False

        def fake_gh(args: list[str]) -> str:
            nonlocal called
            called = True
            return ""

        self.assertFalse(handle_fallback("carbon-mine/carbonpanel", 57, 2, fake_gh))
        self.assertFalse(called)

    def test_handles_paginated_jobs_payload(self) -> None:
        calls: list[list[str]] = []

        def fake_gh(args: list[str]) -> str:
            calls.append(args)
            if "jobs" in args[-1]:
                return json.dumps([
                    {
                        "jobs": [
                            {
                                "id": 501,
                                "name": "Backend Lint & Vet",
                                "conclusion": "success",
                                "runner_id": 12,
                                "runner_name": "GitHub Actions 1",
                                "labels": ["ubuntu-latest"],
                                "steps": [{"name": "Lint"}],
                            }
                        ]
                    },
                    {
                        "jobs": [
                            {
                                "id": 502,
                                "name": "Build panel image",
                                "conclusion": "failure",
                                "runner_id": 0,
                                "runner_name": "",
                                "labels": ["blacksmith-4vcpu-ubuntu-2404"],
                                "steps": [],
                            }
                        ]
                    },
                ])
            return ""

        self.assertTrue(handle_fallback("carbon-mine/carbonpanel", 58, 1, fake_gh))
        self.assertEqual(len(calls), 2)

    def test_rejects_invalid_repo_or_run_id(self) -> None:
        with self.assertRaises(ValueError):
            handle_fallback("not-a-repo", 10, 1, lambda _: "")
        with self.assertRaises(ValueError):
            handle_fallback("carbon-mine/carbonpanel", 0, 1, lambda _: "")


if __name__ == "__main__":
    unittest.main()
