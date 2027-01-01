# SPDX-License-Identifier: MPL-2.0
import os
from pathlib import Path
import subprocess
import tempfile
import unittest
from unittest.mock import patch

from scripts.ci_scope import presentation_only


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
        self.write("website/src/pages/index.astro", "<p>old</p>")
        self.git("add", ".")
        self.git("commit", "-m", "base")
        self.base = self.git("rev-parse", "HEAD")
        self.git("switch", "-c", "candidate")

    def comparison(self):
        self.git("add", "-A")
        self.git("commit", "--allow-empty", "-m", "candidate")
        head = self.git("rev-parse", "HEAD")
        self.git("switch", "main")
        self.git("merge", "--no-ff", head, "-m", "test merge")
        return self.git("rev-parse", "HEAD"), self.base, head

    def classify(self, args, event="pull_request", directory=None):
        previous = Path.cwd()
        try:
            os.chdir(directory or self.root)
            return presentation_only(event, *args)
        finally:
            os.chdir(previous)

    def test_exact_presentation_merge_can_skip_only_on_pr(self):
        self.write("website/src/pages/index.astro", "<p>new</p>")
        self.write("website/marketing-public/assets/styles.css", "p {}")
        self.write("website/src/content/docs/guide.mdx", "# Guide")
        args = self.comparison()
        self.assertTrue(self.classify(args))
        for event in ("push", "merge_group", "schedule"):
            self.assertFalse(self.classify(args, event))
        self.assertFalse(self.classify((args[0], args[2], args[1])))
        self.assertFalse(self.classify((args[2], *args[1:])))

    def test_shallow_pr_checkout_preserves_reviewed_scope(self):
        self.write("website/src/pages/index.astro", "<p>new</p>")
        args = self.comparison()
        with tempfile.TemporaryDirectory() as tmp:
            checkouts = Path(tmp)
            for depth, expected in ((1, False), (2, True)):
                checkout = checkouts / str(depth)
                self.git("clone", "--depth", str(depth), self.root.as_uri(), checkout)
                self.assertEqual(self.classify(args, directory=checkout), expected)

    def test_pin_edit_keeps_full_ci_even_with_a_presentation_edit(self):
        self.write("docs/website-source.json", "{}")
        self.write("website/src/pages/index.astro", "<p>new</p>")
        self.assertFalse(self.classify(self.comparison()))

    def test_mixed_paths_keep_full_ci(self):
        self.write("website/src/pages/index.astro", "<p>new</p>")
        self.write("internal/example.go", "package changed")
        self.assertFalse(self.classify(self.comparison()))

    def test_workflow_changes_keep_full_ci(self):
        self.write("website/src/pages/index.astro", "<p>new</p>")
        self.write(".github/workflows/ci.yml", "jobs: {}")
        self.assertFalse(self.classify(self.comparison()))

    def test_rename_to_allowlisted_path_checks_the_deleted_source(self):
        (self.root / "website/marketing-public/assets").mkdir(parents=True)
        self.git("mv", "internal/example.go", "website/marketing-public/assets/styles.css")
        self.assertFalse(self.classify(self.comparison()))

    def test_unverified_diff_cannot_skip(self):
        args = self.comparison()
        self.assertFalse(self.classify(args))
        with patch("scripts.ci_scope.git", side_effect=subprocess.TimeoutExpired("git", 30)):
            self.assertFalse(self.classify(args))


class WebsiteWorkflowScopeTests(unittest.TestCase):
    def test_only_known_presentation_sources_can_skip(self):
        for path in ("docs/website-source.json", "website/package-lock.json",
                     "website/src/content/docs/config.ts", "website/public/schemav1.yaml",
                     "landing/index.html", "docs/carbon-panel/src/content/docs/guide.mdx"):
            with self.subTest(path=path), patch("scripts.ci_scope.verified_pr_paths", return_value=[path]):
                self.assertFalse(presentation_only("pull_request", "merge", "base", "head"))

    def test_website_checks_and_main_rehearsal_cover_site_and_pin_inputs(self):
        import yaml
        workflows = Path(__file__).resolve().parents[1] / ".github/workflows"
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
