#!/usr/bin/env python3
# SPDX-License-Identifier: MPL-2.0
"""Fail-closed checks for the historical version replacement proposal."""
import copy
import json
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest
from unittest import mock

from scripts.releases import historical_version_proposal as proposal_tool

ROOT = Path(__file__).resolve().parents[2]
STABLE_COMMIT = "f88748be6a216b187e675bbb1f110df07e544148"
PREVIEW_COMMIT = "5bbc06fefe5fc0c600672ef8401f9bf7e4495a01"
SOURCE_ONLY_COMMIT = "69ddb46d596aea8ed117a3dba6a1f63521572664"
LOCAL_V1038_COMMIT = "ea2f97313dd73352bec03df503030b1782abc20c"
CANONICAL_V1038_COMMIT = "fed0ca10b6ca2c78645f3003b6bbe75a313ffd2b"
INHERITED_V100_COMMIT = "33b5bb5d98b94370400624425fd40af2499f8a74"
INHERITED_V100_OBJECT = "c92a9d681f2021ae0e94eff666a8ce91739cf42c"


def load_json(relative):
    return json.loads((ROOT / relative).read_text(encoding="utf-8"))


def proposal_base():
    return proposal_tool.load(ROOT)["ancestry_base"]["commit"]


def all_tags(base=None):
    # Live refs win. Retired/inherited historical refs absent from a clean
    # public clone fall back to their recorded canonical identities, with a
    # loud note from resolved_tag_state. Current source tags never fall back.
    base = base or proposal_base()
    proposal = proposal_tool.load(ROOT)
    catalog = load_json("docs/release-history.json")
    names = ("v1.0.40", "v3.0.0-alpha.1", "carbonpanel-v2.0.0",
             "carbonpanel-v2.0.1", "carbonpanel-v2.1.0",
             "v2.2.0", "carbonpanel-v2.2.0",
             "v1.0.38", "v3.0.0-beta.4", "v2.0.15", "v3.0.0-beta.3",
             "v1.0.0", "carbonpanel-v1.0.0", "v2.0.0-preview.1",
             "carbonpanel-v2.0.0-preview.1")
    return {name: proposal_tool.resolved_tag_state(
        ROOT, name, base, proposal, catalog) for name in names}


