#!/usr/bin/env python3
# SPDX-License-Identifier: MPL-2.0
"""Audit and validate the owner-approved historical version replacement.

The replacement is a Nightly-only PROPOSAL. It maps public display labels onto
existing, verified source identities:

    1.0.40            -> proposed 1.0.0            (published artifacts unchanged)
    3.0.0-alpha.1     -> proposed 2.0.0-preview.1  (GHCR preview unchanged)
    carbonpanel-v2.0.0 -> proposed 2.0.0           (source-only tag unchanged)

It removes four entries from the Carbon Panel public timeline without deleting
their provenance. Nothing here moves a ref, publishes an asset, edits a registry,
creates a redirect or changes the live site. The tool is read-only except for the
explicit ``rollback-manifest`` command, which refuses tracked paths.
"""
import argparse
import hashlib
import json
from pathlib import Path
import re
import subprocess
import sys
from datetime import datetime, timezone

_ROOT = Path(__file__).resolve().parents[2]
if not __package__:
    sys.path.insert(0, str(_ROOT))
from deploy.panel.ct import proxmox_controller_ct

ROOT = _ROOT
PROPOSAL_PATH = "docs/plans/historical-version-replacement.json"
PLAN_PATH = "docs/plans/historical-version-replacement.md"
CATALOG_PATH = "docs/release-history.json"
CONTRACT_PATH = "docs/website-source.json"
INDEX_PATH = "docs/version-index.json"
CT_MANIFEST_PATH = "deploy/panel/ct/manifest.json"
LEGACY_CT_MANIFEST_PATH = "packaging/proxmox-controller-ct/manifest.json"
CHANGELOG_PATH = "CHANGELOG.md"
CHANGELOG_SOURCE_PATH = "docs/changelog-source.json"
EXCLUDED = ("1.0.38", "3.0.0-beta.4", "2.0.15", "3.0.0-beta.3")
EXPECTED_TIMELINE = ("1.0.0", "2.0.0-preview.1", "2.0.0", "2.0.1", "2.1.0", "2.2.0")
EXPECTED_REMOVED = {
    "v1.0.38": "carbonpanel-source-only",
    "v3.0.0-beta.4": "upstream-name-collision",
    "v2.0.15": "upstream-identical",
    "v3.0.0-beta.3": "upstream-identical",
}
EXPECTED_REMOVED_DISPLAYS = {
    "v1.0.38": "1.0.38",
    "v3.0.0-beta.4": "3.0.0-beta.4",
    "v2.0.15": "2.0.15",
    "v3.0.0-beta.3": "3.0.0-beta.3",
}
RETIRED_TAG_NAMES = frozenset(EXPECTED_REMOVED)
# These historical refs are inherited or retired from the public repository.
# Their canonical identities are recorded in the proposal and provenance
# catalog, so a clean public checkout may legitimately lack the live refs.
RECORDED_HISTORICAL_TAGS = frozenset(EXPECTED_REMOVED) | {"v1.0.0"}
CATALOG_KIND_TO_OBJECT_KIND = {
    "annotated": "tag",
    "lightweight": "commit",
}
FORBIDDEN_TAGS = ("v1.0.0", "carbonpanel-v1.0.0",
                  "v2.0.0-preview.1", "carbonpanel-v2.0.0-preview.1")
FORBIDDEN_ROUTES = ("/docs/versions/1.0.0/", "/docs/versions/2.0.0-preview.1/")
PUBLIC_TIMELINE_FILES = (
    CHANGELOG_PATH,
    "website/src/content/docs/changelog.md",
    "web/src/lib/changelog.md",
    "website/src/pages/index.astro",
)
ROLLBACK_REFERENCE_FILES = (
    ".github/workflows/upgrade-rehearsal.yml",
    ".github/workflows/qualify-panel-systemd.yml",
    ".github/workflows/cd.yml",
    "docs/releases/README.md",
    CONTRACT_PATH,
    INDEX_PATH,
    CT_MANIFEST_PATH,
    "scripts/release.py",
    "scripts/docker_readable_aliases.py",
    "scripts/upgrade_rehearsal_ci.py",
)
SHA = re.compile(r"^[0-9a-f]{40}$")
DIGEST = re.compile(r"^sha256:[0-9a-f]{64}$")
SEMVER = re.compile(r"^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)"
                    r"(?:-([0-9A-Za-z-]+(?:\.[0-9A-Za-z-]+)*))?$")


def _ct_manifest_path(root):
    # --root can point at a pre-move checkout. Ignore leftover bytecode, but
    # never let an old manifest mask a partial or mixed deployment package.
    if not (Path(root) / LEGACY_CT_MANIFEST_PATH).is_file():
        return CT_MANIFEST_PATH
    current = (Path(root) / CT_MANIFEST_PATH).parent
    if current.exists() and any(p.name != "__pycache__" for p in current.iterdir()):
        raise ValueError("mixed controller CT layouts in audited checkout")
    return LEGACY_CT_MANIFEST_PATH


def _read(root, relative):
    return (Path(root) / relative).read_text(encoding="utf-8")


def _git(root, *args, check=True):
    return subprocess.run(
        ["git", *args], cwd=str(root), text=True, capture_output=True,
        encoding="utf-8", errors="replace", check=check)


def _sha256(path):
    return hashlib.sha256(Path(path).read_bytes()).hexdigest()


def _is_ancestor(root, commit, base):
    """Return whether ``commit`` is reachable from the recorded audit base."""
    if not isinstance(commit, str) or not isinstance(base, str):
        return False
    return _git(root, "merge-base", "--is-ancestor", commit, base,
                check=False).returncode == 0


def load(root=ROOT):
    return json.loads(_read(root, PROPOSAL_PATH))


