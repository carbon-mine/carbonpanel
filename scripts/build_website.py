#!/usr/bin/env python3
# SPDX-License-Identifier: MPL-2.0
"""Build homepage plus stable and immutable per-version docs from exact commits."""
import argparse
import html
import io
import json
import os
from pathlib import Path
import re
import shutil
import subprocess
import sys
import tarfile
import tempfile
import xml.etree.ElementTree as ET
from html.parser import HTMLParser

_ROOT = Path(__file__).resolve().parent.parent
if str(_ROOT) not in sys.path:
    sys.path.insert(0, str(_ROOT))
from scripts import changelog_page, docs_backports, maintained_guides, openapi_version, version_contract

ROOT = _ROOT
SCHEMA_CACHE = ROOT / ".website-build/schema-cache"
SHELL_FILES = ("package.json", "package-lock.json", "tsconfig.json")
PAGE_LABELS = {
    "": "Documentation home", "introduction": "Introduction",
    "getting-started/docker-compose": "Docker Compose",
    "getting-started/proxmox": "Proxmox (existing guest)",
    "getting-started/prebuilt-binaries": "Prebuilt Binaries",
    "getting-started/build-from-source": "Building from Source",
    "configuration": "Configuration",
    "guides/modpack-studio": "Modpack Studio",
    "guides/server-datapacks": "Server datapacks",
    "guides/staged-updates": "Staged updates",
    "guides/sleep-and-wake": "Sleep and wake",
    "guides/proxy-routing": "Proxy routing",
    "guides/backups": "Server Backups",
    "guides/oidc/keycloak": "Keycloak", "guides/oidc/authelia": "Authelia",
    "guides/oidc/google": "Google", "guides/oidc/discord": "Discord",
    "faq": "FAQ", "troubleshooting": "Troubleshooting", "api": "API Reference",
    "changelog": "Changelog", "versions": "Documentation version",
    "contributing": "Contributing",
}
GROUP_LABELS = {"getting-started": "Getting Started", "guides": "Guides"}
SHELL_DIRS = ("public", "src/styles", "src/components")


class SitemapPageMetadata(HTMLParser):
    def __init__(self):
        super().__init__()
        self.noindex = False

    def handle_starttag(self, tag, attrs):
        if tag != "meta":
            return
        attrs = dict(attrs)
        if attrs.get("name", "").lower() != "robots":
            return
        directives = {item.strip().lower() for item in attrs.get("content", "").split(",")}
        if "noindex" in directives:
            self.noindex = True


def build_homepage(root):
    """Compile and prerender shared Svelte fragments without starting the panel."""
    bun = shutil.which("bun")
    if not bun:
        raise RuntimeError("Bun is required for the homepage's shared UI fragments.")
    project = root / "web"
    subprocess.run([bun, "install", "--frozen-lockfile"], cwd=project, check=True)
    subprocess.run([bun, "run", "build:homepage"], cwd=project, check=True)
    return root / ".website-build/landing"


def export_snapshot(root, revision, destination):
    if not re.fullmatch(r"[0-9a-f]{40}", revision):
        raise ValueError("The documentation pin must be a full commit SHA derived from a tag.")
    present = version_contract.source_paths(root, revision)
    archive = subprocess.check_output(
        ["git", "-c", "core.autocrlf=false", "archive", "--format=tar", revision, "--", *present], cwd=root)
    with tarfile.open(fileobj=io.BytesIO(archive)) as source:
        source.extractall(destination, filter="data")


