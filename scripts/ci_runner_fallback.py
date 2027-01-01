# SPDX-License-Identifier: MPL-2.0
# This Source Code Form is subject to the terms of the Mozilla Public
# License, v. 2.0. If a copy of the MPL was not distributed with this
# file, You can obtain one at https://mozilla.org/MPL/2.0/.
"""Retry failed CI runs on GitHub-hosted runners after Blacksmith rejects a job.

When Blacksmith blocks new jobs (for example, spend limit or free-tier quota
exhausted), GitHub fails the job before any runner is assigned or step runs
(runner_id is 0/null and steps is empty). Calling rerun-failed-jobs advances
github.run_attempt from 1 to 2, which routes those jobs to ubuntu-24.04.
"""

from __future__ import annotations

import json
import os
import re
import subprocess
import sys
from collections.abc import Callable
from typing import Any

REPO_RE = re.compile(r"^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$")
ANNOTATION_MARKERS = ("blacksmith", "spend limit")

GhRunner = Callable[[list[str]], str]


def run_gh(args: list[str]) -> str:
    result = subprocess.run(
        ["gh", *args],
        check=False,
        capture_output=True,
        text=True,
    )
    if result.returncode != 0:
        detail = (result.stderr or result.stdout).strip()
        raise RuntimeError(f"gh {' '.join(args)} failed (exit {result.returncode}): {detail}")
    return result.stdout


def flatten_jobs(payload: Any) -> list[dict[str, Any]]:
    if isinstance(payload, dict):
        jobs = payload.get("jobs")
        return [job for job in jobs if isinstance(job, dict)] if isinstance(jobs, list) else []
    if isinstance(payload, list):
        flattened: list[dict[str, Any]] = []
        for item in payload:
            flattened.extend(flatten_jobs(item))
        return flattened
    return []


def is_prestart_failure(job: dict[str, Any]) -> bool:
    if job.get("conclusion") != "failure":
        return False
    runner_id = job.get("runner_id")
    if runner_id not in (0, None):
        return False
    runner_name = job.get("runner_name")
    if isinstance(runner_name, str) and runner_name.strip():
        return False
    steps = job.get("steps")
    if isinstance(steps, list) and len(steps) > 0:
        return False
    return True


def has_blacksmith_label(job: dict[str, Any]) -> bool:
    labels = job.get("labels")
    if not isinstance(labels, list):
        return False
    return any(isinstance(label, str) and label.lower().startswith("blacksmith-") for label in labels)


def annotations_indicate_blacksmith_block(annotations: Any) -> bool:
    if not isinstance(annotations, list):
        return False
    for entry in annotations:
        if not isinstance(entry, dict):
            continue
        text = " ".join(str(entry.get(key) or "") for key in ("title", "message")).lower()
        if any(marker in text for marker in ANNOTATION_MARKERS):
            return True
    return False


def flatten_annotations(payload: Any) -> list[dict[str, Any]]:
    if not isinstance(payload, list):
        return []
    entries: list[dict[str, Any]] = []
    for item in payload:
        if isinstance(item, dict):
            entries.append(item)
        elif isinstance(item, list):
            entries.extend(flatten_annotations(item))
    return entries


def find_blacksmith_rejections(
    repo: str,
    jobs: list[dict[str, Any]],
    gh: GhRunner,
) -> list[dict[str, Any]]:
    rejected: list[dict[str, Any]] = []
    for job in jobs:
        if not is_prestart_failure(job):
            continue
        if has_blacksmith_label(job):
            rejected.append(job)
            continue
        job_id = job.get("id")
        if isinstance(job_id, int) and job_id > 0:
            raw = gh([
                "api",
                "--paginate",
                "--slurp",
                f"repos/{repo}/check-runs/{job_id}/annotations",
            ])
            annotations = flatten_annotations(json.loads(raw))
            if annotations_indicate_blacksmith_block(annotations):
                rejected.append(job)
    return rejected


def handle_fallback(
    repo: str,
    run_id: int,
    run_attempt: int,
    gh: GhRunner = run_gh,
) -> bool:
    if not REPO_RE.fullmatch(repo):
        raise ValueError(f"Invalid repository identifier: {repo!r}")
    if run_id <= 0:
        raise ValueError(f"Invalid run ID: {run_id!r}")
    if run_attempt != 1:
        print(f"Skipping fallback for run {run_id}: run_attempt={run_attempt} (only attempt 1 retries).")
        return False

    raw = gh([
        "api",
        "--paginate",
        "--slurp",
        f"repos/{repo}/actions/runs/{run_id}/attempts/{run_attempt}/jobs?per_page=100",
    ])
    jobs = flatten_jobs(json.loads(raw))
    rejected = find_blacksmith_rejections(repo, jobs, gh)
    if not rejected:
        print(f"No Blacksmith pre-start rejections found in run {run_id}; leaving failure as-is.")
        return False

    names = ", ".join(f"{job.get('name', '<unknown>')} (id={job.get('id')})" for job in rejected)
    print(f"Detected Blacksmith pre-start rejection(s) in run {run_id}: {names}")
    print(f"Triggering rerun-failed-jobs for run {run_id} so attempt 2 routes to ubuntu-24.04.")
    gh([
        "api",
        "--method",
        "POST",
        f"repos/{repo}/actions/runs/{run_id}/rerun-failed-jobs",
    ])
    return True


def main() -> int:
    repo = os.environ.get("REPO", "").strip()
    run_id_raw = os.environ.get("RUN_ID", "").strip()
    attempt_raw = os.environ.get("RUN_ATTEMPT", "").strip()
    try:
        run_id = int(run_id_raw)
        run_attempt = int(attempt_raw)
    except ValueError as exc:
        print(f"::error::Invalid RUN_ID or RUN_ATTEMPT: {exc}", file=sys.stderr)
        return 1
    try:
        handle_fallback(repo, run_id, run_attempt)
    except Exception as exc:  # noqa: BLE001 - report actionable failure in workflow log
        print(f"::error::{exc}", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
