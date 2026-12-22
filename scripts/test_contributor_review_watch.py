# SPDX-License-Identifier: MPL-2.0
import json
from pathlib import Path
from subprocess import TimeoutExpired
from tempfile import TemporaryDirectory
import unittest
from unittest.mock import patch
from datetime import timedelta

from scripts.contributor_review_watch import (
    disposition, exclusive, main, rabbit_checks, review_outcome, run, stamp,
)


class WatchDecisions(unittest.TestCase):
    now = stamp("2026-12-22T10:00:00Z")
    consumed = stamp("2026-12-22T09:12:00Z")
    key = "a" * 40

    def check(self, conclusion, title, status="completed"):
        return {"id": 11, "head_sha": self.key, "name": "CodeRabbit",
                "app": {"slug": "coderabbitai"}, "status": status,
                "conclusion": conclusion, "output": {"title": title},
                "started_at": "2026-12-22T09:30:00Z",
                "completed_at": "2026-12-22T09:30:00Z"}

    def decide(self, checks, comments=(), attempt=None):
        return disposition(checks, comments, attempt, self.now, self.consumed)

    def test_exact_success_and_running_are_never_re_requested(self):
        good = self.check("success", "Finished")
        pending = self.check(None, "", "in_progress")
        self.assertEqual(self.decide([good])[0], "reviewed")
        self.assertEqual(self.decide([pending])[0], "reviewRunning")
        self.assertEqual(rabbit_checks({"check_runs": [good]}, "b" * 40), [])

    def test_manual_skip_is_eligible_but_missing_seat_is_not(self):
        self.assertEqual(self.decide([self.check("skipped", "Manual review required")])[0], "eligible")
        self.assertEqual(self.decide([self.check("skipped", "Seat required")])[0], "providerSkipped")

    def test_rate_limit_without_a_manual_command_uses_the_previous_charge(self):
        result = self.decide([self.check("neutral", "Review rate limited")])
        self.assertEqual(result[0], "quota")
        self.assertEqual(result[1], self.consumed + timedelta(hours=1))

    def test_fresh_bot_response_controls_retry_window(self):
        attempt = {"at": "2026-12-22T09:42:00Z", "id": 12, "prior_check": 11}
        limit = {"id": 13, "user": {"login": "coderabbitai[bot]", "type": "Bot"},
                 "created_at": "2026-12-22T09:42:50Z", "updated_at": "2026-12-22T09:42:50Z",
                 "body": "<!-- rate limited by coderabbit.ai -->\nReview limit reached\n"
                         "Next included review available in 18 minutes and 9 seconds."}
        result = self.decide([self.check("skipped", "Manual review required")], [limit], attempt)
        self.assertEqual(result, ("quota", stamp("2026-12-22T10:01:04Z"), 13))

    def test_same_head_author_request_never_gets_a_duplicate_when_unconfirmed(self):
        command = {"user": {"login": "contributor", "type": "User"},
                   "created_at": "2026-12-22T09:31:00Z", "updated_at": "2026-12-22T09:31:00Z",
                   "body": "@coderabbitai review"}
        result = self.decide([self.check("skipped", "Manual review required")], [command])
        self.assertEqual(result[0], "externalRequestUnconfirmed")

    def test_success_does_not_mean_no_findings_and_reports_require_the_exact_head(self):
        user = {"login": "coderabbitai[bot]"}
        review = {"id": 25, "user": user, "commit_id": self.key, "body": "<!-- cr-comment:v1:abc -->"}
        comment = {"id": 26, "user": user,
                   "body": f'{{"coveredCommitId":"{self.key}"}} No actionable comments were generated in the recent review.'}
        self.assertEqual(review_outcome(self.key, [], [review])["state"], "findingsReported")
        self.assertEqual(review_outcome(self.key, [comment], [])["state"], "noNewFindings")
        self.assertEqual(review_outcome("b" * 40, [comment], [review])["state"], "reviewed")

    def test_previous_limit_cannot_recover_an_unconfirmed_new_write(self):
        old = self.check("neutral", "Review rate limited")
        request = {"at": "2026-12-22T09:40:00Z", "id": None, "prior_check": 11}
        self.assertEqual(self.decide([old], attempt=request)[0], "requestUnconfirmed")