_TAG_STATE_CACHE = {}


def tag_state(root, name, base):
    """Resolve an exact tag without ever creating or moving a ref.

    Ancestry is measured against the explicitly recorded audit base (the
    origin/main tip captured by the proposal), never the transient HEAD. The
    process-local cache keeps repeated proposal audits cheap. A CLI run is
    short-lived; refs are immutable for the lifetime of an audit.
    """
    root = Path(root)
    cache_key = (str(root.resolve()), name, base)
    if cache_key in _TAG_STATE_CACHE:
        return dict(_TAG_STATE_CACHE[cache_key])
    state = _tag_state_uncached(root, name, base)
    _TAG_STATE_CACHE[cache_key] = state
    return dict(state)


def _tag_state_uncached(root, name, base):
    verify = _git(root, "rev-parse", "--verify", "--quiet", f"refs/tags/{name}",
                  check=False)
    if verify.returncode != 0 or not verify.stdout.strip():
        return {"name": name, "exists": False}
    obj = verify.stdout.strip()
    kind = _git(root, "cat-file", "-t", obj).stdout.strip()
    peeled = obj
    if kind == "tag":
        peeled = _git(root, "rev-parse", f"{name}^{{commit}}").stdout.strip()
    ancestor = _is_ancestor(root, peeled, base)
    date = _git(root, "show", "-s", "--format=%cI", peeled).stdout.strip()
    return {
        "name": name,
        "exists": True,
        "object": obj,
        "kind": kind,
        "peeled_commit": peeled,
        "ancestor_of_base": ancestor,
        "commit_date": date,
    }


def _recorded_historical_identity(name, proposal, catalog):
    """Return the checked-in identity for a retired/inherited historical tag."""
    if name not in RECORDED_HISTORICAL_TAGS:
        return None
    record = _catalog_by_name(catalog).get(name) or {}
    if name == "v1.0.0":
        identity = next(
            (item for item in proposal.get("forbidden_public_identities", [])
             if item.get("kind") == "tag" and item.get("name") == name),
            None,
        )
        if identity is None:
            return None
        object_kind = CATALOG_KIND_TO_OBJECT_KIND.get(record.get("kind"))
        if object_kind is None:
            return None
        recorded = {
            "object": identity.get("expected_object"),
            "kind": object_kind,
            "peeled_commit": identity.get("expected_peeled_commit"),
            "ancestor_of_base": identity.get("ancestor_of_base"),
        }
    else:
        entry = next(
            (item for item in proposal.get("removed_public_entries", [])
             if item.get("tag") == name),
            None,
        )
        if entry is None:
            return None
        identity = entry.get("identity") or {}
        recorded = {
            "object": identity.get("object"),
            "kind": identity.get("object_kind"),
            "peeled_commit": identity.get("peeled_commit"),
            "ancestor_of_base": identity.get("ancestor_of_base"),
        }
    if not all(recorded.get(field) not in (None, "")
               for field in ("object", "kind", "peeled_commit")):
        return None
    if record.get("date"):
        recorded["commit_date"] = record["date"]
    return recorded


_RECORDED_TAG_NOTES = set()


def resolved_tag_state(root, name, base, proposal=None, catalog=None):
    """Resolve a live tag, falling back to its recorded canonical identity.

    The fallback is limited to the retired/inherited historical tags whose
    canonical identities are checked into the proposal and provenance catalog.
    A tag that exists is always validated against its live object; absence of a
    current source tag or an unexpected alias still fails closed.
    """
    state = tag_state(root, name, base)
    if state.get("exists") or name not in RECORDED_HISTORICAL_TAGS:
        return state
    proposal = proposal if proposal is not None else load(root)
    catalog = (catalog if catalog is not None
               else json.loads(_read(root, CATALOG_PATH)))
    recorded = _recorded_historical_identity(name, proposal, catalog)
    if recorded is None:
        return state
    note = (f"historical-version-proposal: tag {name} not present in this "
            f"repository; using recorded canonical identity "
            f"{recorded['object']}")
    note_key = (str(Path(root).resolve()), name, base)
    if note_key not in _RECORDED_TAG_NOTES:
        _RECORDED_TAG_NOTES.add(note_key)
        print(note, file=sys.stderr)
    return {
        "name": name,
        "exists": True,
        **recorded,
        "recorded": True,
        "note": note,
    }


def _catalog_by_name(catalog):
    return {item["name"]: item for item in catalog.get("tags", [])}


def _stable(contract):
    return contract["channels"]["stable"]


def _check(condition, message, errors):
    if not condition:
        errors.append(message)


def _check_tag_source(entry, state, errors):
    source = entry["source"]
    tag = source.get("tag")
    if not isinstance(tag, str):
        errors.append(f"{entry['display']}: source tag must be a string")
        return
    if not state.get(tag, {}).get("exists"):
        errors.append(f"{entry['display']}: source tag {tag} does not exist")
    if entry.get("artifact_identity") != tag:
        errors.append(
            f"{entry['display']}: artifact identity must remain {tag!r}; "
            "no replacement asset exists")


def _catalog_kind_matches(object_kind, catalog_kind):
    return CATALOG_KIND_TO_OBJECT_KIND.get(catalog_kind) == object_kind


