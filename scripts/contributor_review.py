# SPDX-License-Identifier: MPL-2.0
"""Manually screen open pull requests for possible owner review."""

import argparse
from concurrent.futures import ThreadPoolExecutor
import json
import re
import subprocess
import sys


REPO = re.compile(r"[A-Za-z0-9][A-Za-z0-9_.-]*/[A-Za-z0-9][A-Za-z0-9_.-]*")
SHA = re.compile(r"[a-f0-9]{40}")
DESIGN_FILES = {"AGENTS.md", "CONTRIBUTING.md", "DESIGN.md", "buf.yaml", "buf.gen.yaml",
                "internal/db/migrations.go"}
REVIEW_LABELS = {"architecture", "breaking-change", "needs-owner-review"}


def read_api(path, *, pages=False):
    command = ["gh", "api", "--method", "GET"]
    if pages:
        command += ["--paginate", "--slurp"]
    command += [path]
    response = subprocess.run(command, check=True, capture_output=True, timeout=90)
    data = json.loads(response.stdout)
    return [item for page in data for item in page] if pages else data


def revisions(pr):
    head = pr["head"]["sha"]
    base = pr["base"]["sha"]
    if not SHA.fullmatch(head) or not SHA.fullmatch(base):
        raise ValueError("Invalid PR revision")
    return head, base


def paths_from(entries):
    paths = set()
    for item in entries:
        names = [item["filename"]]
        if item["status"] == "renamed":
            names.append(item["previous_filename"])
        for name in names:
            if not name or any(part in {"", ".", ".."} for part in name.split("/")):
                raise ValueError("Invalid PR file path")
            paths.add(name)
    return paths


def design_signals(paths, labels):
    reasons = []
    if labels & REVIEW_LABELS:
        reasons.append("Owner-review label")
    if paths & DESIGN_FILES or any(p.startswith(("docs/adr/", "knowledge/architecture/"))
                                   for p in paths):
        reasons.append("Design, architecture, or contributor policy")
    if any(p.startswith("proto/") and p.endswith(".proto") for p in paths):
        reasons.append("Public protocol contract")
    if any(p.startswith(".github/workflows/") for p in paths):
        reasons.append("CI or publication workflow")
    areas = {p.split("/", 1)[0] for p in paths if "/" in p}
    if len(paths) >= 25 and len(areas) >= 3:
        reasons.append("Broad changes across repository areas")
    return reasons


def contributor_signal(pr, known_external_id):
    author = pr.get("user") or {}
    account = author.get("id")
    if author.get("type") == "User" and isinstance(account, int) and account > 0:
        if pr.get("author_association") in {"OWNER", "MEMBER"}:
            return None
        if account == known_external_id:
            return None
    return "External or unverified contributor"


def inspect(repo, number, known_external_id, api=read_api, *, expected_head=None):
    endpoint = f"repos/{repo}/pulls/{number}"
    result = {"number": number, "head": None, "base": None, "draft": None,
              "reasons": [], "file_scope_complete": False,
              "file_count": None, "compare_url": None}
    try:
        before = api(endpoint)
        result["head"], result["base"] = revisions(before)
        result["draft"] = before["draft"]
        if before["state"] != "open":
            raise ValueError("PR is no longer open")
        if expected_head is not None and result["head"] != expected_head:
            result["reasons"].append("PR head differs from the requested revision")
            return result
        association = contributor_signal(before, known_external_id)
        if association:
            result["reasons"].append(association)
        files = api(endpoint + "/files?per_page=100", pages=True)
        after = api(endpoint)
        if (after["state"] != "open" or revisions(after) != revisions(before)
                or before["changed_files"] != after["changed_files"]
                or after["changed_files"] != len(files)
                or len({item["filename"] for item in files}) != len(files)):
            raise ValueError("Incomplete or stale file list")
        final_association = contributor_signal(after, known_external_id)
        if final_association and final_association not in result["reasons"]:
            result["reasons"].append(final_association)
        labels = {label["name"].casefold() for label in after["labels"]}
        result["draft"] = after["draft"]
        result["reasons"].extend(design_signals(paths_from(files), labels))
        result["file_scope_complete"] = True
        result["file_count"] = len(files)
        result["compare_url"] = f"https://github.com/{repo}/compare/{result['base']}...{result['head']}"
    except (KeyError, TypeError, ValueError, OSError, subprocess.SubprocessError):
        result["reasons"].append("PR evidence incomplete or changed during inspection")
    return result


def render(repo, results):
    print("# Contributor review triage")
    print()
    if not results:
        print("No open pull requests.")
    for row in sorted(results, key=lambda item: (not item["reasons"], item["number"])):
        print(f"- [#{row['number']}](https://github.com/{repo}/pull/{row['number']})"
              f" at {row['head'] or 'unverified head'}")
        if row["file_scope_complete"]:
            print(f"  - [{row['file_count']} changed files in the exact base and head comparison]"
                  f"({row['compare_url']})")
        if row["reasons"]:
            print("  - Owner review · " + " · ".join(row["reasons"]))
        else:
            print("  - Standard review · no automated escalation signal")
    print()
    print("Compare the rationale and affected contracts with the current architecture before acting.")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--repo", default="carbon-mine/carbonpanel", help="GitHub owner/repository")
    parser.add_argument("--pr", type=int, help="Inspect a single PR instead of all open PRs")
    parser.add_argument("--expected-head", help="Refuse a single PR unless its head matches this full Git SHA")
    parser.add_argument("--known-external-id", type=int,
                        help="An owner-confirmed numeric GitHub account ID for this run only")
    parser.add_argument("--json", action="store_true", help="Write structured results to stdout")
    args = parser.parse_args()
    if not REPO.fullmatch(args.repo):
        parser.error("--repo must be a GitHub owner/repository")
    if (args.pr is not None and args.pr <= 0
            or args.known_external_id is not None and args.known_external_id <= 0):
        parser.error("PR numbers and account IDs must be positive")
    if args.expected_head is not None and (args.pr is None or not SHA.fullmatch(args.expected_head)):
        parser.error("--expected-head requires --pr and a full lowercase Git SHA")
    try:
        numbers = [args.pr] if args.pr is not None else [
            pr["number"] for pr in read_api(f"repos/{args.repo}/pulls?state=open&per_page=100", pages=True)
        ]
    except (KeyError, TypeError, ValueError, OSError, subprocess.SubprocessError):
        print("Could not list open pull requests. Check GitHub CLI access and rerun.", file=sys.stderr)
        return 1
    with ThreadPoolExecutor(max_workers=4) as workers:
        rows = list(workers.map(lambda number: inspect(
            args.repo, number, args.known_external_id, expected_head=args.expected_head
        ), numbers))
    if args.json:
        print(json.dumps(rows, indent=2))
    else:
        render(args.repo, rows)
    return int(any(not row["file_scope_complete"] for row in rows))


if __name__ == "__main__":
    raise SystemExit(main())
