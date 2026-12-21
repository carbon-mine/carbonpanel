# SPDX-License-Identifier: MPL-2.0
from copy import deepcopy
import io
import json
import subprocess
import unittest
from unittest.mock import patch

from scripts import contributor_review as review


def metadata(association="MEMBER", count=1):
    return {"head": {"sha": "c" * 40}, "base": {"sha": "d" * 40}, "state": "open",
            "draft": False, "changed_files": count, "labels": [],
            "author_association": association, "user": {"type": "User", "id": 100}}


class ContributorReviewTests(unittest.TestCase):
    def classify(self, pr, files, *, after=None, accepted=None, expected_head=None):
        def read(path, *, pages=False):
            return self.responses.pop(0)
        self.responses = [pr, files, after or pr]
        result = review.inspect("example/panel", 12, accepted, api=read, expected_head=expected_head)
        self.assertFalse(self.responses)
        return result

    def test_github_api_is_read_only_and_flattens_pages(self):
        responses = subprocess.CompletedProcess([], 0, stdout=b'[[{"number":1}],[{"number":2}]]')
        with patch.object(subprocess, "run", return_value=responses) as run:
            result = review.read_api("repos/example/panel/pulls?state=open", pages=True)
        self.assertEqual(result, [{"number": 1}, {"number": 2}])
        run.assert_called_once_with(
            ["gh", "api", "--method", "GET", "--paginate", "--slurp", "repos/example/panel/pulls?state=open"],
            check=True, capture_output=True, timeout=90,
        )

    def test_routine_owner_file_gets_standard_review(self):
        result = self.classify(metadata(), [{"filename": "README.md", "status": "modified"}],
                               expected_head="c" * 40)
        self.assertTrue(result["file_scope_complete"])
        self.assertEqual(result["reasons"], [])
        self.assertEqual(result["file_count"], 1)
        self.assertEqual(result["compare_url"], f"https://github.com/example/panel/compare/{'d' * 40}...{'c' * 40}")

    def test_cli_rejects_stale_head_without_fetching_files(self):
        response = subprocess.CompletedProcess([], 0, stdout=json.dumps(metadata()).encode())
        args = ["contributor_review", "--repo", "example/panel", "--pr", "12",
                "--expected-head", "a" * 40, "--json"]
        with patch("sys.argv", args), patch("sys.stdout", new_callable=io.StringIO) as output:
            with patch.object(subprocess, "run", return_value=response) as run:
                self.assertEqual(review.main(), 1)
        run.assert_called_once_with(
            ["gh", "api", "--method", "GET", "repos/example/panel/pulls/12"],
            check=True, capture_output=True, timeout=90,
        )
        row, = json.loads(output.getvalue())
        self.assertEqual(row["head"], "c" * 40)
        self.assertFalse(row["file_scope_complete"])
        self.assertIsNone(row["compare_url"])
        self.assertEqual(row["reasons"], ["PR head differs from the requested revision"])

    def test_expected_head_requires_single_pr_and_full_sha(self):
        for options in (["--expected-head", "c" * 40], ["--pr", "12", "--expected-head", "c" * 8]):
            with patch("sys.argv", ["contributor_review", *options]), patch("sys.stderr"):
                with self.assertRaises(SystemExit) as error:
                    review.main()
            self.assertEqual(error.exception.code, 2)

    def test_external_exception_is_per_run_and_does_not_bypass_design_review(self):
        for association in ("CONTRIBUTOR", "FIRST_TIME_CONTRIBUTOR", "COLLABORATOR", "NONE"):
            pr = metadata(association)
            files = [{"filename": "README.md", "status": "modified"}]
            self.assertIn("External or unverified contributor", self.classify(pr, files)["reasons"])
            self.assertFalse(self.classify(pr, files, accepted=100)["reasons"])
            changed = [{"filename": "docs/adr/0010-change.md", "status": "added"}]
            self.assertIn("Design, architecture, or contributor policy",
                          self.classify(pr, changed, accepted=100)["reasons"])

    def test_deleted_user_and_bot_are_unverified(self):
        for author in (None, {"id": 100, "type": "Bot"}):
            pr = metadata()
            pr["user"] = author
            self.assertEqual(review.contributor_signal(pr, 100), "External or unverified contributor")

    def test_rename_cannot_hide_old_architecture_path(self):
        renamed = [{"filename": "docs/old.md", "previous_filename": "docs/adr/0010.md",
                    "status": "renamed"}]
        self.assertIn("Design, architecture, or contributor policy",
                      self.classify(metadata(), renamed)["reasons"])

    def test_partial_file_list_and_head_or_base_change_escalate(self):
        files = [{"filename": "README.md", "status": "modified"}]
        row = self.classify(metadata(count=2), files)
        self.assertFalse(row["file_scope_complete"])
        self.assertIn("PR evidence incomplete or changed during inspection", row["reasons"])
        for ref in ("head", "base"):
            after = deepcopy(metadata())
            after[ref]["sha"] = "e" * 40
            row = self.classify(metadata(), files, after=after)
            self.assertFalse(row["file_scope_complete"])
            self.assertIsNone(row["compare_url"])

    def test_missing_rename_metadata_and_api_failure_escalate(self):
        files = [{"filename": "docs/file.md", "status": "renamed"}]
        self.assertFalse(self.classify(metadata(), files)["file_scope_complete"])
        def fail(*args, **kwargs):
            raise subprocess.TimeoutExpired("gh", 90)
        result = review.inspect("example/panel", 4, None, api=fail)
        self.assertFalse(result["file_scope_complete"])
        self.assertTrue(result["reasons"])

    def test_output_contains_no_author_profile_fields(self):
        result = self.classify(metadata("NONE"), [{"filename": "README.md", "status": "modified"}])
        self.assertNotIn("author", result)
        self.assertNotIn("user", result)
        buf = io.StringIO()
        with patch("sys.stdout", buf):
            review.render("example/panel", [result])
        self.assertIn("https://github.com/example/panel/pull/12", buf.getvalue())
        self.assertIn("Owner review", buf.getvalue())