def _check_removed_identity(entry, state, record, root, base, errors):
    """Compare a removed entry's canonical provenance with live tag/catalog data.

    The canonical remote identity is authoritative and is always compared with
    the provenance catalog. A clean checkout resolves the ref to that identity.
    If the live ref instead matches the separately recorded worker-local anomaly,
    the anomaly must match it exactly; an undocumented divergence fails closed.
    """
    tag = entry.get("tag")
    identity = entry.get("identity") or {}
    anomaly = entry.get("local_anomaly")
    for field in ("object", "object_kind", "peeled_commit", "ancestor_of_base",
                  "classification", "provenance"):
        _check(isinstance(identity.get(field), (str, bool))
               and identity.get(field) not in ("", None),
               f"removed entry {tag} identity needs {field}", errors)
    _check(state.get("exists") is True,
           f"removed entry {tag} tag does not exist", errors)

    # The canonical remote identity is the source of truth and must agree with
    # the recorded provenance catalog and the audited ancestry.
    _check(identity.get("classification") == record.get("classification"),
           f"removed entry {tag} source classification changed", errors)
    _check(identity.get("provenance") == record.get("provenance"),
           f"removed entry {tag} source provenance changed", errors)
    _check(identity.get("object") == record.get("object"),
           f"removed entry {tag} canonical catalog object changed", errors)
    _check(identity.get("peeled_commit") == record.get("peeled_commit"),
           f"removed entry {tag} canonical catalog peel changed", errors)
    _check(_catalog_kind_matches(identity.get("object_kind"),
                                record.get("kind")),
           f"removed entry {tag} canonical catalog kind changed", errors)
    actual = _is_ancestor(root, identity.get("peeled_commit"), base)
    _check(identity.get("ancestor_of_base") == actual,
           f"removed entry {tag} canonical ancestry does not match the audit base",
           errors)

    if (state.get("object") == identity.get("object")
            and state.get("kind") == identity.get("object_kind")
            and state.get("peeled_commit") == identity.get("peeled_commit")
            and state.get("ancestor_of_base") == identity.get("ancestor_of_base")):
        return

    _check(anomaly is not None,
           f"removed entry {tag} live tag diverges from the canonical identity "
           "without a recorded local anomaly", errors)
    if anomaly is None:
        _check(state.get("object") == identity.get("object"),
               f"removed entry {tag} tag object changed", errors)
        _check(state.get("kind") == identity.get("object_kind"),
               f"removed entry {tag} tag object kind changed", errors)
        _check(state.get("peeled_commit") == identity.get("peeled_commit"),
               f"removed entry {tag} peeled commit changed", errors)
        _check(state.get("ancestor_of_base") == identity.get("ancestor_of_base"),
               f"removed entry {tag} recorded ancestry does not match the audit base",
               errors)
        return
    for field in ("object", "object_kind", "peeled_commit", "ancestor_of_base"):
        _check(isinstance(anomaly.get(field), (str, bool))
               and anomaly.get(field) not in ("", None),
               f"removed entry {tag} local anomaly needs {field}", errors)
    _check(anomaly.get("object") == state.get("object"),
           f"removed entry {tag} local anomaly tag object changed", errors)
    _check(anomaly.get("object_kind") == state.get("kind"),
           f"removed entry {tag} local anomaly tag object kind changed", errors)
    _check(anomaly.get("peeled_commit") == state.get("peeled_commit"),
           f"removed entry {tag} local anomaly peeled commit changed", errors)
    _check(anomaly.get("ancestor_of_base") == state.get("ancestor_of_base"),
           f"removed entry {tag} local anomaly recorded ancestry does not match "
           "the audit base", errors)
    anomaly_actual = _is_ancestor(root, anomaly.get("peeled_commit"), base)
    _check(anomaly.get("ancestor_of_base") == anomaly_actual,
           f"removed entry {tag} local anomaly ancestry does not match the audit base",
           errors)


