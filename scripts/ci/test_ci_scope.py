# SPDX-License-Identifier: MPL-2.0
from contextlib import redirect_stdout
from io import StringIO
import os
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest
from unittest.mock import patch

from . import ci_scope
from .ci_scope import Change, FrontendScope, FrontendSelection, classify, main, select_frontend
from .module_build_scope import scope_for_paths, select_scope


PILOT = {
    "GITHUB_EVENT_NAME": "pull_request",
    "GITHUB_BASE_REF": "main",
    "GITHUB_RUN_ATTEMPT": "1",
    "CI_FRONTEND_SELECTION": "pilot-internal-tests-v1",
}


class CIScopeTests(unittest.TestCase):
    def git(self, *args):
        return subprocess.check_output(["git", "-C", self.root, *args],
                                       stderr=subprocess.PIPE, text=True).strip()

    def write(self, path, contents):
        file = self.root / path
        file.parent.mkdir(parents=True, exist_ok=True)
        file.write_text(contents, encoding="utf-8")

    def setUp(self):
        fixture = tempfile.TemporaryDirectory()
        self.addCleanup(fixture.cleanup)
        self.root = Path(fixture.name)
        self.git("init", "-b", "main")
        self.git("config", "user.email", "ci-fixture@example.com")
        self.git("config", "user.name", "CI Fixture")
        self.write("internal/example.go", "package example")
        self.write("internal/existing_test.go", "package example")
        self.write("website/src/pages/index.astro", "<p>old</p>")
        self.git("add", ".")
        self.git("commit", "-m", "base")
        self.base = self.git("rev-parse", "HEAD")
        self.git("switch", "-c", "candidate")

    def comparison(self, index_entry=None):
        self.git("add", "-A")
        if index_entry:
            self.git("update-index", "--add", "--cacheinfo", *index_entry)
        self.git("commit", "--allow-empty", "-m", "candidate")
        head = self.git("rev-parse", "HEAD")
        self.git("switch", "main")
        self.git("merge", "--no-ff", head, "-m", "test merge")
        return self.git("rev-parse", "HEAD"), self.base, head

    def classify(self, args, event="pull_request", directory=None):
        previous = Path.cwd()
        try:
            os.chdir(directory or self.root)
            return classify(event, *args)
        finally:
            os.chdir(previous)

    def assert_full(self, scope):
        self.assertFalse(scope.presentation_only)
        self.assertEqual(scope.candidate, FrontendScope.FULL)
        with patch.dict(os.environ, PILOT):
            self.assertEqual(select_frontend(scope), FrontendSelection.FULL)

    def test_exact_presentation_merge_can_skip_only_on_pr(self):
        self.write("website/src/pages/index.astro", "<p>new</p>")
        self.write("website/marketing-public/assets/styles.css", "p {}")
        self.write("website/src/content/docs/guide.mdx", "# Guide")
        args = self.comparison()
        scope = self.classify(args)
        self.assertTrue(scope.presentation_only)
        self.assertEqual(scope.candidate, FrontendScope.FULL)
        for event in ("push", "merge_group", "schedule"):
            self.assert_full(self.classify(args, event))
        self.assert_full(self.classify((args[0], args[2], args[1])))
        self.assert_full(self.classify((args[2], *args[1:])))

    def test_shallow_pr_checkout_preserves_reviewed_scope(self):
        self.write("website/src/pages/index.astro", "<p>new</p>")
        args = self.comparison()
        with tempfile.TemporaryDirectory() as tmp:
            checkouts = Path(tmp)
            for depth, expected in ((1, False), (2, True)):
                checkout = checkouts / str(depth)
                self.git("clone", "--depth", str(depth), self.root.as_uri(), checkout)
                self.assertEqual(self.classify(args, directory=checkout).presentation_only, expected)

    def test_only_verified_depth_two_pr_observes_test_candidate(self):
        self.write("internal/scheduler/task_config_console_test.go", "package scheduler")
        self.write("knowledge/decisions/example.md", "# Decision")
        merge, base, head = args = self.comparison()
        with tempfile.TemporaryDirectory() as tmp:
            for depth in (1, 2):
                checkout = Path(tmp) / str(depth)
                self.git("clone", "--depth", str(depth), self.root.as_uri(), checkout)
                scope = self.classify(args, directory=checkout)
                if depth == 1:
                    self.assert_full(scope)
                else:
                    self.assertFalse(scope.presentation_only)
                    self.assertEqual(scope.candidate, FrontendScope.INTERNAL_TESTS)
                    self.assertEqual(scope.path_count, 2)
                    with patch.dict(os.environ, PILOT):
                        self.assertEqual(select_frontend(scope), FrontendSelection.BROWSERS)
        for bad in ((merge, head, base), (head, base, head), (merge, base, "")):
            self.assert_full(self.classify(bad))
        for event in ("push", "merge_group", "pull_request_target"):
            self.assert_full(self.classify(args, event))

    def test_pilot_entry_point_requires_explicit_opt_in_and_forces_full_on_rerun(self):
        self.write("internal/p/a_test.go", "package p")
        merge, base, head = self.comparison()
        script = Path(__file__).with_name("ci_scope.py").resolve()
        output = self.root / "output"
        summary = self.root / "summary"
        # Roll back on the identical verified tree. A fresh PR decision and a
        # full rerun both restore browsers; reruns also ignore a stale opt-in.
        for enabled, attempt, expected in (
            (False, "1", "full"),
            (True, "1", "browsers"),
            (False, "1", "full"),
            (False, "2", "full"),
            (True, "2", "full"),
        ):
            with self.subTest(enabled=enabled, attempt=attempt):
                env = dict(os.environ, **PILOT, GITHUB_SHA=merge, BASE_SHA=base, HEAD_SHA=head,
                           GITHUB_OUTPUT=str(output), GITHUB_STEP_SUMMARY=str(summary))
                if not enabled:
                    del env["CI_FRONTEND_SELECTION"]
                env["GITHUB_RUN_ATTEMPT"] = attempt
                output.write_text("", encoding="utf-8")
                summary.write_text("", encoding="utf-8")
                subprocess.run([sys.executable, script], env=env, cwd=self.root, check=True, capture_output=True)
                self.assertEqual(output.read_text(encoding="utf-8").splitlines(), [
                    "presentation_only=false", f"frontend_scope={expected}",
                ])
                self.assertIn(f"Decision: `{expected}`", summary.read_text(encoding="utf-8"))

    def test_base_to_merge_excludes_changes_already_on_main(self):
        self.git("switch", "main")
        self.write("website/src/pages/index.astro", "<p>already on main</p>")
        self.git("commit", "-am", "advance main")
        self.base = self.git("rev-parse", "HEAD")
        self.git("switch", "candidate")
        self.write("internal/example.go", "package changed")
        scope = self.classify(self.comparison())
        self.assertEqual(scope.candidate, FrontendScope.INTERNAL_GO)
        self.assertEqual(scope.path_count, 1)

    def test_module_selector_receives_strings_from_a_real_merge(self):
        path = "cmd/status/preflight.go"
        self.write(path, "package main")
        args = self.comparison()
        previous = Path.cwd()
        try:
            os.chdir(self.root)
            self.assertEqual(select_scope("pull_request", *args), scope_for_paths([path]))
            self.assertEqual(select_scope("pull_request", args[0], args[2], args[1]),
                             scope_for_paths(None))
        finally:
            os.chdir(previous)

    def test_pin_edit_keeps_full_ci_even_with_a_presentation_edit(self):
        self.write("docs/website-source.json", "{}")
        self.write("website/src/pages/index.astro", "<p>new</p>")
        self.assert_full(self.classify(self.comparison()))

    def test_mixed_paths_keep_full_ci(self):
        self.write("website/src/pages/index.astro", "<p>new</p>")
        self.write("internal/example.go", "package changed")
        self.assert_full(self.classify(self.comparison()))

    def test_workflow_changes_keep_full_ci(self):
        self.write("website/src/pages/index.astro", "<p>new</p>")
        self.write(".github/workflows/ci.yml", "jobs: {}")
        self.assert_full(self.classify(self.comparison()))

    def test_rename_to_allowlisted_path_checks_the_deleted_source(self):
        (self.root / "website/marketing-public/assets").mkdir(parents=True)
        self.git("mv", "internal/example.go", "website/marketing-public/assets/styles.css")
        scope = self.classify(self.comparison())
        self.assert_full(scope)
        self.assertEqual(scope.path_count, 2)

    def test_rename_into_internal_tests_checks_deleted_source(self):
        self.git("mv", "website/src/pages/index.astro", "internal/example_test.go")
        scope = self.classify(self.comparison())
        self.assert_full(scope)
        self.assertEqual(scope.path_count, 2)

    def test_rename_out_of_internal_tests_checks_added_destination(self):
        self.git("mv", "internal/existing_test.go", "other_test.go")
        scope = self.classify(self.comparison())
        self.assert_full(scope)
        self.assertEqual(scope.path_count, 2)

    def test_only_internal_test_deletion_can_select_browsers(self):
        self.git("rm", "internal/existing_test.go")
        scope = self.classify(self.comparison())
        with patch.dict(os.environ, PILOT):
            self.assertEqual(select_frontend(scope), FrontendSelection.BROWSERS)

    def test_internal_go_includes_regular_deletions(self):
        self.git("rm", "internal/example.go")
        scope = self.classify(self.comparison())
        self.assertFalse(scope.presentation_only)
        self.assertEqual(scope.candidate, FrontendScope.INTERNAL_GO)

    def test_symlink_is_not_a_go_file(self):
        blob = self.git("rev-parse", "HEAD:internal/example.go")
        scope = self.classify(self.comparison(("120000", blob, "internal/link_test.go")))
        self.assert_full(scope)
        self.assertEqual(scope.reason, "unsupported_mode")

    def test_gitlink_is_not_optional_markdown(self):
        self.write("internal/example_test.go", "package example")
        scope = self.classify(self.comparison(("160000", self.base, "knowledge/link.md")))
        self.assert_full(scope)
        self.assertEqual(scope.reason, "unsupported_mode")

    def test_mode_change_is_not_an_internal_go_candidate(self):
        self.git("config", "core.filemode", "false")
        blob = self.git("rev-parse", "HEAD:internal/example.go")
        scope = self.classify(self.comparison(("100755", blob, "internal/example.go")))
        self.assert_full(scope)
        self.assertEqual(scope.reason, "unsupported_mode")

    def test_unverified_diff_cannot_skip(self):
        args = self.comparison()
        scope = self.classify(args)
        self.assert_full(scope)
        self.assertEqual(scope.path_count, 0)
        with patch.object(ci_scope, "git", side_effect=subprocess.TimeoutExpired("git", 30)):
            scope = self.classify(args)
            self.assert_full(scope)
            self.assertIsNone(scope.path_count)


