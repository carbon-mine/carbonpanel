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
LOGIN = re.compile(r"[A-Za-z0-9](?:[A-Za-z0-9-]{0,38})")
DESIGN_FILES = {"AGENTS.md", "CONTRIBUTING.md", "DESIGN.md", "buf.yaml", "buf.gen.yaml",
                "internal/db/migrations.go"}
PUBLIC_FILES = {"README.md", "assets/logo.svg", "docs/dockerhub-description.json",
                "docs/homepage-artwork.md", "scripts/dockerhub_description.py",
                "scripts/generate_social_cards.py", "scripts/showcase_assets.py",
                "scripts/sync_brand_assets.py", "scripts/generate_brand_icons.py"}
PUBLIC_PATHS = ("landing/", "assets/branding/", "assets/readme/", "assets/showcase/",
                ".github/profile/", "marketing/")
REVIEW_LABELS = {"architecture", "breaking-change", "needs-owner-review", "opinionated",
                 "project-direction", "public-facing"}
OWNER_REASONS = {
    "architecture": "Manual escalation for a shared pattern or architectural change",
    "opinionated": "Manual escalation for an opinionated design choice",
    "project-direction": "Manual escalation for a change to project philosophy or direction",
    "public-facing": "Manual escalation for homepage, branding, or promotional changes",
}
REVIEW_PRIORITY = {"restricted": 0, "unverified": 1, "elevated": 2, "routine": 3}


def request_api(path, *, pages=False, fields=None, timeout=90, quiet_window=False):
    command = ["gh", "api", "--method", "POST" if fields else "GET"]
    if pages:
        command += ["--paginate", "--slurp"]
    command.append(path)
    for key, value in (fields or {}).items():
        command += ["--raw-field", f"{key}={value}"]
    options = {"creationflags": subprocess.CREATE_NO_WINDOW} if quiet_window and sys.platform == "win32" else {}
    response = subprocess.run(command, check=True, capture_output=True, timeout=timeout, **options)
    data = json.loads(response.stdout)
    return [item for page in data for item in page] if pages else data


def read_api(path, *, pages=False):
    return request_api(path, pages=pages)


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


def restricted_signals(paths, labels, owner_reason):
    reasons = []
    if labels & REVIEW_LABELS:
        reasons.append("Owner-review label")
    if paths & DESIGN_FILES or any(p.startswith(("docs/adr/", "docs/design-system/",
                                                 "knowledge/architecture/", "knowledge/decisions/"))
                                   for p in paths):
        reasons.append("Design, architecture, or contributor policy")
    if paths & PUBLIC_FILES or any(p.startswith(PUBLIC_PATHS) for p in paths):
        reasons.append("Homepage, branding, or promotional material")
    if any(p.startswith("proto/") and p.endswith(".proto") for p in paths):
        reasons.append("Public protocol contract")
    if any(p.startswith(".github/workflows/") for p in paths):
        reasons.append("CI or publication workflow")
    if owner_reason is not None:
        reasons.append(OWNER_REASONS[owner_reason])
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


def inspect(repo, number, known_external_id, api=read_api, *, expected_head=None, owner_reason=None):
    endpoint = f"repos/{repo}/pulls/{number}"
    result = {"number": number, "head": None, "base": None, "draft": None,
              "reasons": [], "file_scope_complete": False,
              "file_count": None, "compare_url": None, "sensitivity": "unverified"}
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
        paths = paths_from(files)
        restricted = restricted_signals(paths, labels, owner_reason)
        result["reasons"].extend(restricted)
        areas = {p.split("/", 1)[0] for p in paths if "/" in p}
        if len(paths) >= 25 and len(areas) >= 3:
            result["reasons"].append("Broad changes across repository areas")
        result["sensitivity"] = "routine"
        if restricted:
            result["sensitivity"] = "restricted"
        elif result["reasons"]:
            result["sensitivity"] = "elevated"
        result["file_scope_complete"] = True
        result["file_count"] = len(files)
        result["compare_url"] = f"https://github.com/{repo}/compare/{result['base']}...{result['head']}"
    except (KeyError, TypeError, ValueError, OSError, subprocess.SubprocessError):
        result["reasons"].append("PR evidence incomplete or changed during inspection")
    return result