def validate(proposal, root=ROOT, tags=None, catalog=None, contract=None,
             index=None, ct_manifest=None):
    """Fail closed on any drift from the approved mapping or a false claim."""
    errors = []
    base_info = proposal.get("ancestry_base") or {}
    base = base_info.get("commit")
    if not isinstance(base, str) or not SHA.fullmatch(base):
        errors.append("ancestry_base.commit must record the audited origin/main commit")
        base = "HEAD"
    else:
        _check(base_info.get("ref") == "origin/main",
               "ancestry_base.ref must be origin/main", errors)
        _check(_is_ancestor(root, base, "HEAD"),
               "ancestry base must be in the audited HEAD history", errors)
        origin_main = _git(root, "rev-parse", "--verify", "--quiet", "origin/main",
                           check=False)
        if origin_main.returncode == 0 and origin_main.stdout.strip():
            _check(_is_ancestor(root, base, origin_main.stdout.strip()),
                   "ancestry base must be on origin/main", errors)
    catalog = catalog if catalog is not None else json.loads(_read(root, CATALOG_PATH))
    tags = tags if tags is not None else {
        name: resolved_tag_state(root, name, base, proposal, catalog)
        for name in (
            "v1.0.40", "v3.0.0-alpha.1", "carbonpanel-v2.0.0",
            "carbonpanel-v2.0.1", "carbonpanel-v2.1.0", "v2.2.0",
            "carbonpanel-v2.2.0", *EXPECTED_REMOVED, *FORBIDDEN_TAGS)
    }
    contract = contract if contract is not None else json.loads(_read(root, CONTRACT_PATH))
    index = index if index is not None else json.loads(_read(root, INDEX_PATH))
    ct_manifest = (ct_manifest if ct_manifest is not None
                   else json.loads(_read(root, _ct_manifest_path(root))))
    by_name = _catalog_by_name(catalog)
    stable = _stable(contract)

    _check(proposal.get("schema") == "carbonpanel.historical-version-replacement/v1",
           "proposal schema is not carbonpanel.historical-version-replacement/v1", errors)
    _check(proposal.get("status") == "nightly-proposal",
           "proposal must stay a Nightly proposal until artifacts are qualified", errors)
    _check(proposal.get("owner_approved") is True,
           "proposal must record owner approval", errors)
    _check(proposal.get("repository") == "athNdev/carbonpanel",
           "proposal repository must be the first-party panel", errors)
    publication = proposal.get("publication") or {}
    for key, value in publication.items():
        _check(value is False, f"publication.{key} must remain false in this worker", errors)
    for key in ("published", "redirects", "compatibility_aliases", "announcement",
                "ref_moves", "asset_changes", "registry_changes",
                "release_entry_changes", "live_site_changes"):
        _check(key in publication, f"publication.{key} must be declared false", errors)

    timeline = proposal.get("public_timeline") or []
    displays = tuple(item.get("display") for item in timeline)
    _check(displays == EXPECTED_TIMELINE,
           f"public timeline must be exactly {EXPECTED_TIMELINE}, got {displays}", errors)
    if len(timeline) != len(EXPECTED_TIMELINE):
        _check(False, "public timeline length is wrong", errors)

    for entry in timeline:
        display = entry.get("display")
        if not isinstance(display, str) or not SEMVER.fullmatch(display):
            errors.append(f"{display!r}: display is not SemVer")
        source = entry.get("source") or {}
        kind = source.get("kind")
        tag = source.get("tag")
        if kind in ("published-release", "verified-preview", "source-only", "retained"):
            _check_tag_source(entry, tags, errors)
        else:
            _check(kind == "candidate", f"{display}: unknown source kind {kind!r}", errors)

        if display == "1.0.0":
            _check(kind == "published-release", "1.0.0 must map to the published release", errors)
            _check(tag == "v1.0.40", "1.0.0 must map to v1.0.40", errors)
            record = by_name.get(tag) or {}
            canonical = catalog.get("canonical_stable") or {}
            _check(record.get("classification") == "carbonpanel-published-stable",
                   "1.0.0 source must be the published stable classification", errors)
            _check(record.get("peeled_commit") == stable.get("commit"),
                   "1.0.0 source peel must equal the stable contract commit", errors)
            _check(tags.get(tag, {}).get("peeled_commit") == stable.get("commit"),
                   "1.0.0 source tag must peel to the stable contract commit", errors)
            _check(stable.get("tag") == "v1.0.40" and stable.get("version") == "1.0.40",
                   "the tracked stable contract must remain v1.0.40/1.0.40", errors)
            _check(canonical.get("git_tag") == "v1.0.40"
                   and canonical.get("commit") == stable.get("commit")
                   and canonical.get("image_digest") == stable.get("image", {}).get("digest"),
                   "canonical stable metadata must remain the v1.0.40 release", errors)
            _check(canonical.get("release_asset_count") == 8,
                   "the v1.0.40 release must retain its eight verified assets", errors)
            _check(canonical.get("manifest_asset") == "release-manifest.json",
                   "the v1.0.40 release manifest must stay the identity anchor", errors)
            _check(entry.get("renumbered") is True, "1.0.0 is a renumbered display", errors)

        elif display == "2.0.0-preview.1":
            _check(kind == "verified-preview",
                   "2.0.0-preview.1 must map to the verified preview", errors)
            _check(tag == "v3.0.0-alpha.1", "2.0.0-preview.1 must map to v3.0.0-alpha.1", errors)
            record = by_name.get(tag) or {}
            registries = catalog.get("registries") or {}
            _check(record.get("classification") == "carbonpanel-legacy-preview",
                   "preview source must be classified carbonpanel-legacy-preview", errors)
            _check(record.get("peeled_commit") == registries.get("alpha_preview_revision"),
                   "preview catalog revision must match the registry inventory", errors)
            _check(tags.get(tag, {}).get("peeled_commit") ==
                   registries.get("alpha_preview_revision"),
                   "preview tag must peel to the recorded registry revision", errors)
            _check(registries.get("alpha_preview_digest") ==
                   "sha256:5c909828f7fc39bfeef5cb2302af67d1ce603c1182527094f0b621bd497b276c",
                   "preview digest must remain the recorded GHCR-only digest", errors)
            _check("3.0.0-alpha.1" in registries.get("ghcr_tags", []),
                   "preview must remain recorded in GHCR tags", errors)
            _check(entry.get("renumbered") is True, "preview display is renumbered", errors)

        elif display == "2.0.0":
            _check(kind == "source-only", "2.0.0 must use the source-only tag", errors)
            _check(tag == "carbonpanel-v2.0.0", "2.0.0 must use carbonpanel-v2.0.0", errors)
            occupied = (catalog.get("occupied_product_tags") or {}).get(tag)
            _check(tags.get(tag, {}).get("kind") == "tag",
                   "carbonpanel-v2.0.0 must stay an annotated tag", errors)
            _check(occupied is not None
                   and tags.get(tag, {}).get("peeled_commit") == occupied,
                   "carbonpanel-v2.0.0 must peel to the occupied commit", errors)
            canonical = catalog.get("canonical_stable") or {}
            _check(canonical.get("git_tag") != tag,
                   "the source-only tag must not be presented as a published release", errors)
            _check(entry.get("renumbered") is False,
                   "2.0.0 is retained, not renumbered", errors)

        elif display in ("2.0.1", "2.1.0"):
            _check(kind == "retained", f"{display} must stay retained", errors)
            expected_tag = "carbonpanel-v" + display
            _check(tag == expected_tag, f"{display} must use {expected_tag}", errors)
            _check(source.get("commit") == tags.get(tag, {}).get("peeled_commit"),
                   f"{display} source commit must equal the exact tag peel", errors)
            _check(entry.get("renumbered") is False,
                   f"{display} must not be renumbered", errors)

        elif display == "2.2.0":
            _check(kind == "candidate", "2.2.0 must stay an untagged candidate", errors)
            _check(tag is None, "2.2.0 must not have a source tag yet", errors)
            _check(source.get("marker") == "Unreleased",
                   "2.2.0 must stay the Unreleased candidate", errors)
            _check(entry.get("artifact_identity") is None,
                   "2.2.0 must not claim a released artifact identity", errors)
            for candidate in ("v2.2.0", "carbonpanel-v2.2.0"):
                candidate_state = tags.get(candidate)
                if candidate_state is None:
                    candidate_state = tag_state(root, candidate, base)
                # This proposal records the timeline at its immutable audit
                # base. The later product tag is qualified by the release gate.
                exists_at_audit = (candidate_state.get("exists") and
                                   (candidate == "v2.2.0" or candidate_state.get("ancestor_of_base") is not False))
                _check(not exists_at_audit,
                       f"{candidate} must not exist in the audited Unreleased timeline", errors)
            changelog = _read(root, CHANGELOG_PATH)
            _check("## [Unreleased]" in changelog,
                   "CHANGELOG must still carry the Unreleased heading", errors)
        else:
            errors.append(f"unexpected timeline entry {display!r}")

    removed = proposal.get("removed_public_entries") or []
    removed_tags = [item.get("tag") for item in removed]
    removed_displays = [item.get("display") for item in removed]
    _check(len(removed) == len(EXPECTED_REMOVED),
           "removed entries must number exactly four", errors)
    _check(len(set(removed_tags)) == len(removed_tags),
           "removed entry tags must be unique", errors)
    _check(len(set(removed_displays)) == len(removed_displays),
           "removed entry displays must be unique", errors)
    _check(sorted(removed_tags) == sorted(EXPECTED_REMOVED),
           "removed entries must be exactly the four approved entries", errors)
    _check(sorted(removed_displays) == sorted(EXPECTED_REMOVED_DISPLAYS.values()),
           "removed displays must be exactly the four approved labels", errors)
    for entry in removed:
        tag = entry.get("tag")
        record = by_name.get(tag)
        _check(entry.get("display") == EXPECTED_REMOVED_DISPLAYS.get(tag),
               f"removed entry {tag} display changed or is ambiguous", errors)
        _check(record is not None,
               f"removed entry {tag} must stay in the provenance catalog", errors)
        if record is not None:
            _check(record.get("classification") == EXPECTED_REMOVED.get(tag),
                   f"removed entry {tag} classification changed", errors)
            _check_removed_identity(entry, tags.get(tag, {}), record, root, base,
                                    errors)
        _check(isinstance(entry.get("reason"), str) and entry["reason"].strip(),
               f"removed entry {tag} needs a reason", errors)
        _check(isinstance(entry.get("attribution"), str) and entry["attribution"].strip(),
               f"removed entry {tag} needs retained attribution", errors)
        _check(tag not in [item.get("source", {}).get("tag") for item in timeline],
               f"removed entry {tag} must not appear in the public timeline", errors)
        _check(entry.get("display") not in displays,
               f"removed display {entry.get('display')} must not appear "
               "in the public timeline", errors)

    for identity in proposal.get("forbidden_public_identities") or []:
        kind = identity.get("kind")
        name = identity.get("name")
        if kind == "tag":
            state = tags.get(name, {})
            if state.get("exists"):
                if not identity.get("may_exist_as_history"):
                    errors.append(f"forbidden public alias tag {name} exists")
                else:
                    must_not = identity.get("must_not_peel_to")
                    _check(state.get("peeled_commit") != stable.get("commit"),
                           f"historical tag {name} must not peel to the stable commit", errors)
                    if must_not:
                        _check(state.get("peeled_commit") != must_not,
                               f"historical tag {name} must not point at {must_not}", errors)
                    _check(stable.get("tag") != name,
                           f"stable contract must not use historical tag {name}", errors)
        elif kind == "route":
            _check(name in FORBIDDEN_ROUTES, f"unexpected forbidden route {name!r}", errors)
        _check(isinstance(identity.get("reason"), str) and identity["reason"].strip(),
               f"forbidden identity {name} needs a reason", errors)

    inherited_entries = [
        item for item in proposal.get("forbidden_public_identities") or []
        if item.get("kind") == "tag" and item.get("name") == "v1.0.0"
    ]
    _check(len(inherited_entries) == 1,
           "exactly one inherited v1.0.0 provenance identity must be declared", errors)
    inherited = inherited_entries[0] if inherited_entries else {}
    inherited_state = tags.get("v1.0.0") or {}
    _check(inherited.get("may_exist_as_history") is True,
           "v1.0.0 must stay declared as inherited history, never an alias", errors)
    _check(inherited_state.get("exists") is True,
           "the inherited v1.0.0 provenance tag must exist", errors)
    if inherited_state.get("exists"):
        _check(inherited_state.get("object") == inherited.get("expected_object"),
               "the inherited v1.0.0 tag object changed", errors)
        _check(inherited_state.get("peeled_commit") ==
               inherited.get("expected_peeled_commit"),
               "the inherited v1.0.0 provenance commit changed", errors)
        _check(inherited_state.get("ancestor_of_base") ==
               inherited.get("ancestor_of_base"),
               "the inherited v1.0.0 recorded ancestry changed", errors)
    _check(stable.get("tag") != "v1.0.0",
           "the stable contract must never use inherited v1.0.0 as an alias", errors)
    for entry in timeline:
        source = entry.get("source") or {}
        _check(source.get("tag") != "v1.0.0",
               f"{entry.get('display')} must not use inherited v1.0.0 as an alias",
               errors)
        _check(entry.get("artifact_identity") != "v1.0.0",
               f"{entry.get('display')} must not use inherited v1.0.0 as an artifact",
               errors)

    serialized_index = json.dumps(index)
    for tag in FORBIDDEN_TAGS:
        _check(tag not in serialized_index,
               f"published version index references forbidden alias {tag}", errors)
    for route in FORBIDDEN_ROUTES:
        _check(route not in serialized_index,
               f"published version index references forbidden route {route}", errors)
    for tag in RETIRED_TAG_NAMES:
        _check(tag not in serialized_index,
               f"published version index references removed timeline tag {tag}", errors)

    _check(proposal.get("retained_unchanged") == ["2.0.1", "2.1.0", "2.2.0"],
           "retained unchanged list must be 2.0.1, 2.1.0 and 2.2.0", errors)

    replacement = proposal.get("artifact_replacement") or {}
    _check(replacement.get("status") == "absent",
           "no replacement artifact set may be claimed until it is qualified", errors)
    _check(replacement.get("rollback_manifest") == "private-local-only",
           "replacement rollback manifest must stay private/local", errors)
    _check(isinstance(replacement.get("preflight"), list) and replacement["preflight"],
           "artifact replacement needs an explicit preflight", errors)
    _check(isinstance(replacement.get("rollout_order"), list) and replacement["rollout_order"],
           "artifact replacement needs an explicit rollout order", errors)

    errors.extend(ct_source_errors(root, ct_manifest, index))
    return errors


