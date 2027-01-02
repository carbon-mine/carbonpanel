# SPDX-License-Identifier: MPL-2.0
"""Classify verified PR changes for presentation checks and the opt-in browser pilot."""

from dataclasses import dataclass
from enum import Enum
import os
import re
import subprocess
from typing import Optional


PRESENTATION_FILES = {
    "website/src/pages/index.astro",
    "website/marketing-public/assets/styles.css",
}
GUIDES = "website/src/content/docs/"
FRONTEND_POLICY = "pilot-internal-tests-v1"
REGULAR_MODES = {"100644", "100755"}
BROWSER_JOBS = "test-frontend-a11y, test-frontend-a11y-cross-engine"


class FrontendScope(Enum):
    FULL = "full"
    INTERNAL_TESTS = "internal_tests"
    INTERNAL_GO = "internal_go"


class FrontendSelection(Enum):
    FULL = "full"
    BROWSERS = "browsers"


@dataclass(frozen=True)
class Change:
    path: str
    regular_unchanged_mode: bool


@dataclass(frozen=True)
class Scope:
    presentation_only: bool
    candidate: FrontendScope
    reason: str
    path_count: Optional[int]


def git(*args):
    return subprocess.check_output(["git", *args], stderr=subprocess.DEVNULL, timeout=30)


def parse_raw_diff(raw):
    """Without rename detection, each raw -z record is a header and one path."""
    fields = raw.decode("utf-8").split("\0")
    if fields.pop() != "" or len(fields) % 2:
        return None
    changes = []
    for i in range(0, len(fields), 2):
        header, path = fields[i:i + 2]
        match = re.fullmatch(r":([0-7]{6}) ([0-7]{6}) [0-9a-f]{40} [0-9a-f]{40} ([ADMT])", header)
        if not match or any(part in ("", ".", "..") for part in path.split("/")):
            return None
        old, new, status = match.groups()
        if (old == "000000") != (status == "A") or (new == "000000") != (status == "D"):
            return None
        # Presentation remains path-only. Frontend candidates must have one
        # regular mode across all present sides, including additions/deletions.
        modes = {old, new} - {"000000"}
        regular = status != "T" and len(modes) == 1 and modes <= REGULAR_MODES
        changes.append(Change(path, regular))
    return changes


def verified_pr_paths(merge_sha, base_sha, head_sha):
    """Keep the module build selector's list-of-strings interface."""
    changes = verified_pr_changes(merge_sha, base_sha, head_sha)
    return None if changes is None else [change.path for change in changes]


def verified_pr_changes(merge_sha, base_sha, head_sha):
    """Return paths and modes from the exact merge tree, or None without evidence."""
    if not all(re.fullmatch(r"[0-9a-f]{40}", sha) for sha in (merge_sha, base_sha, head_sha)):
        return None
    try:
        if git("rev-parse", "HEAD").decode("ascii").strip() != merge_sha:
            return None
        # Read raw parents from the commit so a shallow checkout cannot hide one.
        commit = git("cat-file", "-p", merge_sha)
        parents = [line[7:].decode("ascii") for line in commit.split(b"\n\n", 1)[0].splitlines()
                   if line.startswith(b"parent ")]
        if parents != [base_sha, head_sha]:
            return None
        return parse_raw_diff(git("diff", "--no-ext-diff", "--no-renames", "--raw", "--no-abbrev",
                                  "--ignore-submodules=none", "-z", base_sha, merge_sha, "--"))
    except (OSError, UnicodeError, subprocess.SubprocessError):
        return None


def frontend_candidate(changes):
    if not changes:
        return FrontendScope.FULL, "empty_diff"
    if not all(change.regular_unchanged_mode for change in changes):
        return FrontendScope.FULL, "unsupported_mode"
    go_paths = []
    for change in changes:
        path = change.path
        if path.startswith("knowledge/") and path.endswith(".md"):
            continue
        if not (path.startswith("internal/") and path.endswith(".go")):
            return FrontendScope.FULL, "other_path"
        go_paths.append(path)
    if not go_paths:
        return FrontendScope.FULL, "knowledge_only"
    if all(path.endswith("_test.go") for path in go_paths):
        return FrontendScope.INTERNAL_TESTS, "tests_only"
    return FrontendScope.INTERNAL_GO, "internal_source"


def classify(event, merge_sha, base_sha, head_sha):
    if event != "pull_request":
        return Scope(False, FrontendScope.FULL, "not_pr", None)
    changes = verified_pr_changes(merge_sha, base_sha, head_sha)
    if changes is None:
        return Scope(False, FrontendScope.FULL, "unverified", None)
    presentation_only = bool(changes) and all(
        change.path in PRESENTATION_FILES or
        change.path.startswith(GUIDES) and change.path.endswith((".md", ".mdx"))
        for change in changes
    )
    candidate, reason = frontend_candidate(changes)
    return Scope(presentation_only, candidate, reason, len(changes))


def select_frontend(scope):
    if (scope.candidate is FrontendScope.INTERNAL_TESTS and not scope.presentation_only
            and os.environ.get("GITHUB_EVENT_NAME") == "pull_request"
            and os.environ.get("GITHUB_BASE_REF") == "main"
            and os.environ.get("GITHUB_RUN_ATTEMPT") == "1"
            and os.environ.get("CI_FRONTEND_SELECTION") == FRONTEND_POLICY):
        return FrontendSelection.BROWSERS
    return FrontendSelection.FULL


def main():
    scope = classify(*(os.environ.get(name, "") for name in
                       ("GITHUB_EVENT_NAME", "GITHUB_SHA", "BASE_SHA", "HEAD_SHA")))
    selection = select_frontend(scope)
    print("CI scope: presentation-only PR" if scope.presentation_only else "CI scope: standard event policy")
    with open(os.environ["GITHUB_OUTPUT"], "a", encoding="utf-8") as output:
        print(f"presentation_only={str(scope.presentation_only).lower()}", file=output)
        print(f"frontend_scope={selection.value}", file=output)

    skips = "none" if scope.candidate is FrontendScope.FULL else BROWSER_JOBS
    count = scope.path_count if scope.path_count is not None else "unknown"
    with open(os.environ["GITHUB_STEP_SUMMARY"], "a", encoding="utf-8") as summary:
        print("### Frontend scope", file=summary)
        print(f"- Policy: `{FRONTEND_POLICY}`", file=summary)
        print(f"- Decision: `{selection.value}`", file=summary)
        print(f"- Candidate: `{scope.candidate.value}`", file=summary)
        print(f"- Reason: `{scope.reason}`", file=summary)
        print(f"- Path count: `{count}`", file=summary)
        print(f"- Hypothetical skips: `{skips}`", file=summary)


if __name__ == "__main__":
    main()