def scoped_links(text, docs_base, revision):
    # Rebase documentation links and keep the transferred repository's URLs usable.
    text = re.sub(r"(\]\()/(?!/)", lambda m: m[1] + docs_base, text)
    text = re.sub(r"""((?:href|src)=["'])/(?!/)""", lambda m: m[1] + docs_base, text)
    # Starlight hero actions declare links in YAML frontmatter.
    text = re.sub(r"(?m)^(\s*link:\s*)/(?!/)", lambda m: m[1] + docs_base, text)
    text = re.sub(
        r"(https://(?:github\.com|raw\.githubusercontent\.com)/)"
        r"athNdev/(?:carbonpanel|carbon-panel)(?=(?:\.git)?(?:[^\w.-]|$))",
        r"\g<1>carbon-mine/carbonpanel", text, flags=re.IGNORECASE)
    return re.sub(
        r"(https://github.com/carbon-mine/carbonpanel/(?:blob|tree)/)main/",
        lambda m: m[1] + revision + "/", text)


def normalize_mdx(text):
    """Make legacy HTML license headers compile under the current MDX parser.

    This is a presentation-only compatibility rewrite of the exact pinned text;
    it never changes authored prose, examples or version identity.
    """
    return re.sub(
        r"<!--(?=(?:(?!<!--|-->).)*SPDX-License-Identifier)((?:(?!-->).)*)-->",
        lambda match: "{/*" + match.group(1) + "*/}", text, flags=re.DOTALL)


def publish_design_system(root, output):
    """Publish the current design-system guide and its canonical tokens."""
    source = root / "docs/design-system"
    destination = output / "design-system"
    destination.mkdir(parents=True, exist_ok=True)
    shutil.copy2(source / "site.js", destination / "site.js")
    stylesheet = (source / "site.css").read_text(encoding="utf-8")
    (destination / "site.css").write_text(
        stylesheet.replace("../../website/marketing-public/assets/", "../assets/"), encoding="utf-8")
    tokens = "web/src/lib/design-system/tokens.css"
    shutil.copy2(root / tokens, destination / "tokens.css")
    page = (source / "index.html").read_text(encoding="utf-8")
    source_link = "../../" + tokens
    if page.count(source_link) != 2 or page.count("./README.md") != 2:
        raise ValueError("Design-system publication links no longer match the source page.")
    page = page.replace(source_link, "./tokens.css").replace(
        "./README.md", "https://github.com/carbon-mine/carbonpanel/blob/main/docs/design-system/README.md")
    page = page.replace('href="https://carbonpanel.dev/"', 'href="../"').replace(
        "../../website/marketing-public/assets/", "../assets/").replace(
        "../../website/marketing-public/roadmap/", "../roadmap/").replace(
        "../../website/src/content/docs/index.mdx", "../docs/").replace(
        "../../website/src/content/docs/getting-started/docker-compose.mdx",
        "../docs/getting-started/docker-compose/")
    (destination / "index.html").write_text(page, encoding="utf-8")