def ct_source_errors(root, manifest, index):
    controller = manifest.get("controller") or {}
    if manifest.get("approved_pin"):
        version = controller.get("version") or ""
        directory = Path(_ct_manifest_path(root)).parent.as_posix()
        pinned_path = f"{directory}/approved-pins/{version}.json"
        if (proxmox_controller_ct.PRODUCT_VERSION.fullmatch(version) is None
                or controller.get("source") != pinned_path or manifest["approved_pin"] != pinned_path):
            return ["CT controller source does not match its versioned approved pin"]
        try:
            pin = proxmox_controller_ct.load_approved_pin(version, path=root / pinned_path)
            proxmox_controller_ct.verify_manifest_against_approved_pin(manifest, pin)
        except (proxmox_controller_ct.CtError, OSError, ValueError, KeyError) as error:
            return [f"CT controller approved pin mismatch: {error}"]
        return []

    errors = []
    _check(controller.get("source") == "docs/version-index.json",
           "CT controller source must remain the generated version index", errors)
    _check(controller.get("version") == index.get("stable", {}).get("version"),
           "CT controller version must remain the tracked stable version", errors)
    _check(controller.get("commit") == index.get("stable", {}).get("commit"),
           "CT controller commit must remain the tracked stable commit", errors)
    _check(DIGEST.fullmatch(str(controller.get("ghcr_digest", ""))) is not None,
           "CT controller GHCR digest must be a sha256 digest", errors)
    _check(controller.get("ghcr_digest") == index.get("stable", {}).get("digest"),
           "CT controller GHCR digest must equal the version index stable digest",
           errors)

    return errors