class WatchPass(unittest.TestCase):
    now = stamp("2026-01-01T12:00:00Z")
    repo = "repos/example/panel"
    head = "a" * 40
    base = "b" * 40

    def setUp(self):
        self.config = {"enabled": True, "repo": "example/panel", "anchor_pr": 1,
                       "owner": "example-owner", "expires_at": "2026-01-01T13:00:00Z"}
        self.author = {"login": "example-contributor", "id": 2, "type": "User"}
        self.pull = {"number": 4, "state": "open", "draft": False, "user": self.author,
                     "head": {"sha": self.head}, "base": {"sha": self.base}, "changed_files": 1,
                     "labels": [], "requested_reviewers": []}
        self.state = {}
        self.operations = []
        self.current_reads = 0
        self.shift_on_read = 0
        self.base_shift_on_read = 0

    def api(self, path, *, pages=False, fields=None, **_):
        if fields is not None:
            self.operations.append(("post", path, fields))
            return {"id": 42}
        if path == "user":
            return {"login": self.config["owner"]}
        if path == f"{self.repo}/pulls/1":
            return {"merged": True, "user": self.author}
        if path == f"{self.repo}/pulls?state=open&per_page=100":
            return [self.pull, {**self.pull, "number": 5, "user": {"id": 3, "type": "User"}}]
        if path == f"{self.repo}/pulls/4":
            self.current_reads += 1
            if self.current_reads == self.shift_on_read:
                return {**self.pull, "head": {"sha": "c" * 40}}
            if self.current_reads == self.base_shift_on_read:
                return {**self.pull, "base": {"sha": "d" * 40}}
            return self.pull
        if path == f"{self.repo}/pulls/4/files?per_page=100":
            return [{"filename": "scripts/example.py", "status": "modified"}]
        if path == f"{self.repo}/issues/4/comments?per_page=100":
            return []
        if path == f"{self.repo}/commits/{self.head}/check-runs?check_name=CodeRabbit&per_page=100":
            return {"check_runs": []}
        self.fail(f"Unexpected request {path}")

    def pass_once(self):
        return run(self.config, self.api, self.state, self.now,
                   may_write=lambda: True, persist_attempt=lambda: self.operations.append(("persist",)))

    def test_only_scoped_author_is_reviewed_and_intent_precedes_the_comment(self):
        with patch("scripts.contributor_review_watch.utc", return_value=self.now):
            result = self.pass_once()
            again = self.pass_once()
        self.assertEqual(self.operations, [
            ("persist",),
            ("post", f"{self.repo}/issues/4/comments", {"body": "@coderabbitai review"}),
        ])
        self.assertEqual(result["prs"][0]["evidence"], 42)
        self.assertEqual(again["prs"][0]["state"], "requestPending")

    def test_rechecks_head_at_the_last_write_boundary(self):
        self.shift_on_read = 4
        self.assertEqual(self.pass_once()["prs"][0]["state"], "changed")
        self.assertEqual(self.operations, [])

    def test_rechecks_the_classified_base_even_if_the_head_stays_the_same(self):
        self.base_shift_on_read = 3
        self.assertEqual(self.pass_once()["prs"][0]["state"], "changed")
        self.assertEqual(self.operations, [])

    def test_expired_session_does_not_contact_github(self):
        self.config["expires_at"] = "2026-01-01T11:59:59Z"
        result = run(self.config, lambda *_: self.fail("contacted GitHub"), {}, self.now,
                     may_write=lambda: True, persist_attempt=lambda: self.fail("state write"))
        self.assertFalse(result["active"])

    def test_default_cli_reports_without_writing_any_local_or_github_state(self):
        with TemporaryDirectory() as directory:
            session = Path(directory) / "session.json"
            session.write_text(json.dumps(self.config), encoding="utf-8")
            with patch("scripts.contributor_review_watch.utc", return_value=self.now), \
                    patch("scripts.contributor_review.request_api", side_effect=self.api), \
                    patch("builtins.print") as output:
                self.assertEqual(main(["--session", str(session)]), 0)
            result = json.loads(output.call_args.args[0])
            self.assertEqual(result["prs"][0]["state"], "wouldRequest")
            self.assertEqual(list(session.parent.iterdir()), [session])
        self.assertEqual(self.operations, [])

    def test_single_writer_lock_releases_after_a_pass(self):
        with TemporaryDirectory() as directory:
            path = Path(directory) / "session.lock"
            with exclusive(path) as owner:
                self.assertTrue(owner)
                with exclusive(path) as contender:
                    self.assertFalse(contender)
            with exclusive(path) as next_owner:
                self.assertTrue(next_owner)

    def test_scheduled_timeout_reports_the_identity_read_without_leaking_command(self):
        with TemporaryDirectory() as directory:
            session = Path(directory) / "session.json"
            session.write_text(json.dumps(self.config), encoding="utf-8")
            timeout = TimeoutExpired(["gh", "api", "private-argument"], 20)
            with patch("scripts.contributor_review_watch.utc", return_value=self.now), \
                    patch("scripts.contributor_review.request_api", side_effect=timeout) as request, \
                    patch("builtins.print") as output:
                self.assertEqual(main(["--session", str(session), "--apply"]), 1)
            request.assert_called_once_with("user", pages=False, fields=None,
                                            timeout=20, quiet_window=True)
            raw = session.with_suffix(".status.json").read_text(encoding="utf-8")
            self.assertNotIn("private-argument", raw)
            result = json.loads(raw)
            self.assertEqual(result, json.loads(output.call_args.args[0]))
            self.assertEqual(result["error"], "TimeoutExpired")
            self.assertEqual(result["github_request"],
                             {"method": "GET", "resource": "user", "timeout_seconds": 20})
            self.assertFalse(session.with_suffix(".state.json").exists())


if __name__ == "__main__":
    unittest.main()