def render_versions_page(index, current, site="https://carbonpanel.dev", base="/"):
    """Generate the identity page from the contract, not from a pinned prose file."""
    origin = site.rstrip("/") + base.rstrip("/")
    parts = [
        "---",
        "title: Documentation version",
        "description: The application snapshot used to build this documentation.",
        "---",
        "{/* SPDX-License-Identifier: MPL-2.0 */}",
        "",
        f"## Current documentation: {html.escape(current['display'])}",
        "",
        f"**{html.escape(current['channel'])}** / {html.escape(current['availability'])}. "
        f"Application commit: [{current['commit'][:12]}]({index['repository']}/commit/{current['commit']}).",
        "",
        "The guides, configuration examples, Compose files, identity-provider examples, and generated "
        "API schema are taken from this exact commit. The website navigation and visual theme can "
        "evolve independently. Use the version switcher at the top of every page to move between "
        "documented versions.",
        "",
        f"Channel and availability are derived from the classified release catalog, not from the "
        f"version label. {html.escape(current['display'])} is a "
        f"**{html.escape(current['channel'])}** release with availability "
        f"**{html.escape(current['availability'])}**.",
        "",
        "## Documented versions",
        "",
        "| Version | Channel | Availability | Commit |",
        "| --- | --- | --- | --- |",
    ]
    for version in index["versions"]:
        parts.append(
            f"| [{version['display']}]({origin + version['route']}) | {version['channel']} | "
            f"{version['availability']} | `{version['commit'][:12]}` |")
    parts += ["", "## Match your installation", "",
              "Check the version or commit used to build your installation before following a guide. "
              "Later development changes may differ from the snapshot documented here. The API "
              "reference describes the pinned schema; your running panel remains the authority for "
              "the API it actually serves.", ""]
    for version in index["versions"]:
        if version["download_kind"] == "github-release":
            parts += [f"- **{version['display']}**: [download]({version['download_url']}) "
                      f"({version['download_kind']}).", ""]
        elif version["download_kind"] == "rolling-image":
            parts += [f"- **{version['display']}**: rolling `{version['image']['tag']}` image at "
                      f"`{html.escape(version['image']['digest'])}`; no GitHub release.", ""]
        else:
            parts += [f"- **{version['display']}**: source only, no download. "
                      f"Browse the [source tree]({version['download_url']}).", ""]
    parts += ["## Updating the pin", "",
              "Maintainers regenerate `docs/version-index.json` from `docs/website-source.json` and "
              "the classified catalog, review the guides against the exact pinned commit, and rebuild "
              "the complete website. The fail-closed drift checks reject a channel, image digest, "
              "revision, tag or commit disagreement before a package is produced.", ""]
    return "\n".join(parts) + "\n"


def label_for(slug):
    return PAGE_LABELS.get(slug, slug.replace("-", " ").replace("/", " / ").title())


def version_sidebar(pages, route):
    """Starlight slugs are site-relative; only include pages present at the pin."""
    prefix = route.strip("/")
    groups = {}
    items = []
    for slug in pages:
        item = {"label": label_for(slug), "slug": f"{prefix}/{slug}".rstrip("/")}
        if "/" in slug:
            groups.setdefault(slug.split("/", 1)[0], []).append(item)
        else:
            items.append(item)
    for group, children in sorted(groups.items()):
        items.append({"label": GROUP_LABELS.get(group, group.title()),
                      "items": sorted(children, key=lambda child: child["slug"])})
    items.append({"label": "Design system", "link": "design-system/"})
    return items


def stage_version(snapshot, source, project, route):
    """Namespace each snapshot without changing its authored example identity."""
    prefix = route.strip("/")
    if not prefix or any(part in ("", ".", "..") for part in prefix.split("/")) or not re.fullmatch(
            r"[a-zA-Z0-9._/-]+", prefix):
        raise ValueError(f"Invalid documentation route: {route}")
    docs = source / "src/content/docs"
    destination = project / "src/content/docs" / prefix
    shutil.copytree(docs, destination)
    shutil.copytree(source / "public", project / "public" / prefix, dirs_exist_ok=True)
    (destination / "404.md").write_text(
        "---\ntitle: '404'\ntemplate: splash\npagefind: false\n"
        "hero:\n  tagline: Page not found. Check the URL or try using the search bar.\n---\n",
        encoding="utf-8")
    for page in destination.rglob("*.mdx"):
        original = docs / page.relative_to(destination)

        def rebase(match):
            # Relative imports have different depths in the two source layouts.
            # Resolve them before moving; never fall back to the working tree.
            target = (original.parent / match["path"]).resolve()
            components = (source / "src/components").resolve()
            if target.is_relative_to(components):
                target = project / "src/components" / target.relative_to(components)
            elif not match["raw"] or not target.is_relative_to(snapshot.resolve()):
                raise ValueError(f"Unexpected pinned import in {original}: {match[0]}")
            if not target.is_file():
                raise ValueError(f"Missing pinned import in {original}: {match[0]}")
            relative = Path(os.path.relpath(target, page.parent)).as_posix()
            return match["start"] + relative + (match["raw"] or "") + match["quote"]

        text = page.read_text(encoding="utf-8")
        page.write_text(re.sub(
            r"""(?m)^(?P<start>import [^\n]+? from (?P<quote>['"]))(?P<path>\.\.?/[^'"?\n]+)(?P<raw>\?raw)?(?P=quote)""",
            rebase, text), encoding="utf-8")


