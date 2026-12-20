#!/usr/bin/env python3
# SPDX-License-Identifier: MPL-2.0
"""Check a completed docs artifact with the repository's pinned Chromium helper."""

import argparse
from dataclasses import dataclass
from functools import partial
from http.server import SimpleHTTPRequestHandler, ThreadingHTTPServer
import json
from pathlib import Path
import re
import sys
import threading
from urllib.parse import urlsplit


POLICY = "script-src 'self'; script-src-attr 'none'; object-src 'none'; base-uri 'none'"


@dataclass(frozen=True)
class Route:
    path: str
    destination: str
    asset: str
    pin: str


def require(condition, message):
    if not condition:
        raise ValueError(message)


def routes_for(index):
    stable, nightly = (index["channels"][name] for name in ("stable", "nightly"))
    version = stable["version"]
    require(re.fullmatch(r"[0-9]+\.[0-9]+\.[0-9]+", version), "Expected an exact Stable version")
    stable_base, nightly_base, archive_base = "/docs/", "/docs/nightly/", f"/docs/versions/{version}/"
    require(stable["route"] == stable_base and nightly["route"] == nightly_base,
            "Expected a fresh canonical multi-channel artifact")
    require(all(re.fullmatch(r"[0-9a-f]{40}", channel["commit"]) for channel in (stable, nightly)),
            "Expected full commit pins")
    repository = index["repository"].rstrip("/")
    routes = tuple(Route(base + "changelog/", destination + "changelog/",
                         base + "version-switch.js", f"{repository}/commit/{channel['commit']}")
                   for base, destination, channel in (
                       (stable_base, nightly_base, stable),
                       (nightly_base, stable_base, nightly),
                       (archive_base, nightly_base, stable),
                   ))
    return routes, f"{repository}/releases/tag/{stable['tag']}"


def check_banner(markup, case, parse_ui, *, disabled):
    ui = parse_ui()
    ui.feed(markup)
    require(len(ui.selects) == 1, f"{case.path}: expected one version selector")
    select = ui.selects[0]
    attrs = select["attrs"]
    require("onchange" not in attrs, f"{case.path}: unexpected inline change handler")
    require(bool(attrs.get("aria-label")) or attrs.get("id") in ui.labels,
            f"{case.path}: selector has no accessible name")
    require(("disabled" in attrs) == disabled, f"{case.path}: wrong selector disabled state")
    require(any(option["value"] == case.destination for option in select["options"]),
            f"{case.path}: missing canonical deep option")
    require(len(ui.switcher_scripts) == 1, f"{case.path}: expected one external switcher")
    script = ui.switcher_scripts[0]
    require(script.get("src") == case.asset and "defer" in script and "async" not in script,
            f"{case.path}: incorrect switcher asset or script attributes")
    require([link["href"] for link in ui.pinned] == [case.pin], f"{case.path}: immutable pin is missing or wrong")


def check_browser_entry(entry, case, origin, canonical_release, parse_ui, *, unavailable):
    require(isinstance(entry, dict), f"{case.path}: missing browser result")
    require(not entry.get("error") and not entry.get("switchError"),
            f"{case.path}: {entry.get('error') or entry.get('switchError')}")
    require(entry.get("status") == 200 and entry.get("url") == origin + case.path,
            f"{case.path}: browser did not load the expected loopback page")
    check_banner(entry.get("html") or "", case, parse_ui, disabled=unavailable)
    hrefs = {link.get("href") for link in entry.get("links", [])}
    require({case.pin, canonical_release} <= hrefs, f"{case.path}: expected links are absent")
    destination = None if unavailable else origin + case.destination
    require(entry.get("navigatedUrl") == destination, f"{case.path}: unexpected navigation result")


def loopback_handler(site, watched, assets, responses, *, unavailable):
    class FixtureHandler(SimpleHTTPRequestHandler):
        def log_message(self, *_ignored):
            pass

        def end_headers(self):
            self.send_header("Content-Security-Policy", POLICY)
            super().end_headers()

        def send_head(self):
            if unavailable and urlsplit(self.path).path in assets:
                self.send_error(404, "Switch asset unavailable in fixture")
                return None
            return super().send_head()

        def send_response(self, code, message=None):
            super().send_response(code, message)
            path = urlsplit(self.path).path
            if self.command == "GET" and path in watched:
                responses.append((path, code))

    return partial(FixtureHandler, directory=str(site))


def exercise(site, cases, release_link, collect_dom, parse_ui, widths, *, unavailable):
    responses = []
    assets = {case.asset for case in cases}
    documents = {case.path for case in cases}
    handler = loopback_handler(site, assets | documents, assets, responses, unavailable=unavailable)
    with ThreadingHTTPServer(("127.0.0.1", 0), handler) as server:
        origin = f"http://127.0.0.1:{server.server_port}"
        worker = threading.Thread(target=server.serve_forever, daemon=True)
        worker.start()
        try:
            requests = []
            for case in cases:
                for width in widths:
                    request = {"key": f"{case.path}|{width}", "path": case.path, "width": width}
                    if not unavailable:
                        request["switchTo"] = case.destination
                    requests.append(request)
            dom = collect_dom(origin, requests)
            for case in cases:
                for width in widths:
                    check_browser_entry(dom.get(f"{case.path}|{width}"), case, origin, release_link,
                                        parse_ui, unavailable=unavailable)
        finally:
            server.shutdown()
            worker.join()
    delivered = set(responses)
    expected_status = 404 if unavailable else 200
    require({(path, 200) for path in documents} <= delivered, "Missing loopback document responses")
    require({(path, expected_status) for path in assets} <= delivered,
            f"Missing switcher script responses with status {expected_status}")
    print(f"{len(requests)} cases passed with script HTTP {expected_status} and policy {POLICY}")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--checkout", type=Path, required=True, help="Exact repository checkout with installed browser harness")
    parser.add_argument("--site", type=Path, help="Existing generated artifact root (default: .website-build/site)")
    args = parser.parse_args()
    checkout = args.checkout.resolve(strict=True)
    site = (args.site or checkout / ".website-build/site").resolve(strict=True)
    sys.path.insert(0, str(checkout))
    from scripts.changelog_browser_check import WIDTHS, collect_dom
    from scripts.check_website import VersionUI

    cases, release_link = routes_for(json.loads((site / "version-index.json").read_text(encoding="utf-8")))
    for case in cases:
        page = site / case.path.lstrip("/") / "index.html"
        check_banner(page.read_text(encoding="utf-8"), case, VersionUI, disabled=True)
    for unavailable in (False, True):
        exercise(site, cases, release_link, collect_dom, VersionUI, WIDTHS, unavailable=unavailable)


if __name__ == "__main__":
    main()