class FrontendObservationTests(unittest.TestCase):
    def test_browser_pilot_requires_exact_first_attempt_main_pr_context(self):
        with patch.object(ci_scope, "verified_pr_changes", return_value=[Change("internal/a_test.go", True)]):
            scope = classify("pull_request", "", "", "")
        for key, values in {
            "CI_FRONTEND_SELECTION": ("true", "browsers", "PILOT-INTERNAL-TESTS-V1", "pilot-internal-tests-v1 "),
            "GITHUB_RUN_ATTEMPT": ("0", "01", "2", "unknown"),
            "GITHUB_BASE_REF": ("Main", "refs/heads/main", "feature/stacked"),
            "GITHUB_EVENT_NAME": ("push", "merge_group", "pull_request_target"),
        }.items():
            for value in (None, "", *values):
                with self.subTest(key=key, value=value), patch.dict(os.environ, PILOT, clear=True):
                    if value is None:
                        del os.environ[key]
                    else:
                        os.environ[key] = value
                    self.assertEqual(select_frontend(scope), FrontendSelection.FULL)

    def test_case_sensitive_boundaries_and_companions(self):
        cases = (
            (["internal/p/a_test.go"], FrontendScope.INTERNAL_TESTS),
            (["internal/p/a_test.go", "internal/p/b.go", "knowledge/index.md"], FrontendScope.INTERNAL_GO),
            (["internal/p/a_TEST.go"], FrontendScope.INTERNAL_GO),
            (["knowledge/index.md"], FrontendScope.FULL),
        )
        for paths, expected in cases:
            with self.subTest(paths=paths), patch.object(
                ci_scope, "verified_pr_changes", return_value=[Change(p, True) for p in paths],
            ):
                scope = classify("pull_request", "", "", "")
                self.assertEqual(scope.candidate, expected)
                with patch.dict(os.environ, PILOT):
                    selection = (FrontendSelection.BROWSERS if expected is FrontendScope.INTERNAL_TESTS
                                 else FrontendSelection.FULL)
                    self.assertEqual(select_frontend(scope), selection)
        for path in ("Internal/a.go", "internalx/a.go", "internal/p/a.GO", "internal/p/a.go.txt",
                     "cmd/internal/a.go", "web/embed.go", "knowledge/index.mdx",
                     "knowledge/index.MD", "knowledge-base/index.md", "knowledge/queries.yaml"):
            with self.subTest(path=path), patch.object(ci_scope, "verified_pr_changes", return_value=[
                Change("internal/p/a_test.go", True), Change(path, True),
            ]):
                self.assertEqual(classify("pull_request", "", "", "").candidate, FrontendScope.FULL)

    def test_incomplete_or_undecodable_evidence_discards_entire_diff(self):
        merge, base, head = "a" * 40, "b" * 40, "c" * 40
        commit = f"parent {base}\nparent {head}\n\nmerge".encode()
        header = f":100644 100644 {base} {head} M\0".encode()
        valid = header + b"internal/p/test.go\0"
        for tail in (header, header + b"internal/p/x.go", header + b"\xff.go\0",
                     b"bad header\0internal/p/test.go\0", header + b"\0"):
            with self.subTest(tail=tail), patch.object(ci_scope, "git", side_effect=[
                merge.encode(), commit, valid + tail,
            ]):
                scope = classify("pull_request", merge, base, head)
                self.assertFalse(scope.presentation_only)
                self.assertEqual(scope.candidate, FrontendScope.FULL)
                self.assertEqual(scope.reason, "unverified")

    def test_observation_reports_decision_without_printing_filenames(self):
        cases = (
            ("internal/a_test.go", "internal_tests", "tests_only", "false"),
            ("internal/a.go", "internal_go", "internal_source", "false"),
            ("website/src/pages/index.astro", "full", "other_path", "true"),
            ("other.txt", "full", "other_path", "false"),
        )
        for path, candidate, reason, presentation in cases:
            with self.subTest(path=path), tempfile.TemporaryDirectory() as tmp:
                output = Path(tmp) / "output"
                summary = Path(tmp) / "summary"
                env = {**PILOT, "GITHUB_OUTPUT": str(output), "GITHUB_STEP_SUMMARY": str(summary)}
                changes = [Change(path, True)]
                if candidate != "full":
                    changes.append(Change("knowledge/line\n::warning::untrusted.md", True))
                console = StringIO()
                with patch.dict(os.environ, env), redirect_stdout(console), patch.object(
                    ci_scope, "verified_pr_changes", return_value=changes
                ) as verify:
                    main()
                verify.assert_called_once()
                decision = "browsers" if candidate == "internal_tests" else "full"
                self.assertEqual(output.read_text(encoding="utf-8").splitlines(), [
                    f"presentation_only={presentation}", f"frontend_scope={decision}",
                ])
                text = summary.read_text(encoding="utf-8")
                self.assertIn("Policy: `pilot-internal-tests-v1`", text)
                self.assertIn(f"Decision: `{decision}`", text)
                self.assertIn(f"Candidate: `{candidate}`", text)
                self.assertIn(f"Reason: `{reason}`", text)
                self.assertIn(f"Path count: `{len(changes)}`", text)
                skips = "none" if candidate == "full" else "test-frontend-a11y, test-frontend-a11y-cross-engine"
                self.assertIn(f"Hypothetical skips: `{skips}`", text)
                for marker in (path, "::warning::", "untrusted"):
                    self.assertNotIn(marker, text + console.getvalue())


