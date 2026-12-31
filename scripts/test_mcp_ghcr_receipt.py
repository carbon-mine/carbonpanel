# SPDX-License-Identifier: MPL-2.0

import copy
import hashlib
import io
import json
import tarfile
import unittest

from scripts import mcp_ghcr_receipt as receipt

SOURCE = "1" * 40
HEAD = "2" * 40
RUN_ID = "100"
ARTIFACT_ID = "200"
REPOSITORY_ID = 1369132627
BASE = "repos/carbon-mine/carbonpanel/actions"
RECORD_TYPE = "application/vnd.buildkit.historyrecord.v0"
INDEX_TYPE = "application/vnd.oci.image.index.v1+json"
MANIFEST_TYPE = "application/vnd.oci.image.manifest.v1+json"
EXPECTED_TAG = "ghcr.io/carbon-mine/carbonpanel-mcp:v0.1.0"


def sha(content):
    return "sha256:" + hashlib.sha256(content).hexdigest()


class PublicationReceiptTests(unittest.TestCase):
    def setUp(self):
        self.members = {}
        self.image_index = self.blob({
            "schemaVersion": 2,
            "mediaType": INDEX_TYPE,
            "manifests": [
                {"platform": {"os": "linux", "architecture": arch}}
                for arch in ("amd64", "arm64")
            ],
        }, "application/json")
        self.image_index["annotations"] = {"vnd.export-build.descriptor.mediatype": INDEX_TYPE}
        self.digest = self.image_index["digest"]
        self.history = {
            "CompletedAt": {"seconds": 1},
            "FrontendAttrs": {
                "build-arg:MCP_ARTIFACT_COMMIT": SOURCE,
                "build-arg:MCP_ARTIFACT_VERSION": "v0.1.0",
                "vcs:revision": SOURCE,
            },
            "Exporters": [{"Type": "image", "Attrs": {"push": "true", "name": EXPECTED_TAG}}],
            "Result": {"Results": {"0": {
                "digest": self.digest, "media_type": INDEX_TYPE, "size": self.image_index["size"],
            }}},
        }
        repo = {"id": REPOSITORY_ID}
        self.run = {
            "id": int(RUN_ID), "workflow_id": 7, "event": "workflow_dispatch",
            "path": ".github/workflows/mcp-dist.yml", "head_branch": "main", "head_sha": SOURCE,
            "status": "completed", "conclusion": "failure", "run_attempt": 1,
            "repository": repo, "head_repository": repo,
        }
        self.job = {
            "name": "Publish immutable GHCR image after trusted-main gate", "status": "completed",
            "steps": [
                {"name": step, "conclusion": "success"}
                for step in (
                    "Push the unique immutable version tag only",
                    "Verify pinned revision/version/labels on BOTH platform configs by digest",
                    "Verify manifest list, both platforms and per-platform ownership labels by digest",
                )
            ],
        }
        self.responses = {
            f"{BASE}/workflows/mcp-dist.yml": {"id": 7},
            f"{BASE}/runs/{RUN_ID}": self.run,
            f"{BASE}/runs/{RUN_ID}/attempts/1/jobs?per_page=100": {
                "total_count": 1, "jobs": [self.job],
            },
        }
        self.artifact_owner = {
            "id": int(RUN_ID), "repository_id": REPOSITORY_ID,
            "head_repository_id": REPOSITORY_ID, "head_branch": "main", "head_sha": SOURCE,
        }
        self.ancestry = (SOURCE, HEAD)
        self.green_ci = SOURCE

    def blob(self, value, media_type):
        content = json.dumps(value).encode()
        digest = sha(content)
        self.members["blobs/" + digest.replace(":", "/")] = content
        return {"mediaType": media_type, "digest": digest, "size": len(content)}

    def archive(self):
        manifest = self.blob({
            "config": self.blob(self.history, RECORD_TYPE),
            "layers": [self.image_index],
        }, MANIFEST_TYPE)
        members = {
            **self.members,
            "oci-layout": b'{"imageLayoutVersion":"1.0.0"}',
            "index.json": json.dumps({"manifests": [manifest]}).encode(),
        }
        result = io.BytesIO()
        with tarfile.open(fileobj=result, mode="w:gz") as archive:
            for name, content in members.items():
                entry = tarfile.TarInfo(name)
                entry.size = len(content)
                archive.addfile(entry, io.BytesIO(content))
        return result.getvalue()

    def verify(self, *, artifact_changes=None, downloaded=None, run_id=RUN_ID, artifact_id=ARTIFACT_ID):
        archive = self.archive()
        artifact = {
            "id": int(ARTIFACT_ID), "expired": False, "size_in_bytes": len(archive),
            "name": "carbon-mine~carbonpanel~EXAMPLE.dockerbuild", "digest": sha(archive),
            "workflow_run": self.artifact_owner,
        }
        artifact.update(artifact_changes or {})
        self.responses[f"{BASE}/artifacts/{ARTIFACT_ID}"] = artifact
        downloads = {f"{BASE}/artifacts/{ARTIFACT_ID}/zip": archive if downloaded is None else downloaded}
        return receipt.verify_publication_receipt(
            HEAD, "v0.1.0", self.digest, run_id, artifact_id,
            github=self.responses.__getitem__,
            download=downloads.__getitem__,
            check_main_ci=lambda source: (source == self.green_ci, "CI result"),
            is_ancestor=lambda source, head: (source, head) == self.ancestry,
        )

    def test_recovers_original_green_source_after_main_advances(self):
        verified = self.verify()
        self.assertEqual((verified["image_source"], verified["dispatch_source"]), (SOURCE, HEAD))

    def test_refuses_missing_receipt_id(self):
        with self.assertRaisesRegex(ValueError, "both"):
            self.verify(run_id="")

    def test_refuses_untrusted_run_ref_and_attempt(self):
        original = copy.deepcopy(self.run)
        for change in ({"head_branch": "preview"}, {"run_attempt": 2}, {"workflow_id": 8}):
            with self.subTest(change=change):
                self.run.update(original)
                self.run.update(change)
                with self.assertRaisesRegex(ValueError, "trusted"):
                    self.verify()

    def test_requires_the_original_push_to_have_succeeded(self):
        self.job["steps"][0]["conclusion"] = "skipped"
        with self.assertRaisesRegex(ValueError, "successful push"):
            self.verify()

    def test_refuses_another_runs_receipt(self):
        with self.assertRaisesRegex(ValueError, "belong"):
            self.verify(artifact_changes={"workflow_run": {**self.artifact_owner, "id": 101}})

    def test_refuses_corrupt_download(self):
        with self.assertRaisesRegex(ValueError, "artifact digest"):
            self.verify(downloaded=b"stale archive")

    def test_refuses_an_unrelated_source_even_with_green_ci(self):
        self.ancestry = (HEAD, HEAD)
        with self.assertRaisesRegex(ValueError, "ancestor"):
            self.verify()

    def test_refuses_a_source_without_exact_main_ci(self):
        self.green_ci = HEAD
        with self.assertRaisesRegex(ValueError, "exact main CI"):
            self.verify()

    def test_refuses_a_record_for_another_tag_or_revision(self):
        self.history["Exporters"][0]["Attrs"]["name"] = EXPECTED_TAG.replace("v0.1.0", "v0.1.1")
        with self.assertRaisesRegex(ValueError, "tag"):
            self.verify()
        self.history["Exporters"][0]["Attrs"]["name"] = EXPECTED_TAG
        self.history["FrontendAttrs"]["build-arg:MCP_ARTIFACT_COMMIT"] = HEAD
        with self.assertRaisesRegex(ValueError, "source"):
            self.verify()

    def test_refuses_a_different_built_digest(self):
        self.history["Result"]["Results"]["0"]["digest"] = "sha256:" + "0" * 64
        with self.assertRaisesRegex(ValueError, "result digest"):
            self.verify()

    def test_refuses_an_index_blob_with_mismatched_digest(self):
        self.members["blobs/" + self.digest.replace(":", "/")] = b"{}"
        with self.assertRaisesRegex(ValueError, "descriptor"):
            self.verify()
