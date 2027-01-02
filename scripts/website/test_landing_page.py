#!/usr/bin/env python3
# SPDX-License-Identifier: MPL-2.0
# This Source Code Form is subject to the terms of the Mozilla Public
# License, v. 2.0. If a copy of the MPL was not distributed with this
# file, You can obtain one at https://mozilla.org/MPL/2.0/.

"""Source checks for the Astro marketing pages and their public assets."""

from html.parser import HTMLParser
import html
import json
from pathlib import Path
import re
from urllib.parse import urlsplit
import unittest

from scripts.releases import release
from scripts.website import check_website_headers

ROOT = Path(__file__).resolve().parents[2]
PAGES = ROOT / "website/src/pages"
LAYOUTS = ROOT / "website/src/layouts"
PUBLIC = ROOT / "website/marketing-public"
HOMEPAGE = PAGES / "index.astro"


def homepage_text(page):
    """Visible homepage prose with tags collapsed to single spaces."""
    return re.sub(r"\s+", " ", html.unescape(re.sub(r"<[^>]+>", " ", page))).strip()


class InstallCommandParser(HTMLParser):
    def __init__(self):
        super().__init__(convert_charrefs=True)
        self.copy_targets = []
        self.command_parts = []
        self.command_depth = 0

    def handle_starttag(self, tag, attrs):
        attrs = dict(attrs)
        if tag == "button" and attrs.get("aria-label") == "Copy install command":
            self.copy_targets.append(attrs.get("data-copy"))
        if self.command_depth:
            self.command_depth += 1
        elif attrs.get("id") == "install-cmd":
            self.command_depth = 1

    def handle_endtag(self, tag):
        if self.command_depth:
            self.command_depth -= 1

    def handle_data(self, data):
        if self.command_depth:
            self.command_parts.append(data)


class PreviewMetadataParser(HTMLParser):
    def __init__(self):
        super().__init__(convert_charrefs=True)
        self.metadata = {}
        self.props = {}

    def handle_starttag(self, tag, attrs):
        attrs = dict(attrs)
        if tag == "marketing":
            self.props = attrs
        if tag == "meta":
            key = attrs.get("property", attrs.get("name", ""))
            self.metadata[key] = attrs.get("content", "")


