#!/usr/bin/env python3
# SPDX-License-Identifier: MPL-2.0
"""Narrow regression for attaching CT assets to an existing Stable product release."""
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest

from deploy.panel.ct import ct_release_draft_gate as gate

PRODUCT_TAG = "carbonpanel-v2.2.1"
PRODUCT_COMMIT = "50867b0f8776c3b724abae1a0b7b80c9e273d69d"
API = "https://api.github.com/repos/athNdev/carbonpanel/releases/987654"


class StableReleaseTargetTests(unittest.TestCase):
    def view(self, **overrides):
        data = {
            "isDraft": False,
            "isPrerelease": False,
            "tagName": PRODUCT_TAG,
            "targetCommitish": "main",
            "apiUrl": API,
        }
        data.update(overrides)
        return data

    def test_public_stable_release_yields_release_id_url(self):
        self.assertEqual(gate.stable_release_target(self.view(), PRODUCT_TAG, PRODUCT_COMMIT, PRODUCT_COMMIT), API)

    def test_draft_prerelease_wrong_tag_wrong_commit_and_bad_url_refused(self):
        for bad in (
            self.view(isDraft=True),
            self.view(isPrerelease=True),
            self.view(tagName="controller-ct-v2.2.1"),
            self.view(isDraft=None),
            self.view(isPrerelease=None),
            self.view(apiUrl="https://api.github.com/repos/x/y/releases/tags/z"),
            self.view(apiUrl="https://example.com/releases/1"),
        ):
            with self.assertRaises(gate.GateError):
                gate.stable_release_target(bad, PRODUCT_TAG, PRODUCT_COMMIT, PRODUCT_COMMIT)

    def test_product_tag_must_resolve_to_approved_commit(self):
        with self.assertRaisesRegex(gate.GateError, "commit"):
            gate.stable_release_target(self.view(), PRODUCT_TAG, PRODUCT_COMMIT, "b" * 40)


class PlanUploadTests(unittest.TestCase):
    def setUp(self):
        self.archive = "c" * 64
        self.checksum = "d" * 64
        self.receipt = "e" * 64
        self.expected = {
            gate.CT_ASSET_NAMES[0]: "sha256:" + self.archive,
            gate.CT_ASSET_NAMES[1]: "sha256:" + self.checksum,
            gate.CT_ASSET_NAMES[2]: "sha256:" + self.receipt,
        }

    def assets_text(self, items=None):
        items = self.expected if items is None else items
        return "\n".join(f"{name} {digest}" for name, digest in items.items())

    def test_launcher_propagates_refusal_outside_checkout(self):
        launcher = Path(__file__).resolve().parents[3] / "scripts/ct_release_draft_gate.py"
        with tempfile.TemporaryDirectory() as directory:
            result = subprocess.run([
                sys.executable, launcher, "plan-uploads", "--assets", self.assets_text(),
                "--archive-sha", "f" * 64, "--checksum-sha", self.checksum,
                "--receipt-sha", self.receipt,
            ], cwd=directory, capture_output=True, text=True)
        self.assertEqual(result.returncode, 1)
        self.assertIn("existing release asset digest mismatch", result.stderr)

    def test_missing_assets_are_planned(self):
        plan = gate.plan_ct_asset_uploads("", self.archive, self.checksum, self.receipt)
        self.assertEqual(plan["upload"], list(gate.CT_ASSET_NAMES))
        self.assertEqual(plan["skip_identical"], [])

    def test_identical_existing_assets_resume_without_upload(self):
        plan = gate.plan_ct_asset_uploads(self.assets_text(), self.archive, self.checksum, self.receipt)
        self.assertEqual(plan["upload"], [])
        self.assertEqual(plan["skip_identical"], list(gate.CT_ASSET_NAMES))

    def test_partial_identical_existing_assets_upload_only_missing(self):
        partial = {gate.CT_ASSET_NAMES[0]: self.expected[gate.CT_ASSET_NAMES[0]]}
        plan = gate.plan_ct_asset_uploads(self.assets_text(partial), self.archive, self.checksum, self.receipt)
        self.assertEqual(plan["upload"], [gate.CT_ASSET_NAMES[1], gate.CT_ASSET_NAMES[2]])
        self.assertEqual(plan["skip_identical"], [gate.CT_ASSET_NAMES[0]])

    def test_incompatible_existing_asset_fails_closed(self):
        bad = dict(self.expected)
        bad[gate.CT_ASSET_NAMES[2]] = "sha256:" + ("f" * 64)
        with self.assertRaises(gate.GateError):
            gate.plan_ct_asset_uploads(self.assets_text(bad), self.archive, self.checksum, self.receipt)

    def test_duplicate_asset_line_fails_closed(self):
        text = self.assets_text() + "\n" + f"{gate.CT_ASSET_NAMES[0]} sha256:{self.archive}"
        with self.assertRaises(gate.GateError):
            gate.plan_ct_asset_uploads(text, self.archive, self.checksum, self.receipt)


class VerifyAssetsTests(unittest.TestCase):
    def test_verify_requires_all_three_exact_assets(self):
        archive, checksum, receipt = "a" * 64, "b" * 64, "c" * 64
        text = "\n".join([
            f"{gate.CT_ASSET_NAMES[0]} sha256:{archive}",
            f"{gate.CT_ASSET_NAMES[1]} sha256:{checksum}",
            f"{gate.CT_ASSET_NAMES[2]} sha256:{receipt}",
            "carbonpanel_2.2.1_linux_amd64.tar.gz sha256:" + ("1" * 64),
        ])
        result = gate.verify_ct_assets_present(text, archive, checksum, receipt)
        self.assertEqual(len(result), 3)
        with self.assertRaises(gate.GateError):
            gate.verify_ct_assets_present(text.replace(gate.CT_ASSET_NAMES[1] + " ", "missing "), archive, checksum, receipt)


class PreserveProductAssetsTests(unittest.TestCase):
    def test_non_ct_assets_must_remain_unchanged(self):
        before = "\n".join([
            "carbonpanel_2.2.1_linux_amd64.tar.gz sha256:" + ("1" * 64),
            "checksums.txt sha256:" + ("2" * 64),
            "release-manifest.json sha256:" + ("3" * 64),
        ])
        after = before + "\n" + "carbonpanel-controller-ct.tar.zst sha256:" + ("c" * 64)
        preserved = gate.verify_product_assets_preserved(before, after)
        self.assertEqual(preserved, [
            "carbonpanel_2.2.1_linux_amd64.tar.gz",
            "checksums.txt",
            "release-manifest.json",
        ])

    def test_changed_or_missing_product_asset_fails_closed(self):
        before = "checksums.txt sha256:" + ("2" * 64)
        with self.assertRaises(gate.GateError):
            gate.verify_product_assets_preserved(before, "")
        with self.assertRaises(gate.GateError):
            gate.verify_product_assets_preserved(before, "checksums.txt sha256:" + ("9" * 64))


if __name__ == "__main__":
    unittest.main()
