#!/usr/bin/env python3
# SPDX-License-Identifier: MPL-2.0
"""Offline fixtures for human-readable immutable Docker build aliases."""
import io
import json
from pathlib import Path
import re
import shlex
import subprocess
import unittest
from unittest.mock import patch

from scripts.releases import docker_readable_aliases as aliases

ROOT = Path(__file__).resolve().parents[2]
CHECKED_IN = ROOT / "docs" / "docker-readable-aliases.json"
FULL_PLATFORMS = [("linux", "amd64"), ("linux", "arm64")]


def present(digest, platforms=None):
    return ("present", {
        "digest": digest,
        "platforms": set(platforms or FULL_PLATFORMS),
    })


def entry(tag, digest, timestamp="2026-11-18T00:00:00.000000Z", commit=None):
    return {
        "tag": tag,
        "commit_id": commit or tag[len("sha-"):],
        "digest": digest,
        "platforms": list(FULL_PLATFORMS),
        "observed_last_updated": timestamp,
    }


class DockerReadableAliasTests(unittest.TestCase):
    def checked_in(self):
        return json.loads(CHECKED_IN.read_text(encoding="utf-8"))

    def test_mapper_reproduces_all_19_inventory_aliases_exactly(self):
        mapping = self.checked_in()
        recomputed = aliases.build_alias_map(mapping["original_sha_tags"])
        expected = {item["tag"]: item["mapping_ref"]
                    for item in mapping["original_sha_tags"]}
        for item in recomputed["aliases"]:
            self.assertEqual(item["final_alias"], expected[item["canonical_tag"]])
        self.assertEqual(len(recomputed["aliases"]), 19)
        self.assertEqual(recomputed["counts"]["distinct_digests"], 19)
        self.assertEqual(recomputed["counts"]["digest_collision_groups"], 0)
        self.assertEqual(recomputed["counts"]["same_second_collision_groups"], 0)
        self.assertTrue(aliases.verify_mapping(mapping))

    def test_deterministic_recomputation_ignores_entry_order(self):
        mapping = self.checked_in()
        forward = aliases.build_alias_map(mapping["original_sha_tags"])
        backward = aliases.build_alias_map(list(reversed(mapping["original_sha_tags"])))
        self.assertEqual(forward, backward)

    def test_digest_collision_emits_one_alias_and_retains_other_sha_refs(self):
        digest = "sha256:" + "a" * 64
        entries = [
            entry("sha-" + "1" * 40, digest, "2026-11-18T00:00:02Z"),
            entry("sha-" + "2" * 40, digest, "2026-11-18T00:00:01Z"),
        ]
        result = aliases.build_alias_map(entries)
        self.assertEqual(len(result["aliases"]), 1)
        first = result["aliases"][0]
        self.assertEqual(first["canonical_tag"], "sha-" + "2" * 40)
        self.assertEqual(first["retained_sha_tags"], ["sha-" + "1" * 40])
        self.assertEqual(first["final_alias"], "build-2026-11-18-000001")

    def test_same_second_collision_gets_deterministic_digest_suffix(self):
        entries = [
            entry("sha-" + "1" * 40, "sha256:" + "b" * 64, "2026-11-18T00:00:02Z"),
            entry("sha-" + "1" * 40, "sha256:" + "c" * 64, "2026-11-18T00:00:02Z"),
        ]
        result = aliases.build_alias_map(entries)
        self.assertEqual([item["final_alias"] for item in result["aliases"]], [
            "build-2026-11-18-000002",
            "build-2026-11-18-000002-2",
        ])
        self.assertEqual(result["counts"]["same_second_collision_groups"], 1)
        ranks = sorted(item["collision_rank"] for item in result["aliases"])
        self.assertEqual(ranks, [1, 2])

    def test_tag_last_pushed_is_preferred_and_no_alias_carries_a_sha_fragment(self):
        raw = entry("sha-" + "1" * 40, "sha256:" + "a" * 64, "2026-11-18T00:00:09Z")
        raw["tag_last_pushed"] = "2026-11-18T00:00:05Z"
        result = aliases.build_alias_map([raw])
        self.assertEqual(result["aliases"][0]["final_alias"], "build-2026-11-18-000005")
        self.assertEqual(result["aliases"][0]["timestamp_source"], "tag_last_pushed")
        self.assertNotIn("1" * 12, result["aliases"][0]["final_alias"])
        for item in self.checked_in()["aliases"]:
            self.assertRegex(item["final_alias"], r"^build-\d{4}-\d{2}-\d{2}-\d{6}(-\d+)?$")

    def test_channel_tags_and_invalid_inputs_are_refused(self):
        for tag in aliases.CHANNEL_TAGS:
            with self.subTest(tag=tag), self.assertRaises(ValueError):
                aliases.build_alias_map([entry(tag, "sha256:" + "a" * 64)])
        bad = [
            entry("sha-" + "1" * 40, "not-a-digest"),
            entry("sha-" + "1" * 40, "sha256:" + "a" * 64, "2026-11-18T00:00:00"),
            {**entry("sha-" + "1" * 40, "sha256:" + "a" * 64), "platforms": ["linux/amd64"]},
        ]
        for item in bad:
            with self.subTest(item=item), self.assertRaises(ValueError):
                aliases.build_alias_map([item])

    def test_plan_refuses_build_alias_writes_under_dockerhub_two_tag_policy(self):
        mapping = self.checked_in()
        mapping["aliases"] = mapping["aliases"][:1]
        item = mapping["aliases"][0]
        source_ref = "atharvnaphade/carbonpanel:sha-" + item["commit_id"]
        def observe(ref, strict=False):
            if ref == source_ref:
                return present(item["digest"])
            return ("absent", None)
        plan, problems = aliases.alias_publication_plan(mapping, observe)
        self.assertEqual(plan, [])
        self.assertTrue(any("only stable/nightly" in problem for problem in problems))
        with self.assertRaisesRegex(ValueError, "OSS-535"):
            aliases.apply_aliases(mapping, observe, lambda *a, **k: self.fail("unexpected write"), True)

    def test_apply_refuses_all_historical_build_aliases_under_oss535(self):
        mapping = self.checked_in()
        digests = {f"sha-{item['commit_id']}": item["digest"] for item in mapping["aliases"]}
        def observe(ref, strict=False):
            name = ref.rsplit(":", 1)[1]
            if name in digests:
                return present(digests[name])
            return ("absent", None)
        with self.assertRaisesRegex(ValueError, "keeps only stable/nightly"):
            aliases.apply_aliases(mapping, observe, lambda *a, **k: self.fail("unexpected write"), True)

    def test_gate_requires_main_dispatch_confirm_and_verified_ci(self):
        main = "refs/heads/main"
        self.assertTrue(aliases.publication_gate(
            "workflow_dispatch", "true", main, "true")[0])
        for event, confirm, ref, ci in (
            ("push", "true", main, "true"),
            ("workflow_dispatch", "false", main, "true"),
            ("workflow_dispatch", "true", "refs/heads/feature/x", "true"),
            ("workflow_dispatch", "true", main, "false"),
            ("schedule", "true", main, "true"),
        ):
            with self.subTest(event=event, ref=ref):
                self.assertFalse(aliases.publication_gate(event, confirm, ref, ci)[0])


    def test_workflow_contract_is_dispatch_only_and_cannot_recreate_build_tags(self):
        import yaml
        path = ROOT / ".github" / "workflows" / "docker-readable-aliases.yml"
        source = path.read_text(encoding="utf-8")
        document = yaml.safe_load(source)
        triggers = document.get("on") or document.get(True)
        self.assertEqual(set(triggers), {"workflow_dispatch"})
        self.assertFalse(triggers["workflow_dispatch"]["inputs"]["confirm"]["default"])
        self.assertFalse(document["concurrency"]["cancel-in-progress"])
        self.assertIn("python3 scripts/docker_readable_aliases.py validate", source)
        self.assertIn("OSS-535", source)
        self.assertNotIn("docker/login-action", source)
        self.assertNotIn("docker buildx build", source)
        self.assertNotIn("--push", source)
        self.assertNotIn("imagetools create", source)


    def test_workflow_is_validation_only_and_refuses_writes(self):
        source = (ROOT / ".github" / "workflows" / "docker-readable-aliases.yml").read_text(
            encoding="utf-8")
        self.assertIn("Validate the checked-in alias mapping", source)
        self.assertIn("Refuse Docker Hub build-tag writes under OSS-535 policy", source)
        self.assertNotIn("PUBLISH_ALIASES", source)
        self.assertNotIn("docker/login-action", source)
        # The validation command remains executable as harmless evidence.
        completed = subprocess.run(
            ["python3", "scripts/docker_readable_aliases.py", "validate",
             "--input", "docs/docker-readable-aliases.json"],
            cwd=ROOT, capture_output=True, text=True)
        self.assertEqual(completed.returncode, 0, completed.stderr)
        self.assertIn('"aliases": 19', completed.stdout)


if __name__ == "__main__":
    unittest.main()