def _rollback_references(root):
    packaged = any((Path(root) / "scripts/releases").glob("*.py"))
    rollback_references = {}
    for relative in ROLLBACK_REFERENCE_FILES:
        if relative == CT_MANIFEST_PATH:
            relative = _ct_manifest_path(root)
        if packaged and relative.startswith("scripts/"):
            relative = "scripts/releases/" + Path(relative).name
        text = _read(root, relative)
        matches = [line.strip() for line in text.splitlines() if "1.0.40" in line]
        if matches:
            rollback_references[relative] = matches
    return rollback_references


def audit(root=ROOT):
    """Return read-only audit evidence for the orchestrator."""
    root = Path(root)
    proposal = load(root)
    base = ((proposal.get("ancestry_base") or {}).get("commit")) or "HEAD"
    catalog = json.loads(_read(root, CATALOG_PATH))
    contract = json.loads(_read(root, CONTRACT_PATH))
    index = json.loads(_read(root, INDEX_PATH))
    ct_manifest_path = _ct_manifest_path(root)
    ct_manifest = json.loads(_read(root, ct_manifest_path))
    by_name = _catalog_by_name(catalog)
    stable = _stable(contract)
    tags = {}
    for name in ("v1.0.40", "v3.0.0-alpha.1", "carbonpanel-v2.0.0",
                 "carbonpanel-v2.0.1", "carbonpanel-v2.1.0",
                 "v2.2.0", "carbonpanel-v2.2.0",
                 "v1.0.38", "v3.0.0-beta.4", "v2.0.15", "v3.0.0-beta.3",
                 *FORBIDDEN_TAGS):
        tags[name] = resolved_tag_state(root, name, base, proposal, catalog)

    published_timeline = {}
    for relative in PUBLIC_TIMELINE_FILES:
        text = _read(root, relative)
        for label in EXCLUDED:
            matches = [line.strip() for line in text.splitlines() if label in line]
            if matches:
                published_timeline.setdefault(relative, {})[label] = matches
        for label in ("1.0.0", "2.0.0-preview.1"):
            if label in text:
                published_timeline.setdefault(relative, {}).setdefault(
                    "proposed:" + label, []).append("already referenced")

    rollback_references = _rollback_references(root)

    changelog_source = json.loads(_read(root, CHANGELOG_SOURCE_PATH))
    notes = sorted(changelog_source.get("release_notes", {}))
    canonical = catalog.get("canonical_stable") or {}
    registries = catalog.get("registries") or {}
    c = ct_manifest.get("controller") or {}

    blockers = []
    if published_timeline:
        blockers.append(
            "public timeline files still reference removed or proposed labels: "
            + ", ".join(sorted(published_timeline)))
    blockers.append(
        "no qualified replacement artifacts exist for 1.0.0 or 2.0.0-preview.1; "
        "the proposal must not be presented as a released replacement")
    inherited_v100 = tags.get("v1.0.0", {})
    if inherited_v100.get("exists"):
        blockers.append(
            "the proposed 1.0.0 display collides with the inherited 2025 v1.0.0 tag at "
            f"{inherited_v100.get('peeled_commit')}; that tag must stay provenance and "
            "must never be moved, retargeted or used as a replacement alias")
    if "carbonpanel-v1.0.40" not in notes:
        blockers.append(
            "docs/changelog-source.json has no attested v1.0.40 release notes, "
            "so a truthful 1.0.0 changelog body cannot be generated yet")
    if c.get("version") == "1.0.40" and index.get("stable", {}).get("version") == "1.0.40":
        blockers.append(
            "version-index.json and the CT manifest still pin the stable display to "
            "1.0.40; a coordinated release identity and replacement assets are required "
            "before the public timeline can move")
    blockers.append(
        "rollback references still pin 1.0.40; keep the private/local rollback manifest "
        "until every consumer is intentionally migrated")
    blockers.append(
        "registry state is from the recorded inventory only; this worker made no live "
        "registry query and must not claim a qualified replacement digest")

    preflight = preflight_status(root, proposal, tags, catalog, contract, index, ct_manifest)
    return {
        "schema": "carbonpanel.historical-version-replacement.audit/v1",
        "generated_at_utc": datetime.now(timezone.utc).replace(microsecond=0).isoformat(),
        "head": _git(root, "rev-parse", "HEAD").stdout.strip(),
        "dirty": bool(_git(root, "status", "--porcelain").stdout.strip()),
        "proposal_status": proposal.get("status"),
        "ancestry_base": proposal.get("ancestry_base"),
        "validation_errors": validate(proposal, root, tags=tags),
        "mapping": proposal.get("public_timeline"),
        "removed": proposal.get("removed_public_entries"),
        "tag_ancestry": tags,
        "rollback_references": rollback_references,
        "published_assets": {
            "tag": canonical.get("git_tag"),
            "release_id": canonical.get("release_id"),
            "draft": canonical.get("draft"),
            "prerelease": canonical.get("prerelease"),
            "commit": canonical.get("commit"),
            "image_digest": canonical.get("image_digest"),
            "release_asset_count": canonical.get("release_asset_count"),
            "manifest_asset": canonical.get("manifest_asset"),
            "assets": canonical.get("assets", []),
            "note": "Recorded inventory only; live GitHub assets were not re-read here.",
        },
        "registry_tags": {
            "note": "Recorded inventory only; no network query was made by this worker.",
            "docker_hub": registries.get("docker_hub"),
            "ghcr": registries.get("ghcr"),
            "hub_moving_aliases": registries.get("hub_moving_aliases"),
            "ghcr_tags": registries.get("ghcr_tags"),
            "stable_digest": registries.get("stable_digest"),
            "alpha_preview_digest": registries.get("alpha_preview_digest"),
            "alpha_preview_revision": registries.get("alpha_preview_revision"),
        },
        "retained_manifests": {
            "website_source": {
                "path": CONTRACT_PATH,
                "sha256": _sha256(root / CONTRACT_PATH),
                "stable": {
                    "tag": stable.get("tag"),
                    "version": stable.get("version"),
                    "commit": stable.get("commit"),
                    "digest": stable.get("image", {}).get("digest"),
                },
            },
            "version_index": {
                "path": INDEX_PATH,
                "sha256": _sha256(root / INDEX_PATH),
                "stable": index.get("stable"),
            },
            "changelog_source": {
                "path": CHANGELOG_SOURCE_PATH,
                "sha256": _sha256(root / CHANGELOG_SOURCE_PATH),
                "release_notes": notes,
            },
            "proxmox_controller_ct": {
                "path": ct_manifest_path,
                "sha256": _sha256(root / ct_manifest_path),
                "controller": c,
            },
        },
        "consumer_dependencies": {
            "proxmox_controller_ct": {
                "source": c.get("source"),
                "version": c.get("version"),
                "commit": c.get("commit"),
                "image": c.get("image"),
                "agrees_with_trusted_source": not ct_source_errors(root, ct_manifest, index),
                "agrees_with_version_index": (
                    c.get("version") == index.get("stable", {}).get("version")
                    and c.get("commit") == index.get("stable", {}).get("commit")
                    and str(index.get("stable", {}).get("digest", "")).removeprefix("sha256:")
                    in str(c.get("image", ""))
                ),
            },
        },
        "public_timeline_references": published_timeline,
        "provenance_retained": {
            "catalog": CATALOG_PATH,
            "removed_entries": {
                tag: by_name.get(tag, {}).get("classification")
                for tag in ("v1.0.38", "v3.0.0-beta.4", "v2.0.15", "v3.0.0-beta.3")
            },
        },
        "preflight": preflight,
        "blockers": blockers,
    }