def post_review_request(endpoint, reviewer):
    return request_api(endpoint + "/requested_reviewers", fields={"reviewers[]": reviewer})


def request_owner_review(repo, row, reviewer, api=read_api, post=post_review_request):
    if not row["file_scope_complete"] or row["sensitivity"] not in {"elevated", "restricted"}:
        return "refused: owner review requires a complete escalated pull request"
    endpoint = f"repos/{repo}/pulls/{row['number']}"
    expected = row["head"], row["base"]
    try:
        before = api(endpoint)
        if before["state"] != "open" or revisions(before) != expected:
            return "refused: pull request changed after the scan"
        login = reviewer.casefold()
        if (before.get("user") or {}).get("login", "").casefold() == login:
            return "refused: the pull request author cannot review their own change"
        if any(user["login"].casefold() == login for user in before["requested_reviewers"]):
            return "already requested"
        after = post(endpoint, reviewer)
        if after["state"] != "open" or revisions(after) != expected:
            return "unconfirmed: pull request changed during the request"
        if any(user["login"].casefold() == login for user in after["requested_reviewers"]):
            return "requested"
    except (KeyError, AttributeError, TypeError, ValueError, OSError, subprocess.SubprocessError):
        pass
    return "unconfirmed: check GitHub for the review request"


def render(repo, results):
    print("# Contributor review triage")
    print()
    if not results:
        print("No open pull requests.")
    for row in sorted(results, key=lambda item: (REVIEW_PRIORITY[item["sensitivity"]], item["number"])):
        print(f"- [#{row['number']}](https://github.com/{repo}/pull/{row['number']})"
              f" at {row['head'] or 'unverified head'}")
        if row["file_scope_complete"]:
            print(f"  - [{row['file_count']} changed files in the exact base and head comparison]"
                  f"({row['compare_url']})")
        if row["reasons"]:
            print(f"  - Owner review ({row['sensitivity']}) · " + " · ".join(row["reasons"]))
        else:
            print("  - Standard review · no automated escalation signal")
        if "review_request" in row:
            print(f"  - GitHub review request: {row['review_request']}")
    print()
    print("Compare the rationale and affected contracts with the current architecture before acting.")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--repo", default="carbon-mine/carbonpanel", help="GitHub owner/repository")
    parser.add_argument("--pr", type=int, help="Inspect a single PR instead of all open PRs")
    parser.add_argument("--expected-head", help="Refuse a single PR unless its head matches this full Git SHA")
    parser.add_argument("--owner-reason", choices=OWNER_REASONS,
                        help="Escalate a single PR after inspecting its content")
    parser.add_argument("--request-owner-review", metavar="LOGIN",
                        help="Request an owner review on a pinned, escalated PR")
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
    if args.owner_reason is not None and args.pr is None:
        parser.error("--owner-reason requires --pr")
    if args.request_owner_review is not None and (
        args.expected_head is None or not LOGIN.fullmatch(args.request_owner_review)
    ):
        parser.error("--request-owner-review requires --expected-head and a GitHub login")
    try:
        numbers = [args.pr] if args.pr is not None else [
            pr["number"] for pr in read_api(f"repos/{args.repo}/pulls?state=open&per_page=100", pages=True)
        ]
    except (KeyError, TypeError, ValueError, OSError, subprocess.SubprocessError):
        print("Could not list open pull requests. Check GitHub CLI access and rerun.", file=sys.stderr)
        return 1
    with ThreadPoolExecutor(max_workers=4) as workers:
        rows = list(workers.map(lambda number: inspect(
            args.repo, number, args.known_external_id,
            expected_head=args.expected_head, owner_reason=args.owner_reason,
        ), numbers))
    failed_request = False
    if args.request_owner_review is not None:
        row = rows[0]
        row["review_request"] = request_owner_review(args.repo, row, args.request_owner_review)
        failed_request = row["review_request"] not in {"requested", "already requested"}
    if args.json:
        print(json.dumps(rows, indent=2))
    else:
        render(args.repo, rows)
    return int(failed_request or any(not row["file_scope_complete"] for row in rows))


if __name__ == "__main__":
    raise SystemExit(main())
