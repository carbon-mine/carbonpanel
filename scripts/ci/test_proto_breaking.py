# SPDX-License-Identifier: MPL-2.0
"""Exercise the CI entry point with Git and the workflow's pinned Buf CLI, offline."""

from contextlib import redirect_stderr, redirect_stdout
import io
import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest
from unittest.mock import patch

from . import proto_breaking as gate


class ProtoBreakingTests(unittest.TestCase):
    def git(self, *args):
        return subprocess.check_output(["git", *args], text=True).strip()

    def commit(self):
        self.git("add", "proto", "buf.yaml", "buf.lock")
        self.git("commit", "-m", "fixture")
        return self.git("rev-parse", "HEAD")

    def setUp(self):
        fixture = tempfile.TemporaryDirectory()
        self.addCleanup(fixture.cleanup)
        self.addCleanup(os.chdir, Path.cwd())
        os.chdir(fixture.name)
        self.git("init", "-b", "main")
        self.git("config", "user.email", "ci-fixture@example.com")
        self.git("config", "user.name", "CI Fixture")
        self.git("config", "core.autocrlf", "false")
        Path("buf.yaml").write_bytes(b"version: v2\nmodules:\n  - path: proto\nbreaking:\n  use: [FILE]\n")
        Path("buf.lock").write_bytes(b"version: v2\n")
        folder = Path("proto/carbonpanel/v1")
        folder.mkdir(parents=True)
        files = [folder / f"test{i}.proto" for i in range(31)]
        for i, path in enumerate(files):
            path.write_bytes(b'syntax = "proto3";\npackage carbonpanel.v1;\n' + gate.OLD_LINE +
                             f"\nmessage Example{i} {{ string name = 1; }}\n".encode())
        self.base = self.commit()
        self.git("switch", "-q", "-c", "candidate")
        self.git("update-ref", "refs/remotes/origin/main", self.base)
        self.prior = self.git("rev-parse", "HEAD:proto")
        for path in files:
            path.write_bytes(path.read_bytes().replace(gate.OLD_LINE, gate.NEW_LINE))
        self.file = files[0]
        self.output = io.StringIO()

    def check(self, base="refs/heads/main"):
        # Pin this fixture's tree, not a generic count or an arbitrary old package.
        with patch.object(gate, "PRIOR_TREE", self.prior), redirect_stdout(self.output):
            gate.check(base, ["buf"])

    def test_transition_survives_autocrlf_checkout(self):
        attrs = Path(__file__).resolve().parents[2] / ".gitattributes"
        Path(".gitattributes").write_bytes(attrs.read_bytes())
        self.git("config", "core.autocrlf", "true")
        self.git("add", ".gitattributes", "proto")
        inputs = [Path("buf.yaml"), Path("buf.lock"), *Path("proto").rglob("*.proto")]
        for path in inputs:
            path.unlink()
        self.git("checkout-index", "--all")
        for path in inputs:
            self.assertNotIn(b"\r", path.read_bytes(), path)
        self.check()

    def test_raw_findings_visible_then_normalized_under_file(self):
        before = self.file.read_bytes()
        self.check("refs/remotes/origin/main")
        output = self.output.getvalue()
        self.assertIn(self.base, output)
        self.assertEqual(output.count('"FILE_SAME_GO_PACKAGE"'), 31)
        self.assertIn("rechecking FILE", output)
        self.assertEqual(self.file.read_bytes(), before)
        self.assertFalse(list(Path.cwd().glob(".buf-breaking-*")))

    def test_other_tree_with_same_31_option_changes_is_not_eligible(self):
        with redirect_stdout(self.output), self.assertRaisesRegex(ValueError, "Buf breaking changes"):
            gate.check(self.base, ["buf"])
        self.assertEqual(self.output.getvalue().count('"FILE_SAME_GO_PACKAGE"'), 31)

    def test_rejects_field_package_and_other_tree_edits_before_retry(self):
        before = self.file.read_bytes()
        for mutation in (before.replace(b"string name", b"bytes name"),
                         before.replace(b"carbonmine.dev", b"other.example"),
                         before + b"// unrelated\n", None):
            with self.subTest(mutation=mutation), self.assertRaisesRegex(ValueError, "go_package|tree entries"):
                if mutation is None:
                    self.file.unlink()
                else:
                    self.file.write_bytes(mutation)
                self.check(self.base)
        self.assertIn("FIELD_SAME_TYPE", self.output.getvalue())
        self.file.write_bytes(before)
        extra = Path("proto/ignored.txt")
        extra.touch()
        with self.assertRaisesRegex(ValueError, "tree entries"):
            self.check()
        extra.unlink()
        self.check()

    def test_policy_change_cannot_suppress_raw_findings(self):
        config = Path("buf.yaml")
        config.write_bytes(config.read_bytes().replace(b"[FILE]", b"[WIRE]"))
        with self.assertRaisesRegex(ValueError, "buf.yaml"):
            self.check()

    def test_migrated_base_runs_raw_only_and_refuses_new_drift(self):
        migrated = self.commit()
        self.check(migrated)
        self.assertEqual(self.output.getvalue().strip(), f"Buf comparison base: {migrated}")
        self.file.write_bytes(self.file.read_bytes().replace(gate.NEW_LINE, gate.OLD_LINE))
        with self.assertRaisesRegex(ValueError, "Buf breaking changes"):
            self.check(migrated)
        self.assertNotIn("rechecking FILE", self.output.getvalue())

    def test_diagnostics_must_match_exactly_and_normalized_run_must_be_clean(self):
        self.check()
        raw = [line for line in self.output.getvalue().splitlines() if line.startswith("{")]
        for lines in ([], raw[1:], raw + raw[:1], raw[1:] + raw[1:2], ["invalid"], ["{}"],
                      [json.dumps({**json.loads(raw[0]), "type": "FIELD_SAME_TYPE"}), *raw[1:]],
                      [json.dumps({**json.loads(raw[0]), "message": "other option"}), *raw[1:]]):
            with self.subTest(first=lines[:1]), patch.object(gate, "compare", return_value="\n".join(lines)) as compare:
                with self.assertRaises(ValueError):
                    self.check()
                self.assertEqual(compare.call_count, 1)
        with patch.object(gate, "compare", side_effect=["\n".join(raw), "unexpected"]):
            with self.assertRaisesRegex(ValueError, "after normalization"):
                self.check()

    def test_malformed_or_missing_queue_revision_does_not_fall_back_to_main(self):
        self.git("tag", "-a", "fixture", "-m", "not a commit")
        for revision in ("", "refs/heads/main", self.base[:8], "0" * 40, self.git("rev-parse", "fixture")):
            with self.subTest(revision=revision):
                result = subprocess.run([sys.executable, gate.__file__, "--base-sha", revision],
                                        capture_output=True, text=True)
                self.assertNotEqual(result.returncode, 0)
                self.assertNotIn("Buf comparison base:", result.stdout)

    def test_docker_gets_a_relative_linux_archive_path(self):
        runner = ["docker", "run", "--rm", "bufbuild/buf:1.50.0"]
        command = [*runner, "breaking", "--against", ".fixture/base.zip", "--error-format=json"]
        with patch.object(subprocess, "run", return_value=subprocess.CompletedProcess(command, 0, "", "")) as run:
            gate.compare(runner, Path(".fixture") / "base.zip")
            self.assertEqual(run.call_args.args[0], command)

    def test_tool_errors_are_not_findings(self):
        for code, out, err in ((1, "finding", ""), (100, "", ""), (0, "finding", ""), (100, "finding", "error")):
            result = subprocess.CompletedProcess(["buf"], code, out, err)
            with self.subTest(code=code), patch.object(subprocess, "run", return_value=result):
                with redirect_stdout(self.output), redirect_stderr(self.output), self.assertRaises(ValueError):
                    gate.compare(["buf"], "base.zip")