def preflight_status(root, proposal, tags, catalog, contract, index, ct_manifest):
    """Evaluate only local evidence; live registry/release checks stay external."""
    errors = validate(proposal, root, tags=tags, catalog=catalog,
                      contract=contract, index=index, ct_manifest=ct_manifest)
    checks = []
    validation_check = {
        "check": "proposal validates against recorded provenance",
        "ok": not errors,
    }
    if errors:
        validation_check["detail"] = "; ".join(errors)
    checks.append(validation_check)
    identities = {
        item.get("name"): item
        for item in proposal.get("forbidden_public_identities", [])
        if item.get("kind") == "tag"
    }
    stable_commit = contract["channels"]["stable"].get("commit")
    for name in FORBIDDEN_TAGS:
        state = tags.get(name, {})
        identity = identities.get(name, {})
        if not state.get("exists"):
            checks.append({"check": f"no alias tag {name}", "ok": True})
        else:
            historical = identity.get("may_exist_as_history") is True
            ok = historical and state.get("peeled_commit") != stable_commit
            checks.append({
                "check": f"historical tag {name} is not the replacement alias",
                "ok": ok,
                "detail": ("inherited provenance tag; must not be moved or used "
                           "as the display alias"),
            })
    contract_stable = contract["channels"]["stable"]
    index_stable = index.get("stable", {})
    checks.append({
        "check": "stable contract is still v1.0.40",
        "ok": contract_stable.get("tag") == "v1.0.40"
              and contract_stable.get("version") == "1.0.40",
    })
    checks.append({
        "check": "version index agrees with the stable contract",
        "ok": index_stable.get("tag") == contract_stable.get("tag")
              and index_stable.get("commit") == contract_stable.get("commit"),
    })
    checks.append({
        "check": "CT manifest agrees with its trusted source",
        "ok": not ct_source_errors(root, ct_manifest, index),
    })
    checks.append({
        "check": "replacement artifacts recorded",
        "ok": proposal.get("artifact_replacement", {}).get("status") != "absent",
    })
    checks.append({
        "check": "authenticated release assets and both registry indexes verified",
        "ok": False,
        "detail": "external, orchestrator-owned checks; not performed by this worker",
    })
    return {
        "ready": all(item.get("ok") for item in checks),
        "checks": checks,
        "note": "Ready is false while the replacement artifact set is absent. "
                "This command never writes a ref, asset, registry or site.",
    }