def prepare_roadmap(output, base):
    """The Worker serves roadmap/ independently of the active Pages release."""
    page = output / "roadmap/index.html"
    text = page.read_text(encoding="utf-8")
    # Starlight injects an optional link-prefetch module on every Astro page.
    # Leave the authored roadmap.js in place, but don't depend on another
    # release's hashed module. Reject unexpected generated dependencies.
    prefix = base + "_astro/"
    text = re.sub(r'<script type="module" src="' + re.escape(prefix)
                  + r'page\.[\w-]+\.js"></script>', "", text)
    if prefix in text:
        raise ValueError("Roadmap depends on generated assets outside its Worker route")
    page.write_text(text, encoding="utf-8")


def build_site(project, routes, site, base, staging_route):
    """One lock, one Astro render. Index only pages owned by each version."""
    generated = project / "src/generated"
    (generated / "routes.json").write_text(json.dumps(routes), encoding="utf-8")
    # Nightly qualification copies only the probe directory onto the prior
    # site. Its generated scripts and styles must travel with the probe.
    environment = {**os.environ, "WEBSITE_BASE_PATH": base, "WEBSITE_ORIGIN": site,
                   "WEBSITE_MEDIA_BASE_PATH": staging_route or base,
                   "WEBSITE_ASSETS_DIR": (staging_route or "/").lstrip("/") + "_astro",
                   "ASTRO_TELEMETRY_DISABLED": "1"}
    npm = shutil.which("npm.cmd" if os.name == "nt" else "npm")
    if not npm:
        raise RuntimeError("Node.js and npm are required to build the website.")
    subprocess.run([npm, "ci", "--no-audit", "--no-fund"], cwd=project,
                   env=environment, check=True)
    subprocess.run([npm, "run", "astro", "--", "build"], cwd=project, env=environment, check=True)
    dist = project / "dist"
    pagefind = project / "node_modules/.bin" / ("pagefind.cmd" if os.name == "nt" else "pagefind")
    # The root sitemap is generated from final canonical routes below.
    # Starlight also advertises version-local sitemaps, like pre-move builds.
    for sitemap in dist.glob("sitemap-*.xml"):
        sitemap.unlink()
    bases = sorted((item["route"] for item in routes), key=len, reverse=True)
    for i, entry in enumerate(routes):
        target = dist / entry["route"].strip("/")
        error = target / "404/index.html"
        error.replace(target / "404.html")
        error.parent.rmdir()
        # Stable contains the other channels on disk. Never index their pages.
        corpus = project.parent / f"search-{i}"
        for page in target.rglob("index.html"):
            if match_base(page.relative_to(dist).as_posix(), bases)[0] != entry["route"]:
                continue
            copy = corpus / page.relative_to(target)
            copy.parent.mkdir(parents=True, exist_ok=True)
            shutil.copy2(page, copy)
        address = site.rstrip("/") + base + entry["route"].lstrip("/")
        build_sitemap(corpus, "/", address.rstrip("/"))
        shutil.move(corpus / "sitemap.xml", target / "sitemap-0.xml")
        sitemap = ET.Element("sitemapindex", xmlns="http://www.sitemaps.org/schemas/sitemap/0.9")
        ET.SubElement(ET.SubElement(sitemap, "sitemap"), "loc").text = address + "sitemap-0.xml"
        ET.ElementTree(sitemap).write(target / "sitemap-index.xml", encoding="utf-8", xml_declaration=True)
        subprocess.run([str(pagefind), "--site", str(corpus), "--output-path",
                        str(target / "pagefind")], cwd=project, env=environment, check=True)
    return dist


