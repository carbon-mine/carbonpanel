#!/usr/bin/env python3
# SPDX-License-Identifier: MPL-2.0
"""Verify the historical GitHub Actions publication of an immutable MCP tag."""

from __future__ import annotations

import argparse
import gzip
import hashlib
import io
import json
import re
import subprocess
import sys
import tarfile

from scripts.releases import release
from .validate_mcp_server_json import EXPECTED_IMAGE, EXPECTED_REPO_ID, SEMVER_RE

ACTIONS = "repos/carbon-mine/carbonpanel/actions"
WORKFLOW = "mcp-dist.yml"
REPOSITORY_ID = int(EXPECTED_REPO_ID)
PUBLISH_JOB = "Publish immutable GHCR image after trusted-main gate"
PUBLISH_STEPS = (
    "Push the unique immutable version tag only",
    "Verify pinned revision/version/labels on BOTH platform configs by digest",
    "Verify manifest list, both platforms and per-platform ownership labels by digest",
)
INDEX = "application/vnd.oci.image.index.v1+json"
MANIFEST = "application/vnd.oci.image.manifest.v1+json"
HISTORY = "application/vnd.buildkit.historyrecord.v0"
PLATFORMS = {("linux", "amd64"), ("linux", "arm64")}
MAX_ARTIFACT = 8 << 20
MAX_ARCHIVE = 64 << 20


def require(ok, message):
    if not ok:
        raise ValueError(message)


def full_sha(value):
    return isinstance(value, str) and re.fullmatch(r"[0-9a-f]{40}", value) is not None


def sha256(data):
    return "sha256:" + hashlib.sha256(data).hexdigest()


def github_json(path):
    return json.loads(release.github("api", path))


def download_artifact(path):
    return subprocess.check_output(["gh", "api", path], cwd=release.ROOT, timeout=60)


def git_ancestor(source, head):
    return subprocess.run(
        ["git", "merge-base", "--is-ancestor", source, head],
        cwd=release.ROOT, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL,
        check=False,
    ).returncode == 0


def verify_history(archive_bytes, source, version, digest):
    # Bound decompression and read typed OCI members in memory. The receipt
    # carries build traces too, but the verification never reads their contents.
    with gzip.GzipFile(fileobj=io.BytesIO(archive_bytes)) as compressed:
        expanded = compressed.read(MAX_ARCHIVE + 1)
    require(len(expanded) <= MAX_ARCHIVE, "build record exceeds the expanded size limit")

    with tarfile.open(fileobj=io.BytesIO(expanded), mode="r:") as archive:
        members = {}
        for entry in archive:
            if entry.isdir():
                continue
            require(entry.isfile() and entry.name not in members, "ambiguous build record member")
            members[entry.name] = entry

        def read(name):
            entry = members.get(name)
            require(entry is not None, "missing build record member")
            return archive.extractfile(entry).read()

        def blob(descriptor, media_type):
            expected = descriptor["digest"]
            require(descriptor["mediaType"] == media_type and release.valid_digest(expected),
                    "invalid build record descriptor")
            data = read("blobs/" + expected.replace(":", "/", 1))
            require(len(data) == descriptor["size"] and sha256(data) == expected,
                    "build record descriptor does not match its blob")
            return json.loads(data)

        layout = json.loads(read("oci-layout"))
        require(layout["imageLayoutVersion"] == "1.0.0", "invalid build record OCI layout")
        manifests = json.loads(read("index.json"))["manifests"]
        require(len(manifests) == 1, "ambiguous build record manifest")
        manifest = blob(manifests[0], MANIFEST)
        record = blob(manifest["config"], HISTORY)

        exporters = record["Exporters"]
        require(len(exporters) == 1 and exporters[0]["Type"] == "image"
                and exporters[0]["Attrs"]["push"] == "true"
                and exporters[0]["Attrs"]["name"] == f"{EXPECTED_IMAGE}:{version}",
                "build record did not push the exact canonical tag")
        attrs = record["FrontendAttrs"]
        require(attrs["build-arg:MCP_ARTIFACT_VERSION"] == version
                and attrs["build-arg:MCP_ARTIFACT_COMMIT"] == attrs["vcs:revision"] == source,
                "build record version or source does not match the historical run")
        require(record["CompletedAt"] and not record.get("Error"), "build record did not complete")

        result = record["Result"]
        results = result["Results"]
        require(isinstance(results, dict) and set(results) == {"0"}
                and results["0"]["digest"] == digest and results["0"]["media_type"] == INDEX
                and result.get("ResultDeprecated", results["0"]) == results["0"],
                "build result digest does not match the immutable tag")
        index_layers = [
            layer for layer in manifest["layers"]
            if layer.get("annotations", {}).get("vnd.export-build.descriptor.mediatype") == INDEX
        ]
        require(len(index_layers) == 1 and index_layers[0]["digest"] == digest
                and index_layers[0]["size"] == results["0"]["size"],
                "build record did not export the requested OCI index")
        index = blob(index_layers[0], "application/json")
        require(index["mediaType"] == INDEX, "build record did not export an OCI index")
        platforms = [
            (item.get("platform", {}).get("os"), item.get("platform", {}).get("architecture"))
            for item in index["manifests"]
            if item.get("platform", {}).get("os") == "linux"
        ]
        require(len(platforms) == len(PLATFORMS) and set(platforms) == PLATFORMS,
                "build record must identify both published Linux platforms")