class RollbackReferenceTests(unittest.TestCase):
    def test_audit_uses_target_checkout_ct_layout_and_refuses_mixed_sources(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            current = root / "deploy/panel/ct"
            cache = current / "__pycache__"
            cache.mkdir(parents=True)
            (cache / "__init__.cpython-312.pyc").touch()
            legacy = "packaging/proxmox-controller-ct"
            manifest = load_json("deploy/panel/ct/manifest.json")
            pin = (ROOT / manifest["approved_pin"]).read_bytes()
            old_pin = f"{legacy}/approved-pins/{manifest['controller']['version']}.json"
            (root / old_pin).parent.mkdir(parents=True)
            (root / old_pin).write_bytes(pin)
            manifest["controller"]["source"] = manifest["approved_pin"] = old_pin
            (root / legacy / "manifest.json").write_text(json.dumps(manifest), encoding="utf-8")
            self.assertEqual(proposal_tool._ct_manifest_path(root), f"{legacy}/manifest.json")
            self.assertEqual(proposal_tool.ct_source_errors(root, manifest, {}), [])
            manifest["controller"]["source"] = f"deploy/panel/ct/approved-pins/{Path(old_pin).name}"
            self.assertIn("versioned approved pin", proposal_tool.ct_source_errors(root, manifest, {})[0])
            (current / "__init__.py").touch()
            with self.assertRaisesRegex(ValueError, "mixed controller CT layouts"):
                proposal_tool._ct_manifest_path(root)

    def test_cache_only_checkout_uses_flat_sources_but_partial_package_refuses(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            for relative in proposal_tool.ROLLBACK_REFERENCE_FILES:
                path = root / relative
                path.parent.mkdir(parents=True, exist_ok=True)
                path.write_text("legacy 1.0.40", encoding="utf-8")
            package = root / "scripts/releases"
            cache = package / "__pycache__"
            cache.mkdir(parents=True)
            (cache / "release.cpython-312.pyc").touch()
            self.assertEqual(proposal_tool._rollback_references(root)["scripts/release.py"],
                             ["legacy 1.0.40"])
            (package / "__init__.py").touch()
            with self.assertRaises(FileNotFoundError):
                proposal_tool._rollback_references(root)


class HistoricalVersionReplacementTests(unittest.TestCase):
    def setUp(self):
        self.proposal = proposal_tool.load(ROOT)
        self.base = self.proposal["ancestry_base"]["commit"]
        self.tags = all_tags(self.base)
        self.catalog = load_json("docs/release-history.json")
        self.contract = load_json("docs/website-source.json")
        self.index = load_json("docs/version-index.json")
        self.ct_manifest = load_json("deploy/panel/ct/manifest.json")

    def validate(self, proposal=None, tags=None, **overrides):
        return proposal_tool.validate(
            proposal or self.proposal, ROOT,
            tags=self.tags if tags is None else tags, **overrides)

    def removed(self, tag):
        return next(item for item in self.proposal["removed_public_entries"]
                    if item["tag"] == tag)

    def test_proposal_validates_against_real_tags_and_catalog(self):
        self.assertEqual(self.validate(), [])

    def test_mapping_uses_exact_published_preview_and_source_only_identities(self):
        timeline = {item["display"]: item for item in self.proposal["public_timeline"]}
        self.assertEqual(list(timeline), ["1.0.0", "2.0.0-preview.1", "2.0.0",
                                          "2.0.1", "2.1.0", "2.2.0"])
        self.assertEqual(timeline["1.0.0"]["source"]["tag"], "v1.0.40")
        self.assertEqual(timeline["1.0.0"]["artifact_identity"], "v1.0.40")
        self.assertEqual(timeline["2.0.0-preview.1"]["source"]["tag"], "v3.0.0-alpha.1")
        self.assertEqual(timeline["2.0.0-preview.1"]["artifact_identity"], "v3.0.0-alpha.1")
        self.assertEqual(timeline["2.0.0"]["source"]["tag"], "carbonpanel-v2.0.0")
        self.assertEqual(timeline["2.0.0"]["artifact_identity"], "carbonpanel-v2.0.0")
        self.assertEqual(self.tags["v1.0.40"]["peeled_commit"], STABLE_COMMIT)
        self.assertEqual(self.tags["v3.0.0-alpha.1"]["peeled_commit"], PREVIEW_COMMIT)
        self.assertEqual(self.tags["carbonpanel-v2.0.0"]["peeled_commit"], SOURCE_ONLY_COMMIT)

    def test_disputed_and_upstream_entries_are_removed_but_attributed(self):
        removed = {item["tag"]: item for item in self.proposal["removed_public_entries"]}
        self.assertEqual(set(removed), set(proposal_tool.EXPECTED_REMOVED))
        self.assertEqual(removed["v1.0.38"]["display"], "1.0.38")
        self.assertEqual(removed["v3.0.0-beta.4"]["display"], "3.0.0-beta.4")
        self.assertEqual(removed["v2.0.15"]["display"], "2.0.15")
        self.assertEqual(removed["v3.0.0-beta.3"]["display"], "3.0.0-beta.3")
        self.assertEqual(len({item["display"] for item in removed.values()}), 4)
        timeline_tags = {item["source"].get("tag") for item in self.proposal["public_timeline"]}
        for tag, entry in removed.items():
            self.assertNotIn(tag, timeline_tags)
            self.assertTrue(entry["attribution"].strip())
            self.assertTrue(entry["reason"].strip())
        by_name = {item["name"]: item for item in self.catalog["tags"]}
        for tag, classification in proposal_tool.EXPECTED_REMOVED.items():
            self.assertEqual(by_name[tag]["classification"], classification)

    def test_retained_versions_stay_unchanged(self):
        timeline = {item["display"]: item for item in self.proposal["public_timeline"]}
        self.assertEqual(timeline["2.0.1"]["source"]["commit"],
                         "46d2cbc7def0fbc0b4e45e4d8088cb8d6919755e")
        self.assertEqual(timeline["2.1.0"]["source"]["commit"],
                         "7b17d06d6f31b4636529d3431eac90dbdbb3efd7")
        self.assertEqual(timeline["2.2.0"]["source"]["marker"], "Unreleased")
        self.assertIsNone(timeline["2.2.0"]["source"]["tag"])
        self.assertEqual(self.tags["carbonpanel-v2.0.1"]["peeled_commit"],
                         timeline["2.0.1"]["source"]["commit"])
        self.assertEqual(self.tags["carbonpanel-v2.1.0"]["peeled_commit"],
                         timeline["2.1.0"]["source"]["commit"])
        self.assertFalse(self.tags["carbonpanel-v1.0.0"]["exists"])

    def test_inherited_v100_tag_is_not_the_replacement_alias(self):
        state = self.tags["v1.0.0"]
        self.assertTrue(state["exists"])
        self.assertEqual(state["object"], INHERITED_V100_OBJECT)
        self.assertEqual(state["peeled_commit"], INHERITED_V100_COMMIT)
        self.assertNotEqual(state["peeled_commit"], STABLE_COMMIT)
        self.assertFalse(state["ancestor_of_base"])
        self.assertEqual(self.validate(), [])

    def test_recorded_identity_fallback_is_absent_only(self):
        absent = {"name": "v2.0.15", "exists": False}
        with mock.patch.object(proposal_tool, "tag_state", return_value=absent):
            state = proposal_tool.resolved_tag_state(
                ROOT, "v2.0.15", self.base, self.proposal, self.catalog)
        self.assertTrue(state["exists"])
        self.assertTrue(state["recorded"])
        self.assertEqual(state["object"],
                         self.removed("v2.0.15")["identity"]["object"])
        self.assertIn("not present in this repository", state["note"])

        absent_source = {"name": "v2.2.0", "exists": False}
        with mock.patch.object(proposal_tool, "tag_state",
                               return_value=absent_source):
            state = proposal_tool.resolved_tag_state(
                ROOT, "v2.2.0", self.base, self.proposal, self.catalog)
        self.assertFalse(state["exists"])
        self.assertNotIn("recorded", state)

        live = {"name": "v2.0.15", "exists": True, "object": "a" * 40,
                "kind": "commit", "peeled_commit": "a" * 40,
                "ancestor_of_base": True}
        with mock.patch.object(proposal_tool, "tag_state", return_value=live):
            state = proposal_tool.resolved_tag_state(
                ROOT, "v2.0.15", self.base, self.proposal, self.catalog)
        self.assertEqual(state, live)

    def test_new_alias_tag_is_rejected(self):
        tags = copy.deepcopy(self.tags)
        tags["carbonpanel-v1.0.0"] = {
            "name": "carbonpanel-v1.0.0", "exists": True,
            "object": "1" * 40, "kind": "commit",
            "peeled_commit": STABLE_COMMIT, "ancestor_of_base": True,
        }
        errors = self.validate(tags=tags)
        self.assertTrue(any("forbidden public alias tag carbonpanel-v1.0.0" in item
                            for item in errors))

    def test_historical_tag_moved_to_stable_commit_is_rejected(self):
        tags = copy.deepcopy(self.tags)
        tags["v1.0.0"] = dict(tags["v1.0.0"], peeled_commit=STABLE_COMMIT)
        errors = self.validate(tags=tags)
        self.assertTrue(any("historical tag v1.0.0 must not peel to the stable commit" in item
                            for item in errors))
        self.assertTrue(any("inherited v1.0.0 provenance commit changed" in item
                            for item in errors))

    def test_replacement_claim_is_rejected_while_artifacts_are_absent(self):
        proposal = copy.deepcopy(self.proposal)
        proposal["artifact_replacement"]["status"] = "qualified"
        errors = self.validate(proposal=proposal)
        self.assertTrue(any("no replacement artifact set may be claimed" in item
                            for item in errors))

    def test_publication_flag_is_rejected(self):
        proposal = copy.deepcopy(self.proposal)
        proposal["publication"]["published"] = True
        errors = self.validate(proposal=proposal)
        self.assertTrue(any("publication.published must remain false" in item
                            for item in errors))

    def test_removed_tag_object_peel_and_ancestry_mutations_are_rejected(self):
        mutations = (
            ("object", "0" * 40, "tag object changed"),
            ("peeled_commit", STABLE_COMMIT, "peeled commit changed"),
        )
        for tag in proposal_tool.EXPECTED_REMOVED:
            # v1.0.38 has two permissible live shapes (canonical identity or the
            # recorded anomaly), so assert only that a mutation is rejected.
            exact = tag != "v1.0.38"

            def assert_rejected(errors, message):
                if exact:
                    self.assertTrue(any(message in item and tag in item
                                        for item in errors), errors)
                else:
                    self.assertTrue(any(tag in item for item in errors), errors)

            for field, value, message in mutations:
                with self.subTest(tag=tag, field=field):
                    tags = copy.deepcopy(self.tags)
                    tags[tag] = dict(tags[tag], **{field: value})
                    assert_rejected(self.validate(tags=tags), message)
            with self.subTest(tag=tag, field="kind"):
                tags = copy.deepcopy(self.tags)
                tags[tag] = dict(
                    tags[tag],
                    kind="commit" if tags[tag]["kind"] == "tag" else "tag")
                assert_rejected(self.validate(tags=tags), "tag object kind changed")
            with self.subTest(tag=tag, field="ancestor_of_base"):
                tags = copy.deepcopy(self.tags)
                tags[tag] = dict(
                    tags[tag],
                    ancestor_of_base=not tags[tag]["ancestor_of_base"])
                assert_rejected(self.validate(tags=tags),
                                "recorded ancestry does not match")

    def test_removed_source_identity_mutations_are_rejected(self):
        mutations = (
            ("object", "0" * 40),
            ("peeled_commit", "1" * 40),
            ("classification", "wrong-classification"),
            ("provenance", "wrong-provenance"),
        )
        for tag in proposal_tool.EXPECTED_REMOVED:
            for field, value in mutations:
                with self.subTest(tag=tag, field=field):
                    catalog = copy.deepcopy(self.catalog)
                    record = next(item for item in catalog["tags"]
                                  if item["name"] == tag)
                    record[field] = value
                    errors = self.validate(catalog=catalog)
                    self.assertTrue(any(tag in item for item in errors), errors)
            with self.subTest(tag=tag, field="kind"):
                catalog = copy.deepcopy(self.catalog)
                record = next(item for item in catalog["tags"]
                              if item["name"] == tag)
                record["kind"] = ("lightweight" if record["kind"] == "annotated"
                                  else "annotated")
                errors = self.validate(catalog=catalog)
                self.assertTrue(any(tag in item for item in errors), errors)

    def test_removed_canonical_v1038_identity_and_ancestry_are_validated(self):
        identity = self.removed("v1.0.38")["identity"]
        anomaly = self.removed("v1.0.38")["local_anomaly"]
        self.assertEqual(identity["object"], CANONICAL_V1038_COMMIT)
        self.assertEqual(identity["peeled_commit"], CANONICAL_V1038_COMMIT)
        self.assertTrue(identity["ancestor_of_base"])
        self.assertEqual(anomaly["object"], "68ce7f95f264a60a2d50835b47e0f96e71dad131")
        self.assertEqual(anomaly["peeled_commit"], LOCAL_V1038_COMMIT)
        self.assertFalse(anomaly["ancestor_of_base"])
        self.assertTrue(proposal_tool._is_ancestor(
            ROOT, CANONICAL_V1038_COMMIT, self.base))
        self.assertFalse(proposal_tool._is_ancestor(
            ROOT, LOCAL_V1038_COMMIT, self.base))
        self.assertFalse(proposal_tool._is_ancestor(
            ROOT, self.removed("v2.0.15")["identity"]["peeled_commit"], self.base))

        proposal = copy.deepcopy(self.proposal)
        self.removed_in(proposal, "v1.0.38")["identity"][
            "ancestor_of_base"] = False
        errors = self.validate(proposal=proposal)
        self.assertTrue(any("canonical ancestry does not match" in item
                            for item in errors), errors)

        proposal = copy.deepcopy(self.proposal)
        self.removed_in(proposal, "v1.0.38")["identity"][
            "object"] = LOCAL_V1038_COMMIT
        errors = self.validate(proposal=proposal)
        self.assertTrue(any("canonical catalog object changed" in item
                            for item in errors), errors)

    def test_clean_checkout_resolves_to_canonical_v1038_identity(self):
        tags = copy.deepcopy(self.tags)
        tags["v1.0.38"] = {
            "name": "v1.0.38", "exists": True,
            "object": CANONICAL_V1038_COMMIT, "kind": "commit",
            "peeled_commit": CANONICAL_V1038_COMMIT,
            "ancestor_of_base": True,
            "commit_date": "2026-10-20T04:43:32+00:00",
        }
        self.assertEqual(self.validate(tags=tags), [])

    def test_undocumented_local_v1038_divergence_is_rejected(self):
        anomaly = self.removed("v1.0.38")["local_anomaly"]
        tags = copy.deepcopy(self.tags)
        tags["v1.0.38"] = {
            "name": "v1.0.38", "exists": True,
            "object": anomaly["object"], "kind": anomaly["object_kind"],
            "peeled_commit": anomaly["peeled_commit"],
            "ancestor_of_base": anomaly["ancestor_of_base"],
        }
        proposal = copy.deepcopy(self.proposal)
        del self.removed_in(proposal, "v1.0.38")["local_anomaly"]
        errors = self.validate(proposal=proposal, tags=tags)
        self.assertTrue(any("without a recorded local anomaly" in item
                            for item in errors), errors)

        proposal = copy.deepcopy(self.proposal)
        self.removed_in(proposal, "v1.0.38")["local_anomaly"][
            "peeled_commit"] = CANONICAL_V1038_COMMIT
        errors = self.validate(proposal=proposal, tags=tags)
        self.assertTrue(any("local anomaly peeled commit changed" in item
                            for item in errors), errors)

    def removed_in(self, proposal, tag):
        return next(item for item in proposal["removed_public_entries"]
                    if item["tag"] == tag)

    def test_duplicate_display_duplicate_tag_and_fifth_entry_are_rejected(self):
        proposal = copy.deepcopy(self.proposal)
        self.removed_in(proposal, "v2.0.15")["display"] = "1.0.38"
        errors = self.validate(proposal=proposal)
        self.assertTrue(any("displays must be unique" in item for item in errors), errors)
        self.assertTrue(any("display changed or is ambiguous" in item for item in errors),
                        errors)

        proposal = copy.deepcopy(self.proposal)
        self.removed_in(proposal, "v2.0.15")["tag"] = "v1.0.38"
        errors = self.validate(proposal=proposal)
        self.assertTrue(any("tags must be unique" in item for item in errors), errors)

        proposal = copy.deepcopy(self.proposal)
        extra = copy.deepcopy(self.removed_in(proposal, "v1.0.38"))
        extra["tag"] = "v1.0.39"
        extra["display"] = "1.0.39"
        proposal["removed_public_entries"].append(extra)
        errors = self.validate(proposal=proposal)
        self.assertTrue(any("must number exactly four" in item for item in errors), errors)
        self.assertTrue(any("exactly the four approved entries" in item for item in errors),
                        errors)

    def test_inherited_v100_absence_and_retarget_are_rejected(self):
        tags = copy.deepcopy(self.tags)
        tags["v1.0.0"] = {"name": "v1.0.0", "exists": False}
        errors = self.validate(tags=tags)
        self.assertTrue(any("inherited v1.0.0 provenance tag must exist" in item
                            for item in errors), errors)

        tags = copy.deepcopy(self.tags)
        tags["v1.0.0"] = dict(tags["v1.0.0"], object="0" * 40)
        errors = self.validate(tags=tags)
        self.assertTrue(any("inherited v1.0.0 tag object changed" in item
                            for item in errors), errors)

    def test_missing_source_tag_or_catalog_record_is_rejected(self):
        for name in ("v1.0.40", "v3.0.0-alpha.1", "carbonpanel-v2.0.0",
                     "carbonpanel-v2.0.1", "carbonpanel-v2.1.0"):
            with self.subTest(tag=name):
                tags = copy.deepcopy(self.tags)
                tags[name] = {"name": name, "exists": False}
                errors = self.validate(tags=tags)
                self.assertTrue(any(name in item and "does not exist" in item
                                    for item in errors), errors)

        catalog = copy.deepcopy(self.catalog)
        catalog["tags"] = [item for item in catalog["tags"]
                           if item["name"] != "v2.0.15"]
        errors = self.validate(catalog=catalog)
        self.assertTrue(any("v2.0.15 must stay in the provenance catalog" in item
                            for item in errors), errors)

    def test_forbidden_tag_or_route_in_version_index_is_rejected(self):
        index = copy.deepcopy(self.index)
        index["forbidden"] = {"tag": "v1.0.0",
                              "route": "/docs/versions/1.0.0/"}
        errors = self.validate(index=index)
        self.assertTrue(any("forbidden alias v1.0.0" in item for item in errors), errors)
        self.assertTrue(any("forbidden route /docs/versions/1.0.0/" in item
                            for item in errors), errors)

    def test_ct_manifest_drift_is_rejected(self):
        ct_manifest = copy.deepcopy(self.ct_manifest)
        ct_manifest["controller"]["version"] = "9.9.9"
        errors = self.validate(ct_manifest=ct_manifest)
        self.assertTrue(any("CT controller" in item for item in errors), errors)

        ct_manifest = copy.deepcopy(self.ct_manifest)
        ct_manifest["controller"]["ghcr_digest"] = "sha256:" + "0" * 64
        errors = self.validate(ct_manifest=ct_manifest)
        self.assertTrue(any("digest" in item.lower() and "CT controller" in item
                            for item in errors), errors)
        preflight = proposal_tool.preflight_status(
            ROOT, self.proposal, self.tags, self.catalog, self.contract,
            self.index, ct_manifest)
        checks = {item["check"]: item for item in preflight["checks"]}
        self.assertFalse(checks["CT manifest agrees with its trusted source"]["ok"])
        self.assertFalse(checks[
            "proposal validates against recorded provenance"]["ok"])
        self.assertFalse(preflight["ready"])

    def test_audit_records_ancestry_assets_registries_and_ct_dependency(self):
        report = proposal_tool.audit(ROOT)
        self.assertEqual(report["validation_errors"], [])
        self.assertEqual(report["ancestry_base"]["commit"], self.base)
        ancestry = report["tag_ancestry"]
        # A clean checkout resolves v1.0.38 to the canonical identity; this
        # worker's checkout carries the documented local anomaly instead.
        v1038 = self.removed("v1.0.38")
        live = ancestry["v1.0.38"]
        if live["object"] == v1038["identity"]["object"]:
            expected = v1038["identity"]
        else:
            expected = v1038["local_anomaly"]
            self.assertEqual(live["object"], expected["object"])
        self.assertEqual(live["peeled_commit"], expected["peeled_commit"])
        self.assertEqual(live["ancestor_of_base"], expected["ancestor_of_base"])
        self.assertFalse(ancestry["v2.0.15"]["ancestor_of_base"])
        self.assertFalse(ancestry["v3.0.0-beta.3"]["ancestor_of_base"])
        self.assertTrue(ancestry["v3.0.0-beta.4"]["ancestor_of_base"])
        self.assertTrue(ancestry["v1.0.40"]["ancestor_of_base"])
        self.assertEqual(report["published_assets"]["release_asset_count"], 8)
        self.assertEqual(report["published_assets"]["manifest_asset"],
                         "release-manifest.json")
        self.assertEqual(report["registry_tags"]["alpha_preview_digest"],
                         "sha256:5c909828f7fc39bfeef5cb2302af67d1ce603c1182527094f0b621bd497b276c")
        self.assertTrue(report["consumer_dependencies"]["proxmox_controller_ct"]
                        ["agrees_with_trusted_source"])
        self.assertEqual(report["consumer_dependencies"]["proxmox_controller_ct"]
                         ["version"], self.ct_manifest["controller"]["version"])
        self.assertEqual(report["retained_manifests"]["proxmox_controller_ct"]["path"],
                         "deploy/panel/ct/manifest.json")
        self.assertIn("docs/releases/README.md", report["rollback_references"])
        if not self.ct_manifest.get("approved_pin"):
            self.assertIn("deploy/panel/ct/manifest.json", report["rollback_references"])
        self.assertIn("CHANGELOG.md", report["public_timeline_references"])
        self.assertTrue(any("no qualified replacement artifacts" in item
                            for item in report["blockers"]))
        self.assertTrue(any("inherited 2025 v1.0.0 tag" in item
                            for item in report["blockers"]))

    def test_preflight_never_claims_ready_without_replacement_artifacts(self):
        report = proposal_tool.audit(ROOT)["preflight"]
        self.assertFalse(report["ready"])
        checks = {item["check"]: item for item in report["checks"]}
        self.assertTrue(checks["historical tag v1.0.0 is not the replacement alias"]["ok"])
        self.assertFalse(checks["replacement artifacts recorded"]["ok"])
        self.assertFalse(checks[
            "authenticated release assets and both registry indexes verified"]["ok"])

    def test_existing_220_tags_are_detected(self):
        for name in ("v2.2.0", "carbonpanel-v2.2.0"):
            with self.subTest(tag=name):
                tags = copy.deepcopy(self.tags)
                tags[name] = {
                    "name": name, "exists": True, "object": "a" * 40,
                    "kind": "commit", "peeled_commit": "a" * 40,
                    "ancestor_of_base": True,
                }
                errors = self.validate(tags=tags)
                self.assertTrue(any(name in item and "must not exist" in item
                                    for item in errors), errors)

    def test_product_tag_after_the_audit_does_not_change_the_unreleased_snapshot(self):
        tags = copy.deepcopy(self.tags)
        name = "carbonpanel-v2.2.0"
        tags[name] = {"name": name, "exists": True, "object": "a" * 40,
                      "kind": "commit", "peeled_commit": "a" * 40,
                      "ancestor_of_base": False}
        self.assertEqual(self.validate(tags=tags), [])

    def test_preflight_is_not_ready_on_validation_errors(self):
        proposal = copy.deepcopy(self.proposal)
        proposal["publication"]["published"] = True
        preflight = proposal_tool.preflight_status(
            ROOT, proposal, self.tags, self.catalog, self.contract,
            self.index, self.ct_manifest)
        checks = {item["check"]: item for item in preflight["checks"]}
        self.assertFalse(checks[
            "proposal validates against recorded provenance"]["ok"])
        self.assertIn("publication.published",
                      checks["proposal validates against recorded provenance"]["detail"])
        # External verification still fails closed.
        self.assertFalse(checks[
            "authenticated release assets and both registry indexes verified"]["ok"])
        self.assertFalse(preflight["ready"])

    def test_cli_audit_exit_zero_is_not_publication_ready(self):
        def run(command):
            return subprocess.run(
                [sys.executable,
                 str(ROOT / "scripts" / "historical_version_proposal.py"), command],
                cwd=str(ROOT), text=True, capture_output=True, encoding="utf-8",
                errors="replace")

        audit = run("audit")
        self.assertEqual(audit.returncode, 0, audit.stderr)
        validate = run("validate")
        self.assertEqual(validate.returncode, 0, validate.stderr)
        # Audit exit 0 means internally consistent only. Preflight stays the
        # no-go publication gate while the replacement artifacts are absent.
        preflight = run("preflight")
        self.assertEqual(preflight.returncode, 1, preflight.stderr)
        self.assertIn('"ready": false', preflight.stdout.lower())

    def test_private_rollback_manifest_is_local_only(self):
        with tempfile.TemporaryDirectory() as temporary:
            out = Path(temporary) / "rollback.json"
            path = proposal_tool.write_rollback_manifest(ROOT, out)
            data = json.loads(path.read_text(encoding="utf-8"))
        self.assertEqual(data["schema"],
                         "carbonpanel.historical-version-replacement.rollback/v1")
        self.assertEqual(data["scope"], "private-local")
        self.assertEqual(data["pre_change"]["stable"]["tag"], "v1.0.40")
        self.assertEqual(data["pre_change"]["stable"]["commit"], STABLE_COMMIT)
        self.assertEqual(data["refs"]["v1.0.40"]["peeled_commit"], STABLE_COMMIT)
        self.assertFalse(data["public_actions"]["refs_moved"])
        ct_path = "deploy/panel/ct/manifest.json"
        self.assertEqual(data["pre_change"]["files"][ct_path]["sha256"],
                         proposal_tool._sha256(ROOT / ct_path))
        for timeline in ("web/src/lib/changelog.md", "website/src/content/docs/changelog.md",
                         "website/src/pages/index.astro"):
            self.assertIn(timeline, data["pre_change"]["files"])
            self.assertEqual(data["pre_change"]["files"][timeline]["sha256"],
                             proposal_tool._sha256(ROOT / timeline))
        for relative in proposal_tool.PUBLIC_TIMELINE_FILES:
            self.assertIn(relative, data["pre_change"]["files"])
        with self.assertRaises(ValueError):
            proposal_tool.write_rollback_manifest(ROOT, ROOT / "docs" / "website-source.json")


if __name__ == "__main__":
    unittest.main()
