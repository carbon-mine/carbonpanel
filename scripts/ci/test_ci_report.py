# SPDX-License-Identifier: MPL-2.0
from datetime import datetime, timedelta, timezone
import json
from pathlib import Path
import tempfile
import unittest
from unittest.mock import patch

from . import ci_report


BASE = datetime(2025, 1, 1, tzinfo=timezone.utc)
RACE_SHARDS = [
    "Race / Packages · 1 of 1",
    "Race / Services · 1 of 2",
    "Race / Services · 2 of 2",
]


def iso(offset_seconds):
    return (BASE + timedelta(seconds=offset_seconds)).isoformat().replace("+00:00", "Z")


def context(**overrides):
    values = {
        "api_url": "https://api.github.test",
        "server_url": "https://github.test",
        "repository": "carbon-mine/carbonpanel",
        "run_id": "53296643957",
        "run_attempt": "1",
        "event_name": "pull_request",
        "presentation_only": "false",
        "frontend_scope": "full",
        "scope_result": "success",
        "gate_result": "success",
    }
    values.update(overrides)
    return ci_report.RunContext(**values)


def job(name, job_id, *, duration=60, conclusion="success", status="completed", attempt="1", labels=None, start=0):
    data = {
        "name": name,
        "id": job_id,
        "status": status,
        "conclusion": conclusion,
        "run_attempt": int(attempt),
        "labels": labels or ["ubuntu-latest"],
    }
    if duration is not None:
        data["started_at"] = iso(start)
        data["completed_at"] = iso(start + duration)
    return data


def skipped_job(name, job_id, *, attempt="1"):
    return {
        "name": name,
        "id": job_id,
        "status": "completed",
        "conclusion": "skipped",
        "run_attempt": int(attempt),
        "labels": ["ubuntu-latest"],
    }


def current_expected_names(race_names=None, run_context=None):
    observed = list(race_names or [])
    return [expected.name for expected in ci_report.expected_jobs(run_context or context(), observed)]