def rollback_manifest(root=ROOT):
    root = Path(root)
    proposal = load(root)
    base = ((proposal.get("ancestry_base") or {}).get("commit")) or "HEAD"
    contract = json.loads(_read(root, CONTRACT_PATH))
    index = json.loads(_read(root, INDEX_PATH))
    stable = _stable(contract)
    files = {}
    for relative in (CONTRACT_PATH, INDEX_PATH, _ct_manifest_path(root),
                     *PUBLIC_TIMELINE_FILES):
        files[relative] = {
            "sha256": _sha256(root / relative),
            "exists": (root / relative).is_file(),
        }
    refs = {}
    for name in ("v1.0.40", "v3.0.0-alpha.1", "carbonpanel-v2.0.0",
                 "carbonpanel-v2.0.1", "carbonpanel-v2.1.0"):
        refs[name] = tag_state(root, name, base)
    return {
        "schema": "carbonpanel.historical-version-replacement.rollback/v1",
        "scope": "private-local",
        "generated_at_utc": datetime.now(timezone.utc).replace(microsecond=0).isoformat(),
        "head": _git(root, "rev-parse", "HEAD").stdout.strip(),
        "dirty": bool(_git(root, "status", "--porcelain").stdout.strip()),
        "proposal_sha256": _sha256(root / PROPOSAL_PATH),
        "proposal_status": proposal.get("status"),
        "pre_change": {
            "stable": {
                "tag": stable.get("tag"),
                "version": stable.get("version"),
                "commit": stable.get("commit"),
                "digest": stable.get("image", {}).get("digest"),
            },
            "index_stable": index.get("stable"),
            "files": files,
        },
        "refs": refs,
        "restore_order": [
            "Restore docs/website-source.json and docs/version-index.json to the recorded hashes.",
            "Restore the CT manifest controller version, commit and digest to the "
            "recorded stable identity.",
            "Restore the public timeline files to the recorded hashes.",
            "Rebuild and validate the docs artifact before any deployment.",
            "Re-verify both registry aliases and the public marker against the recorded digest.",
        ],
        "public_actions": {
            "refs_moved": False,
            "assets_deleted": False,
            "assets_published": False,
            "registry_changed": False,
            "site_published": False,
        },
    }


def write_rollback_manifest(root=ROOT, out=None):
    root = Path(root)
    out = Path(out) if out else root / ".carbonpanel-local" / \
        "historical-version-replacement.rollback.json"
    resolved = out.resolve()
    try:
        relative = resolved.relative_to(root.resolve()).as_posix()
    except ValueError:
        relative = None
    if relative is not None:
        tracked = _git(root, "ls-files", "--error-unmatch", relative, check=False)
        if tracked.returncode == 0:
            raise ValueError(f"refusing to write a rollback manifest over tracked file {relative}")
    out.parent.mkdir(parents=True, exist_ok=True)
    out.write_text(json.dumps(rollback_manifest(root), indent=2) + "\n", encoding="utf-8")
    return out


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("command", choices=("audit", "validate", "preflight",
                                            "rollback-manifest"))
    parser.add_argument("--root", default=str(ROOT))
    parser.add_argument("--out", help="private/local rollback manifest path")
    args = parser.parse_args()
    root = Path(args.root)
    if args.command == "validate":
        errors = validate(load(root), root)
        if errors:
            print("historical version replacement proposal rejected:\n- "
                  + "\n- ".join(errors), file=sys.stderr)
            return 1
        print("historical version replacement proposal is internally consistent.")
        return 0
    if args.command == "audit":
        report = audit(root)
        print(json.dumps(report, indent=2))
        return 1 if report["validation_errors"] else 0
    if args.command == "preflight":
        report = audit(root)["preflight"]
        print(json.dumps(report, indent=2))
        return 0 if report["ready"] else 1
    path = write_rollback_manifest(root, args.out)
    print(f"private/local rollback manifest written to {path}")
    return 0


def cli():
    try:
        sys.exit(main())
    except ValueError as error:
        print(str(error), file=sys.stderr)
        sys.exit(2)


if __name__ == "__main__":
    cli()