def prepare_project(snapshot, shell, index, current, route, base, root_base, site,
                    guides, guide_revision, guide_revision_origin, root=ROOT,
                    candidate=False):
    project = snapshot / version_contract.snapshot_project(root, current["commit"])
    for name in SHELL_DIRS:
        shutil.copytree(shell / name, project / name, dirs_exist_ok=True)
    # Authored content (including the docs home) comes from the exact commit.
    # versions.mdx is generated identity presentation, never copied prose.
    generated = project / "src/generated"
    generated.mkdir(parents=True, exist_ok=True)
    shared = version_contract.render_index(index)
    (generated / "version-index.json").write_text(shared, encoding="utf-8")
    (project / "src/content/docs/versions.mdx").write_text(
        render_versions_page(index, current, site, "/" if candidate else root_base), encoding="utf-8")
    # The changelog is channel presentation generated from the SAME contract,
    # never the stale working-tree prose exported with the pinned snapshot.
    # Replace the pinned page so Starlight never sees two changelog entries.
    # Constants already carry the docs-content prefix; do not prefix twice.
    pinned_changelog = project / changelog_page.PINNED_PAGE
    if pinned_changelog.is_file():
        pinned_changelog.unlink()
    declaration = changelog_page.load_source(root)
    notes = changelog_page.load_notes(root, declaration)
    (project / changelog_page.GENERATED_PAGE).write_text(
        # Explicit build state, never inferred from the base path: a custom
        # --base /docs/candidate/preview/ is not a promotion probe.
        changelog_page.render(index, current, declaration, notes, site, root_base,
                              staging=candidate),
        encoding="utf-8")
    (project / "public/presentation.json").write_text(
        json.dumps(changelog_page.presentation_fingerprint(root), indent=2) + "\n",
        encoding="utf-8")
    channel = index["channels"][current["channel"]]
    source = {
        "revision": current["commit"],
        "label": current["display"],
        "channel_display": current["channel_display"],
        "repository": index["repository"],
        "tag": current["tag"],
        "channel": current["channel"],
        "availability": current["availability"],
        "source_commit": current["source_commit"],
        "image_digest": channel["image"]["digest"],
        "docker_hub": channel["image"]["docker_hub"],
        "ghcr": channel["image"]["ghcr"],
        "promotion_state": channel["promotion"]["state"],
        "promoted": channel["promotion"]["promoted"],
    }
    (project / "public/source.json").write_text(json.dumps(source, indent=2) + "\n", encoding="utf-8")
    # Release-independent operational guides are overlaid from their own exact
    # maintained source before link rebasing. Channel identity above stays on
    # the product pin; only the declared authored files and a separate
    # provenance record are replaced.
    applied = maintained_guides.apply(
        guides, project / "src/content/docs", project / "public", current["commit"],
        revision=guide_revision, revision_origin=guide_revision_origin, root=root)
    # Only a whole-page overlay is wholly from the maintained source. A fragment
    # overlay lives inside a mixed, versioned file: that file keeps the pinned
    # revision for link rebasing so unrelated FAQ prose stays pinned.
    guide_revisions = {
        f"src/content/docs/{record['target_file']}": record["source_revision"]
        for record in applied if record["mode"] == "page"
    }
    for page in (project / "src/content/docs").rglob("*"):
        # versions.mdx is generated from absolute contract routes; rebasing it
        # again would double-prefix every link.
        if page.suffix in (".md", ".mdx") and page.name not in (
                "versions.mdx", "changelog.mdx"):
            revision = guide_revisions.get(page.relative_to(project).as_posix(), current["commit"])
            text = scoped_links(page.read_text(encoding="utf-8"), base, revision)
            page.write_text(normalize_mdx(text), encoding="utf-8")
    api_page = project / "src/content/docs/api.mdx"
    api_page.write_text(api_page.read_text(encoding="utf-8").replace(
        "This spec is auto-generated from the protobuf definitions and stays in sync with the latest release.",
        f"This API schema is generated from application commit {current['commit'][:12]} "
        f"({current['display']}, Connect-OpenAPI schema family "
        f"{index['artifacts']['openapi']['schema_family']})."),
        encoding="utf-8")
    # The proto at an exact commit is immutable, so cache its generated schema
    # across rebuilds; a fresh CI checkout still generates each one from source.
    cached = SCHEMA_CACHE / current["commit"] / "schemav1.yaml"
    generated_schema = project / "public/schemav1.yaml"
    if cached.is_file():
        shutil.copy2(cached, generated_schema)
    else:
        template = {"version": "v2", "plugins": [{
            "remote": "buf.build/community/sudorandom-connect-openapi:v0.21.3",
            "out": (project.relative_to(snapshot) / "public").as_posix(), "opt": ["path=schemav1.yaml"]}]}
        subprocess.run(["buf", "generate", "--template", json.dumps(template)],
                       cwd=snapshot, check=True)
        cached.parent.mkdir(parents=True, exist_ok=True)
        shutil.copy2(generated_schema, cached)
    # The website schema copy carries this version's exact product identity.
    # Nightly has no product release number, so its schema uses an explicit
    # non-release semver derived from the pinned revision; the public selector
    # still says only "Nightly".
    schema = generated_schema.read_text(encoding="utf-8")
    generated_schema.write_text(
        openapi_version.stamp_text(schema, current["schema_version_label"]), encoding="utf-8")
    openapi_version.verify_text(
        generated_schema.read_text(encoding="utf-8"), current["schema_version_label"])
    return project


