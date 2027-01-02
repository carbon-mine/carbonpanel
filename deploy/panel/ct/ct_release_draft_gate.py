#!/usr/bin/env python3
# SPDX-License-Identifier: MPL-2.0
"""Guarded checks for attaching controller-ct assets to an existing Stable
product release.

The target is an existing PUBLIC product release (not a draft, not a
standalone controller-ct prerelease). The release-id API URL comes from the
authenticated `gh release view` JSON (GraphQL sees the release object) and
must be an immutable /releases/<id> URL. CT assets are uploaded only when
missing; an existing CT asset with a different digest is a hard failure; an
existing CT asset with the same digest is a resume/no-op. Non-CT product
assets must remain byte-identical.
"""
import argparse
import json
import re
import sys

CT_ASSET_NAMES = (
    "carbonpanel-controller-ct.tar.zst",
    "carbonpanel-controller-ct.tar.zst.sha256",
    "package-receipt.json",
)
RELEASE_ID_URL = re.compile(r"https://api\.github\.com/repos/[^/]+/[^/]+/releases/\d+")


class GateError(RuntimeError):
    pass


def _parse_assets(assets_text):
    got = {}
    for line in assets_text.splitlines():
        line = line.strip()
        if not line:
            continue
        name, _, digest = line.partition(" ")
        if not name or not digest:
            raise GateError("malformed asset line: " + line)
        if name in got:
            raise GateError("duplicate release asset: " + name)
        got[name] = digest
    return got


def stable_release_target(view, product_tag, product_commit, tag_commit):
    """Validate the existing public Stable product release identity."""
    if not isinstance(view, dict):
        raise GateError("release view is not a JSON object")
    if view.get("isDraft") is not False:
        raise GateError("target release is a draft; refusing to mutate")
    if view.get("isPrerelease") is not False:
        raise GateError("target release is a prerelease; refusing to mutate")
    if view.get("tagName") != product_tag:
        raise GateError("release tag does not match the Stable product tag")
    if not re.fullmatch(r"[0-9a-f]{40}", product_commit) or tag_commit != product_commit:
        raise GateError("release target commit does not match the Stable product commit")
    api = view.get("apiUrl") or ""
    if RELEASE_ID_URL.fullmatch(api) is None:
        raise GateError("release apiUrl is not an immutable release-id API URL")
    return api


def expected_ct_assets(archive_sha, checksum_sha, receipt_sha):
    for name, value in (("archive", archive_sha), ("checksum", checksum_sha), ("receipt", receipt_sha)):
        if re.fullmatch(r"[0-9a-f]{64}", value or "") is None:
            raise GateError(name + " sha256 must be 64 hex chars")
    return {
        CT_ASSET_NAMES[0]: "sha256:" + archive_sha,
        CT_ASSET_NAMES[1]: "sha256:" + checksum_sha,
        CT_ASSET_NAMES[2]: "sha256:" + receipt_sha,
    }


def plan_ct_asset_uploads(assets_text, archive_sha, checksum_sha, receipt_sha):
    """Return CT assets that must be uploaded; fail closed on incompatible assets."""
    expected = expected_ct_assets(archive_sha, checksum_sha, receipt_sha)
    current = _parse_assets(assets_text)
    uploads = []
    for name, digest in expected.items():
        if name not in current:
            uploads.append(name)
            continue
        if current[name] != digest:
            raise GateError("existing release asset digest mismatch: " + name)
    return {"upload": uploads, "skip_identical": [n for n in expected if n not in uploads], "expected": expected}


def verify_ct_assets_present(assets_text, archive_sha, checksum_sha, receipt_sha):
    expected = expected_ct_assets(archive_sha, checksum_sha, receipt_sha)
    current = _parse_assets(assets_text)
    for name, digest in expected.items():
        if name not in current:
            raise GateError("missing CT release asset: " + name)
        if current[name] != digest:
            raise GateError("release asset digest mismatch: " + name)
    return dict(sorted(expected.items()))


def verify_product_assets_preserved(before_assets_text, after_assets_text):
    """Non-CT product assets present before must remain byte-identical after."""
    before = _parse_assets(before_assets_text)
    after = _parse_assets(after_assets_text)
    ct = set(CT_ASSET_NAMES)
    for name, digest in before.items():
        if name in ct:
            continue
        if name not in after:
            raise GateError("existing product asset missing after CT attach: " + name)
        if after[name] != digest:
            raise GateError("existing product asset digest changed: " + name)
    return sorted(name for name in before if name not in ct)


def main(argv=None):
    p = argparse.ArgumentParser(description=__doc__)
    sub = p.add_subparsers(dest="command", required=True)
    t = sub.add_parser("stable-release", help="validate the public Stable product release and print its release-id API URL")
    t.add_argument("--view", required=True, help="JSON from gh release view --json ...")
    t.add_argument("--product-tag", required=True)
    t.add_argument("--product-commit", required=True)
    t.add_argument("--tag-commit", required=True, help="commit resolved from the remote Git tag")
    a = sub.add_parser("plan-uploads", help="plan missing CT asset uploads; fail on incompatible existing assets")
    a.add_argument("--assets", required=True, help="newline-separated '<name> <digest>' from gh api")
    a.add_argument("--archive-sha", required=True)
    a.add_argument("--checksum-sha", required=True)
    a.add_argument("--receipt-sha", required=True)
    v = sub.add_parser("verify-assets", help="verify exact CT release asset names and digests are present")
    v.add_argument("--assets", required=True)
    v.add_argument("--archive-sha", required=True)
    v.add_argument("--checksum-sha", required=True)
    v.add_argument("--receipt-sha", required=True)
    pr = sub.add_parser("verify-preserved", help="verify non-CT product assets were preserved")
    pr.add_argument("--before", required=True)
    pr.add_argument("--after", required=True)
    args = p.parse_args(argv)
    try:
        if args.command == "stable-release":
            print(stable_release_target(json.loads(args.view), args.product_tag, args.product_commit, args.tag_commit))
        elif args.command == "plan-uploads":
            print(json.dumps(plan_ct_asset_uploads(args.assets, args.archive_sha,
                                                   args.checksum_sha, args.receipt_sha),
                             sort_keys=True))
        elif args.command == "verify-assets":
            print(json.dumps(verify_ct_assets_present(args.assets, args.archive_sha,
                                                      args.checksum_sha, args.receipt_sha),
                             sort_keys=True))
        else:
            print(json.dumps(verify_product_assets_preserved(args.before, args.after)))
    except (GateError, ValueError, TypeError) as exc:
        print("error: " + str(exc), file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main())