class CIReportTest(unittest.TestCase):
    def test_known_run_shape_excludes_reporter_and_sums_attempt_jobs(self):
        names = current_expected_names(RACE_SHARDS)
        durations = [178] + [170] * 18 + [1706]
        jobs = [job(name, 1000 + index, duration=durations[index]) for index, name in enumerate(names)]
        jobs.append(job(ci_report.REPORT_JOB_NAME, 9000, duration=9999, conclusion="failure"))
        report = ci_report.build_report(jobs, context(), BASE)
        rendered = ci_report.render_report(report)

        self.assertEqual(report.expected_count, 20)
        self.assertEqual(report.observed_expected_count, 20)
        self.assertEqual(report.passed, 20)
        self.assertEqual(report.failures, 0)
        self.assertEqual(report.gate_elapsed_seconds, 1706)
        self.assertEqual(report.total_job_seconds, 4944)
        self.assertIn("Jobs observed: `20/20`", rendered)
        self.assertIn("Gate elapsed: `28m 26s`", rendered)
        self.assertIn("`4,944` job-seconds", rendered)
        self.assertIn("observed timed jobs only", rendered)
        self.assertNotIn(ci_report.REPORT_JOB_NAME, rendered)

    def test_approved_presentation_skips_require_successful_gate_authority(self):
        presentation_context = context(presentation_only="true")
        names = current_expected_names(RACE_SHARDS, presentation_context)
        raw = []
        skipped = {"Windows / Compilation", "Windows / Runtime", *RACE_SHARDS}
        for index, name in enumerate(names):
            raw.append(skipped_job(name, 2000 + index) if name in skipped else job(name, 2000 + index))

        approved = ci_report.build_report(raw, presentation_context)
        self.assertEqual(approved.approved_skips, 5)
        self.assertEqual(approved.unknown, 0)
        rendered = ci_report.render_report(approved)
        self.assertIn("Approved skips: `5`", rendered)
        self.assertIn("Estimated avoided compute:", rendered)
        self.assertNotIn("Estimated avoided compute: `unknown`", rendered)

        collapsed_names = current_expected_names([ci_report.FULL_RACE_JOB_NAME], presentation_context)
        collapsed_skips = {"Windows / Compilation", "Windows / Runtime", ci_report.FULL_RACE_JOB_NAME}
        collapsed_raw = [
            skipped_job(name, 2500 + index) if name in collapsed_skips else job(name, 2500 + index)
            for index, name in enumerate(collapsed_names)
        ]
        collapsed = ci_report.build_report(collapsed_raw, presentation_context)
        self.assertEqual(collapsed.approved_skips, 3)
        self.assertEqual(collapsed.unknown, 0)

        not_authorized = ci_report.build_report(raw, context(presentation_only="true", gate_result="failure"))
        self.assertEqual(not_authorized.approved_skips, 0)
        self.assertEqual(not_authorized.unknown, 5)
        self.assertIn("unapproved skip", ci_report.render_report(not_authorized))

    def test_skipped_unexpanded_matrix_uses_exact_workflow_expression(self):
        workflow = (Path(__file__).resolve().parents[2] / ".github/workflows/ci.yml").read_text(encoding="utf-8")
        expression = ci_report.RACE_EXPRESSION
        self.assertIn("name: ${{ " + expression + " }}", workflow)
        for scope in (context(event_name="merge_group"), context(presentation_only="true")):
            for raw_name in (expression, "${{ " + expression + " }}"):
                report = ci_report.build_report([skipped_job(raw_name, 2)], scope)
                self.assertEqual(report.approved_skips, 1)
                self.assertFalse(report.unexpected_jobs)
            self.assertEqual(ci_report.build_report([skipped_job(expression + "!", 1)], scope).approved_skips, 0)

    def test_browser_pilot_approves_only_browser_skips(self):
        names = current_expected_names()
        raw = []
        skipped = {
            "Browser / Accessibility, World View, OIDC & Recovery",
            "Browser / Firefox & WebKit",
            "Windows / Runtime",
        }
        for index, name in enumerate(names):
            raw.append(skipped_job(name, 3000 + index) if name in skipped else job(name, 3000 + index))

        report = ci_report.build_report(raw, context(frontend_scope="browsers"))
        rendered = ci_report.render_report(report)
        self.assertEqual(report.approved_skips, 2)
        self.assertEqual(report.unknown, 1)
        self.assertIn("Windows / Runtime", rendered)
        self.assertIn("unapproved skip", rendered)

    def test_partial_rerun_marks_missing_prior_jobs_unknown_and_escapes_names(self):
        raw = [
            job("Backend / Unit & Integration Tests", 4101, conclusion="failure", attempt="2"),
            job("CI / Change Scope", 4102, status="in_progress", conclusion=None, attempt="2"),
            job("Browser / Firefox & WebKit", 4103, conclusion="cancelled", attempt="2"),
            job("Documentation / Landing Page", 4104, duration=None, attempt="2"),
            job("Race / Packages · 1 of 1", 4105, conclusion="failure", attempt="2"),
            job("Unexpected | <script>", 4106, conclusion="failure", attempt="2"),
            job("Frontend / Quality & Build", 4999, attempt="1"),
            job(ci_report.REPORT_JOB_NAME, 4998, conclusion="failure", attempt="2"),
        ]
        report = ci_report.build_report(raw, context(run_attempt="2"))
        rendered = ci_report.render_report(report)

        self.assertEqual(report.failures, 2)
        self.assertEqual(report.cancellations, 1)
        self.assertGreater(report.unknown, 10)
        self.assertIn("missing from attempt 2; prior attempts are not reused", rendered)
        self.assertIn("/actions/runs/53296643957/job/4101", rendered)
        self.assertIn("timing unavailable", rendered)
        self.assertNotIn("Frontend / Quality & Build: success", rendered)
        self.assertNotIn("<script>", rendered)
        self.assertIn("Unexpected \\| &lt;script&gt;", rendered)

    def test_ambiguous_records_and_untrusted_markdown_do_not_supply_evidence(self):
        jobs = [job(name, i) for i, name in enumerate(current_expected_names())]
        jobs.extend([job(ci_report.GATE_JOB_NAME, 100, conclusion="failure"),
                     job("![spoof](https://example.invalid) @everyone", 101)])
        jobs[0]["completed_at"] = iso(-1)
        report = ci_report.build_report(jobs, context(), BASE)
        self.assertIsNone(report.gate_elapsed_seconds)
        self.assertIsNone(report.suites[0].wall_seconds)
        self.assertEqual(report.unknown, 1)
        self.assertEqual(report.timed_jobs, 18)
        rendered = ci_report.render_report(report)
        self.assertIn("duplicate job name", rendered)
        self.assertNotIn("![spoof]", rendered)
        self.assertNotIn("@everyone", rendered)
        self.assertIn("| ubuntu-latest | 18 | 18.00 | 1,080 |", rendered)

    def test_queue_skips_and_stale_pilot(self):
        queue = context(event_name="merge_group")
        for name in ci_report.PLATFORM_JOBS | ci_report.BROWSER_JOBS:
            self.assertTrue(ci_report.is_approved_skip(name, queue))
        stale = context(run_attempt="2", frontend_scope="browsers")
        self.assertFalse(ci_report.is_approved_skip("Browser / Firefox & WebKit", stale))

    def test_fetch_attempt_jobs_uses_attempt_endpoint_and_paginates(self):
        calls = []
        pages = [
            ({"jobs": [job("CI / Change Scope", 1)]}, '<https://api.github.test/next>; rel="next"'),
            ({"jobs": [job("Merge Queue Gate", 2)]}, None),
        ]

        class Response:
            def __init__(self, payload, link):
                self.payload = payload
                self.headers = {"Link": link} if link else {}

            def __enter__(self):
                return self

            def __exit__(self, *_):
                return False

            def read(self):
                return json.dumps(self.payload).encode("utf-8")

        def fake_urlopen(request, timeout):
            calls.append((request.full_url, dict(request.header_items()), timeout))
            payload, link = pages.pop(0)
            return Response(payload, link)

        with patch("scripts.ci.ci_report.urlopen", fake_urlopen):
            jobs = ci_report.fetch_attempt_jobs("https://api.github.test", "owner/repo", "123", "3")

        self.assertEqual([item["name"] for item in jobs], ["CI / Change Scope", "Merge Queue Gate"])
        self.assertEqual(len(calls), 2)
        self.assertIn("/repos/owner/repo/actions/runs/123/attempts/3/jobs?", calls[0][0])
        self.assertIn("page=1", calls[0][0])
        self.assertIn("page=2", calls[1][0])
        self.assertTrue(all("Authorization" not in headers for _, headers, _ in calls))
        self.assertEqual(calls[0][2], 30)

    def test_main_writes_error_summary_without_failing_optional_reporter(self):
        with tempfile.TemporaryDirectory() as directory:
            summary = Path(directory) / "summary.md"
            env = {"GITHUB_STEP_SUMMARY": str(summary)}
            with patch.dict("os.environ", env, clear=True):
                self.assertEqual(ci_report.main(), 0)
            contents = summary.read_text(encoding="utf-8")
        self.assertIn("Reporter could not collect", contents)
        self.assertIn("merge gate remains the authority", contents)
        self.assertIn("GITHUB_RUN_ID", contents)


if __name__ == "__main__":
    unittest.main()