def verify_publication_receipt(
    head, version, digest, run_id, artifact_id, *,
    github=github_json, download=download_artifact,
    check_main_ci=release.exact_main_ci_verified, is_ancestor=git_ancestor,
):
    require(full_sha(head) and SEMVER_RE.fullmatch(version) and release.valid_digest(digest),
            "expected a full current commit, artifact version and immutable digest")
    require(all(re.fullmatch(r"[1-9][0-9]*", value) for value in (run_id, artifact_id)),
            "both original publication run and artifact IDs are required")
    run = github(f"{ACTIONS}/runs/{run_id}")
    workflow = github(f"{ACTIONS}/workflows/{WORKFLOW}")
    source = run["head_sha"]
    require(
        run["id"] == int(run_id) and run["workflow_id"] == workflow["id"]
        and run["path"] == f".github/workflows/{WORKFLOW}"
        and run["event"] == "workflow_dispatch" and run["head_branch"] == "main"
        and run["run_attempt"] == 1 and run["status"] == "completed"
        and run["conclusion"] in {"success", "failure"}
        and run["repository"]["id"] == run["head_repository"]["id"] == REPOSITORY_ID
        and full_sha(source),
        "expected a completed first-attempt publication from trusted main",
    )
    require(is_ancestor(source, head), "original publication is not an ancestor of the current pin")
    verified, _ = check_main_ci(source)
    require(verified, "original publication source lacks successful exact main CI")

    jobs = github(f"{ACTIONS}/runs/{run_id}/attempts/1/jobs?per_page=100")
    require(jobs["total_count"] == len(jobs["jobs"]), "historical publication job list is incomplete")
    publishers = [job for job in jobs["jobs"] if job["name"] == PUBLISH_JOB]
    require(len(publishers) == 1 and publishers[0]["status"] == "completed",
            "expected one completed historical publication job")
    for name in PUBLISH_STEPS:
        matching = [step for step in publishers[0]["steps"] if step["name"] == name]
        require(len(matching) == 1 and matching[0]["conclusion"] == "success",
                "historical job must prove a successful push and platform identity checks")

    artifact = github(f"{ACTIONS}/artifacts/{artifact_id}")
    owner = artifact["workflow_run"]
    require(
        artifact["id"] == int(artifact_id) and artifact["expired"] is False
        and artifact["name"].endswith(".dockerbuild")
        and owner["id"] == int(run_id) and owner["head_branch"] == "main"
        and owner["repository_id"] == owner["head_repository_id"] == REPOSITORY_ID
        and owner["head_sha"] == source,
        "build record must be unexpired and belong to the original trusted main run",
    )
    require(0 < artifact["size_in_bytes"] <= MAX_ARTIFACT and release.valid_digest(artifact["digest"]),
            "invalid publication artifact size or digest")
    data = download(f"{ACTIONS}/artifacts/{artifact_id}/zip")
    require(len(data) == artifact["size_in_bytes"] and sha256(data) == artifact["digest"],
            "downloaded artifact digest or size does not match GitHub")
    verify_history(data, source, version, digest)

    return {"image_source": source, "dispatch_source": head, "digest": digest,
            "publication_run": run_id,
            "publication_artifact": artifact_id, "receipt_digest": artifact["digest"]}


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    for name in ("head", "version", "digest", "run-id", "artifact-id"):
        parser.add_argument(f"--{name}", required=True)
    args = parser.parse_args()
    try:
        evidence = verify_publication_receipt(
            args.head, args.version, args.digest, args.run_id, args.artifact_id,
        )
    except (OSError, ValueError, TypeError, KeyError, EOFError, tarfile.TarError,
            subprocess.SubprocessError) as error:
        print(f"MCP publication receipt refused: {error}", file=sys.stderr)
        return 1
    print(json.dumps(evidence, indent=2))
    release.write_output(evidence)
    return 0


if __name__ == "__main__":
    sys.exit(main())