def match_base(relative, bases):
    """Return (base, route-from-base) for a page path relative to the site root."""
    best = "/"
    for candidate in bases:
        prefix = candidate.lstrip("/")
        if prefix and relative.startswith(prefix):
            best = candidate
            break
    remainder = relative[len(best.lstrip("/")):]
    return best, remainder


def build_sitemap(output, base, site, lastmod=None):
    """Write a sitemap of canonical, indexable HTML pages."""
    if lastmod is not None and not re.fullmatch(r"\d{4}-\d{2}-\d{2}", lastmod):
        raise ValueError("The sitemap lastmod must be an ISO 8601 date.")
    namespace = "http://www.sitemaps.org/schemas/sitemap/0.9"
    ET.register_namespace("", namespace)
    sitemap = ET.Element(f"{{{namespace}}}urlset")
    for page in sorted(output.rglob("*.html")):
        if page.name == "404.html":
            continue
        metadata = SitemapPageMetadata()
        metadata.feed(page.read_text(encoding="utf-8"))
        if metadata.noindex:
            continue
        relative = page.relative_to(output).as_posix()
        if version_contract.stable_canonical_page(output, relative) != relative:
            continue
        route = relative.removesuffix("index.html")
        url = ET.SubElement(sitemap, f"{{{namespace}}}url")
        ET.SubElement(url, f"{{{namespace}}}loc").text = site.rstrip("/") + base + route
        if lastmod is not None:
            ET.SubElement(url, f"{{{namespace}}}lastmod").text = lastmod
    ET.ElementTree(sitemap).write(output / "sitemap.xml", encoding="utf-8", xml_declaration=True)


def rebase_static_urls(output, base, site):
    """Marketing, design and the static API iframe use production-root metadata.

    Starlight pages already include the deployment base. Leave their rendered
    URLs and the pinned examples in their content untouched.
    """
    prefix = site.rstrip("/") + base
    files = [output / "robots.txt", output / "llms.txt"]
    files.extend(page for page in output.rglob("*.html")
                 if not page.is_relative_to(output / "docs") or page.name == "api-reference.html")
    for page in files:
        text = page.read_text(encoding="utf-8")
        page.write_text(text.replace("https://carbonpanel.dev/", prefix), encoding="utf-8")