class WebsiteWorkflowScopeTests(unittest.TestCase):
    def test_only_known_presentation_sources_can_skip(self):
        for path in ("docs/website-source.json", "website/package-lock.json",
                     "website/src/content/docs/config.ts", "website/public/schemav1.yaml",
                     "landing/index.html", "docs/carbon-panel/src/content/docs/guide.mdx"):
            with self.subTest(path=path), patch.object(
                ci_scope, "verified_pr_changes", return_value=[Change(path, True)],
            ):
                self.assertFalse(classify("pull_request", "merge", "base", "head").presentation_only)

    def test_website_checks_and_main_rehearsal_cover_site_and_pin_inputs(self):
        import yaml
        workflows = Path(__file__).resolve().parents[2] / ".github/workflows"
        for file, event in (("docs.yml", "pull_request"), ("landing.yml", "push")):
            with self.subTest(workflow=file):
                workflow = yaml.load((workflows / file).read_text(encoding="utf-8"), Loader=yaml.BaseLoader)
                paths = workflow["on"][event]["paths"]
                self.assertIn("website/**", paths)
                self.assertIn("docs/website-source.json", paths)
                self.assertIn("web/homepage-fragments/**", paths)
                self.assertNotIn("landing/**", paths)
                self.assertNotIn("docs/carbon-panel/**", paths)
                if event == "pull_request":
                    self.assertEqual(workflow["permissions"], {"contents": "read"})
                    self.assertNotIn("permissions", workflow["jobs"]["website"])
                else:
                    self.assertEqual(workflow["on"]["workflow_dispatch"]["inputs"]["deploy"]["default"], "false")
                    self.assertIn("needs.build.outputs.publish == 'true'", workflow["jobs"]["deploy"]["if"])