class LandingPageTests(unittest.TestCase):
    def test_diagonal_link_arrows_cannot_fall_back_to_emoji(self):
        for source in (HOMEPAGE, ROOT / "docs/design-system/index.html"):
            page = source.read_text(encoding="utf-8")
            self.assertNotIn("↗", page, source)
            self.assertIn('class="arrow-up-right"', page, source)

    def test_copy_target_contains_a_runnable_command_without_the_prompt(self):
        parser = InstallCommandParser()
        parser.feed(HOMEPAGE.read_text(encoding="utf-8"))
        self.assertEqual(parser.copy_targets, ["install-cmd"])
        self.assertEqual(
            "".join(parser.command_parts).strip(),
            "git clone https://github.com/carbon-mine/carbonpanel\ncd carbonpanel\ndocker compose up -d",
        )

    def test_social_previews_have_no_em_dash_and_share_a_real_image(self):
        parser = PreviewMetadataParser()
        parser.feed(HOMEPAGE.read_text(encoding="utf-8"))
        layout = (LAYOUTS / "Marketing.astro").read_text(encoding="utf-8")
        parser.feed(layout)
        metadata = parser.metadata
        self.assertEqual(parser.props["variant"], "home")
        self.assertEqual(parser.props["canonical"], "https://carbonpanel.dev/")
        self.assertIn('<link rel="canonical" href={canonical}', layout)
        self.assertEqual(metadata["og:url"], "{canonical}")
        self.assertEqual(metadata["og:type"], "website")
        self.assertEqual(metadata["og:site_name"], "{siteName}")
        self.assertIn("const siteName = desktop ? 'Carbon Desktop' : 'Carbon Panel'", layout)
        self.assertEqual(metadata["twitter:card"], "summary_large_image")
        for prefix in ("og", "twitter"):
            for field in ("title", "description", "image"):
                self.assertEqual(metadata[f"{prefix}:{field}"], "{" + field + "}")
            self.assertEqual(metadata[f"{prefix}:image:alt"], "{imageAlt}")
        alt = re.search(r"imageAlt = '([^']+)'", layout)
        self.assertIsNotNone(alt)
        for value in (parser.props["title"], parser.props["description"], alt.group(1)):
            self.assertTrue(value.strip())
            self.assertNotIn(chr(0x2014), value)
        card = re.search(r"const image = '([^']+)'", layout)
        self.assertIsNotNone(card)
        image = urlsplit(card.group(1))
        self.assertTrue(image.query, "A replaced preview needs a cache version")
        self.assertTrue((PUBLIC / image.path.removeprefix("/")).is_file())

    def test_homepage_describes_oidc_and_publishes_ai_overview(self):
        page = HOMEPAGE.read_text(encoding="utf-8")
        self.assertIn("OIDC single sign-on", page)
        self.assertIn("./docs/guides/oidc/keycloak/", page)
        self.assertIn('title="AI-readable overview"', page)
        overview = (PUBLIC / "llms.txt").read_text(encoding="utf-8")
        self.assertIn("OIDC single sign-on", overview)
        self.assertTrue((PUBLIC / "carbonpanel-indexnow-7f4c9e2b.txt").is_file())

    def test_indexnow_is_limited_to_homepage_changes_and_has_cooldown(self):
        workflow = (ROOT / ".github/workflows/landing.yml").read_text(encoding="utf-8")
        # URL selection lives in the shared release helper used by the workflow.
        self.assertIn("python3 scripts/release.py indexable-urls", workflow)
        before = "a" * 40
        self.assertEqual(release.indexable_urls("push", before, ["website/src/pages/index.astro"]),
                         ["https://carbonpanel.dev/"])
        self.assertEqual(release.indexable_urls("push", before, ["website/marketing-public/llms.txt"]),
                         ["https://carbonpanel.dev/llms.txt"])
        self.assertEqual(release.indexable_urls("push", before, ["docs/design-system/index.md"]),
                         ["https://carbonpanel.dev/design-system/"])
        self.assertIn("https://carbonpanel.dev/docs/getting-started/docker-compose/",
                      release.indexable_urls("push", before, [
                          "website/src/content/docs/getting-started/docker-compose.mdx"]))
        self.assertEqual(release.indexable_urls("push", before, ["internal/db/schema.sql"]), [])
        self.assertIn("if: needs.indexable-changes.outputs.urls != '[]'", workflow)
        self.assertIn("actions/cache/restore@", workflow)
        self.assertIn("actions/cache/save@", workflow)
        self.assertIn("cancel-in-progress: false", workflow)
        self.assertIn('--argjson urlList "$INDEXNOW_URLS"', workflow)

    def test_homepage_assets_do_not_carry_hand_maintained_versions(self):
        page = HOMEPAGE.read_text(encoding="utf-8")
        self.assertIn("import fragments from '../generated/fragments.json'", page)
        self.assertIn('href={fragments.assets["./assets/styles.css"]}', page)
        self.assertIn('<script is:inline src={fragments.assets["./assets/script.js"]} defer>', page)
        self.assertNotRegex(page, r"\./assets/(styles\.css|script\.js)\?")

    def test_marketing_routes_use_shared_layouts_not_static_html(self):
        self.assertEqual(list(PUBLIC.rglob("*.html")), [])
        self.assertTrue((PUBLIC / ".well-known/microsoft-identity-association.json").is_file())
        roadmap = (PAGES / "roadmap/index.astro").read_text(encoding="utf-8")
        self.assertIn('canonical="https://carbonpanel.dev/roadmap/"', roadmap)
        self.assertIn('<script is:inline src="./roadmap.js" defer>', roadmap)
        desktop = (LAYOUTS / "Desktop.astro").read_text(encoding="utf-8")
        self.assertIn('aria-label="Carbon Desktop policies"', desktop)
        self.assertIn('canonical={`https://carbonpanel.dev/desktop/${policy}/`}', desktop)
        for policy in ("privacy", "terms"):
            page = (PAGES / "desktop" / policy / "index.astro").read_text(encoding="utf-8")
            self.assertIn(f'policy="{policy}"', page)
            self.assertIn(f'href="../{policy}/"', desktop)
            self.assertIn("<Desktop", page)
        for source in (HOMEPAGE.read_text(encoding="utf-8"), roadmap, desktop):
            self.assertIn("<Marketing", source)
            self.assertIn("/Marketing.astro'", source)

    def test_homepage_presents_focused_interactive_fragments(self):
        page = HOMEPAGE.read_text(encoding="utf-8")
        for fragment in ("server", "studio", "staging", "loader"):
            self.assertEqual(page.count(f"<Fragment set:html={{fragments.{fragment}}} />"), 1)
        self.assertNotIn("<iframe", page)
        self.assertNotIn("showcase/", page)
        self.assertIn("Interactive preview", page)

    def test_hero_separates_the_two_entry_paths_from_the_sample_controls(self):
        page = HOMEPAGE.read_text(encoding="utf-8")
        actions = re.search(r'<div class="hero-actions">(.*?)</div>', page, re.S)
        self.assertIsNotNone(actions)
        self.assertIn('href="./docs/getting-started/docker-compose/"', actions.group(1))
        self.assertIn('href="https://demo.carbonpanel.dev/"', actions.group(1))
        self.assertIn('class="button" href="https://demo.carbonpanel.dev/"', actions.group(1))
        self.assertLess(actions.group(1).index("Try the live demo"),
                        actions.group(1).index("Install Carbon Panel"))
        title = re.search(r'<h1 id="hero-title">(.*?)</h1>', page, re.S)
        self.assertIsNotNone(title)
        self.assertTrue(homepage_text(title.group(1)).startswith("Beautiful. Production-grade."))
        self.assertRegex(page, r'<button[^>]*data-hero-pause hidden>\s*Pause scenery')
        self.assertNotIn("Try the controls", actions.group(1))
        self.assertRegex(
            page,
            r'class="hero-controls"[\s\S]*?href="#server-example"[\s\S]*?data-try-controls',
        )

    def test_hero_carousel_shares_one_duration_between_timer_and_css(self):
        script = (PUBLIC / "assets/script.js").read_text(encoding="utf-8")
        styles = (PUBLIC / "assets/styles.css").read_text(encoding="utf-8")
        self.assertIn('setProperty("--hero-slide-duration", `${slideDuration}ms`)', script)
        self.assertIn(
            "setTimeout(() => void setSlide(activeIndex + 1, { automatic: true }), slideDuration)", script
        )
        self.assertIn("transform var(--hero-slide-duration, 0s) linear", styles)
        self.assertIn("animation: hero-line-progress var(--hero-slide-duration) linear", styles)

    def test_homepage_resource_policy_matches_the_edge_policy(self):
        page = HOMEPAGE.read_text(encoding="utf-8")
        rule_file = ROOT / "deploy/website/cloudflare-response-rules.json"
        self.assertEqual(check_website_headers.POLICY, rule_file)
        rules = json.loads(rule_file.read_text(encoding="utf-8"))["rules"]
        edge_policy = rules[1]["action_parameters"]["headers"]["content-security-policy"]["value"]
        meta = re.search(r'http-equiv="Content-Security-Policy"\s+content="([^"]+)"', page)
        self.assertIsNotNone(meta)
        self.assertEqual(edge_policy, meta.group(1) + "; frame-ancestors 'self'")
        self.assertIn('http.host eq "carbonpanel.dev"', rules[0]["expression"])

    def test_docs_csp_pilot_is_disabled_report_only_and_path_scoped(self):
        pilot = ROOT / "deploy/website/cloudflare-docs-csp-report-only.json"
        phase = json.loads(pilot.read_text(encoding="utf-8"))
        self.assertEqual(phase["phase"], "http_response_headers_transform")
        (rule,) = phase["rules"]
        self.assertEqual(rule["ref"], "carbonpanel-docs-csp-report-only-pilot")
        self.assertEqual(rule["action"], "rewrite")
        self.assertIs(rule["enabled"], False)
        paths = [
            prefix + route
            for prefix in ("/docs/", "/docs/nightly/")
            for route in ("", "getting-started/docker-compose/", "guides/backups/", "faq/")
        ]
        path_match = " ".join(json.dumps(path) for path in paths)
        self.assertEqual(
            rule["expression"],
            f'(http.host eq "carbonpanel.dev" and ssl and http.request.uri.path in {{{path_match}}})',
        )
        headers = rule["action_parameters"]["headers"]
        self.assertEqual(set(headers), {"content-security-policy-report-only"})
        report_only = headers["content-security-policy-report-only"]
        self.assertEqual(report_only["operation"], "set")
        directive_pairs = [
            directive.strip().split(maxsplit=1) for directive in report_only["value"].split(";")
        ]
        directives = dict(directive_pairs)
        self.assertEqual(len(directives), len(directive_pairs))
        self.assertEqual(directives["script-src-attr"], "'none'")
        self.assertEqual(directives["frame-ancestors"], "'self'")
        script_sources = directives["script-src"].split()
        self.assertEqual(script_sources[:2], ["'self'", "'wasm-unsafe-eval'"])
        self.assertTrue(script_sources[2:])
        self.assertEqual(len(script_sources), len(set(script_sources)))
        self.assertTrue(all(re.fullmatch(r"'sha256-[A-Za-z0-9+/]{43}='", source)
                            for source in script_sources[2:]))

    def test_homepage_inline_copy_preserves_spaces_when_astro_trims_line_breaks(self):
        page = HOMEPAGE.read_text(encoding="utf-8")
        # Astro trims newlines at tag boundaries. Do not let the source-only
        # FAQ check mask joined words by turning every tag into a space.
        paragraphs = re.findall(r"<p\b[^>]*>(.*?)</p>", page, re.S)
        markup = re.sub(r"(?<=>)\s*\n\s*|\s*\n\s*(?=<)", "", " ".join(paragraphs))
        words = " ".join(re.sub(r"<[^>]+>", "", markup).split())
        for phrase in (
            "MPL-2.0 · Docker-native · Try the server controls", "Choose deep sleep",
            "or freeze", "under MPL-2.0.", "The Docker Compose guide walks",
            "the sleep and wake guide for", "the OIDC guide to",
            "under CC BY-SA 4.0 via OvercastCommunity/CommunityMaps",
            "MPL-2.0. Read full notice",
        ):
            self.assertIn(phrase, words)
        self.assertEqual(words.count("Reload page · Open documentation"), 3)

    def test_narrow_compatibility_label_keeps_word_spacing(self):
        page = HOMEPAGE.read_text(encoding="utf-8")
        label = re.search(
            r'<p class="compatibility-label">(.*?)</p>', page, re.S
        )
        self.assertIsNotNone(label)
        # The narrow layout hides the line break, so removing the element must
        # still leave a space between the two clauses.
        collapsed = re.sub(r"<br\s*/?>", "", label.group(1))
        self.assertEqual(
            re.sub(r"\s+", " ", collapsed).strip(),
            "Supports all major mod loaders and plugin ecosystems",
        )

    def test_structured_data_is_channel_neutral_and_matches_the_visible_faq(self):
        page = HOMEPAGE.read_text(encoding="utf-8")
        script = re.search(
            r'<script is:inline type="application/ld\+json">(.*?)</script>', page, re.S
        )
        self.assertIsNotNone(script)
        nodes = {node["@type"]: node for node in json.loads(script.group(1))["@graph"]}
        # The homepage names no channel, so it must not advertise a version that
        # disagrees with the version contract.
        self.assertNotIn("softwareVersion", nodes["SoftwareSourceCode"])
        self.assertNotIn("softwareVersion", page)

        summaries = [
            re.sub(r"\s+", " ", html.unescape(match.group(1))).strip()
            for match in re.finditer(r"<summary>\s*(.*?)\s*<span", page, re.S)
        ]
        questions = nodes["FAQPage"]["mainEntity"]
        self.assertEqual(len(questions), len(summaries))
        visible = homepage_text(page)
        for entry in questions:
            self.assertIn(entry["name"], summaries)
            answer = re.sub(r"\s+", " ", entry["acceptedAnswer"]["text"])
            self.assertIn(answer, visible)


if __name__ == "__main__":
    unittest.main()