def set_docs_canonicals(output, base, site):
    for page in (output / "docs").rglob("*.html"):
        if page.name == "404.html":
            continue
        relative = page.relative_to(output).as_posix()
        canonical = version_contract.stable_canonical_page(output, relative)
        if canonical == relative:
            continue
        address = site.rstrip("/") + base + canonical.removesuffix("index.html")
        content = page.read_text(encoding="utf-8")
        content = re.sub(r'(<link\s+rel="canonical"\s+href=")[^"]+', r'\g<1>' + address, content, count=1)
        content = re.sub(r'(<meta\s+property="og:url"\s+content=")[^"]+', r'\g<1>' + address, content, count=1)
        page.write_text(content, encoding="utf-8")


def publish_shared_index(output, index):
    """Publish the one shared index at both the site root and /docs/.

    The root copy drives published metadata and direct-URL validation. The
    /docs/ copy is the documented public URL for the machine-readable version
    contract. Both are byte-identical, so one SHA-256 verifies either surface.
    """
    shared = version_contract.render_index(index)
    (output / "version-index.json").write_text(shared, encoding="utf-8")
    docs = output / "docs"
    docs.mkdir(parents=True, exist_ok=True)
    (docs / "version-index.json").write_text(shared, encoding="utf-8")
    return shared


def build(root, base, site, promotion=None):
    if not base.startswith("/") or not base.endswith("/") or ".." in base:
        raise ValueError("The website base must be an absolute path ending in /.")
    contract, catalog = version_contract.load(root)
    contract = version_contract.apply_promotion(contract, promotion)
    version_contract.validate(contract, catalog, root)
    contract = version_contract.release_build_contract(contract)
    index = version_contract.version_index(contract, catalog, root)
    guides = maintained_guides.load(root)
    guide_revision, guide_revision_origin = maintained_guides.derive_revision(root)
    pinned_pages = {version["channel"]: set(version["pages"]) for version in index["versions"]}
    maintained_guides.validate(guides, root, guide_revision, pinned_pages)
    candidate = bool(promotion and promotion.get("state") == "candidate")
    staging_route = None
    if candidate:
        # A candidate is staged on a NON-ACTIVE path. Canonical channel paths
        # stay on the active verified receipt until the transaction commits.
        staging_route = version_contract.candidate_route(promotion["revision"])
        index = version_contract.candidate_index(index, promotion["revision"],
                                                 promotion["receipt"])
    homepage = build_homepage(root)
    output = root / ".website-build/site"
    generated_root = (root / ".website-build").resolve()
    if not generated_root.is_relative_to(root.resolve()) or not output.resolve().is_relative_to(generated_root):
        raise ValueError("Build output escaped its generated directory.")
    shell = root / "website"
    with tempfile.TemporaryDirectory(prefix="carbon-website-") as temporary:
        work = Path(temporary)
        project = work / "website"
        project.mkdir()
        for name in (*SHELL_FILES, "astro.config.mjs"):
            shutil.copy2(shell / name, project / name)
        shutil.copytree(shell / "src", project / "src",
                        ignore=shutil.ignore_patterns("content", "generated"))
        generated = project / "src/generated"
        generated.mkdir()
        shutil.copy2(generated_root / "fragment-render/fragments.json", generated)
        (generated / "version-index.json").write_text(
            version_contract.render_index(index), encoding="utf-8")
        shutil.copytree(homepage, project / "public")
        routes = []
        targets = []
        for version in index["versions"]:
            if candidate and version["channel"] != "nightly":
                continue  # only the promoted channel is staged off-path
            targets.append((version, version["route"]))
            if not candidate and version["immutable_route"] != version["route"]:
                targets.append((version, version["immutable_route"]))
        for position, (version, route) in enumerate(targets):
            snapshot = work / f"v{position}"
            snapshot.mkdir()
            export_snapshot(root, version["commit"], snapshot)
            docs_backports.apply(root, snapshot, version)
            version_base = staging_route if candidate else base + route.lstrip("/")
            project_base = staging_route if candidate else base
            source = prepare_project(snapshot, shell, index, version, route,
                                     version_base, project_base, site, guides,
                                     guide_revision, guide_revision_origin, root,
                                     candidate=candidate)
            stage_version(snapshot, source, project, route)
            routes.append({"route": route, "channel": version["channel"],
                           "sidebar": version_sidebar(version["pages"], route)})
        staged = build_site(project, routes, site, base, staging_route)
        if not candidate:
            prepare_roadmap(staged, base)
        publish_design_system(root, staged)
        if output.exists():
            shutil.rmtree(output)
        # The Pages uploader now includes hidden paths. Preserve the public
        # proof while retaining its previous exclusion of all other dotfiles.
        proof = Path(".well-known/microsoft-identity-association.json")

        def ignore_hidden(directory, names):
            relative = Path(directory).relative_to(staged)
            return {
                name for name in names
                if (name.startswith(".") and relative / name != proof.parent)
                or (relative == proof.parent and name != proof.name)
            }

        shutil.copytree(staged, output, ignore=ignore_hidden)

    if (output / proof).read_bytes() != (shell / "marketing-public" / proof).read_bytes():
        raise ValueError("The Desktop publisher verification file changed during the build.")

    # One source of bytes publishes both public URLs; a missing/drifted docs
    # copy fails the published-route liveness gate.
    publish_shared_index(output, index)
    marker = version_contract.channel_marker(index)
    marker_text = json.dumps(marker, indent=2, ensure_ascii=False) + "\n"
    (output / "channel-marker.json").write_text(marker_text, encoding="utf-8")
    if candidate:
        staging = output / staging_route.strip("/")
        staging.mkdir(parents=True, exist_ok=True)
        assets = output / "assets"
        if assets.is_dir():
            shutil.copytree(assets, staging / "assets", dirs_exist_ok=True)
        shutil.copy2(output / "llms.txt", staging / "llms.txt")
        (staging / "channel-marker.json").write_text(marker_text, encoding="utf-8")
        (staging / "version-index.json").write_text(
            version_contract.render_index(index), encoding="utf-8")
    if not candidate:
        if base != "/":
            rebase_static_urls(output, base, site)
        set_docs_canonicals(output, base, site)
    build_sitemap(output, base, site)
    print(f"Website built at {output}; {len(index['versions'])} channels from exact pinned commits."
          + (f" Candidate probe: {staging_route}" if candidate else ""), flush=True)
    print("Channel marker: " + " ".join(
        f"{name}={entry['revision']}@{entry['digest']} ({entry['state']}, promoted={str(entry['promoted']).lower()})"
        for name, entry in marker["channels"].items()), flush=True)
    return output


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--base", default="/")
    parser.add_argument("--site", default="https://carbonpanel.dev")
    parser.add_argument("--nightly-revision", help="exact promoted nightly commit (external input)")
    parser.add_argument("--nightly-digest", help="sha256 digest verified in BOTH registries")
    parser.add_argument("--nightly-ghcr", help="verified organization package alias for this Nightly promotion")
    parser.add_argument("--promotion-state", default="candidate",
                        choices=version_contract.PROMOTION_STATES)
    parser.add_argument("--promotion-receipt", help="promotion receipt id from the gate")
    args = parser.parse_args()
    promotion = version_contract.promotion_from_env()
    if args.nightly_revision or args.nightly_digest:
        if args.nightly_revision and args.nightly_digest:
            promotion = {
                "revision": args.nightly_revision,
                "digest": args.nightly_digest,
                "state": args.promotion_state,
                "receipt": args.promotion_receipt or "",
                "ghcr": args.nightly_ghcr,
            }
        else:
            raise ValueError("--nightly-revision and --nightly-digest must be supplied together")
    build(ROOT, args.base, args.site, promotion)
