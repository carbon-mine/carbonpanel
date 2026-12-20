// SPDX-License-Identifier: MPL-2.0
// Runs only against an already-started disposable Carbon Panel controller.
import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import { randomUUID } from "node:crypto";
import { mkdir, writeFile } from "node:fs/promises";
import { resolve } from "node:path";
import { pathToFileURL } from "node:url";

const expectedHead = required("REVIEW_STUDIO_SHA");
const base = new URL(required("REVIEW_BASE"));
assert.equal(base.protocol, "http:");
assert.equal(base.hostname, "127.0.0.1", "use the owned controller's loopback port");
assert.ok(base.port && base.pathname === "/" && !base.username && !base.password &&
  !base.search && !base.hash, "REVIEW_BASE must be a bare loopback origin with a port");

const out = resolve(required("REVIEW_STUDIO_OUT"));
const repo = resolve(process.env.REVIEW_REPO ?? ".");
const actualHead = execFileSync("git", ["rev-parse", "HEAD"], { cwd: repo, encoding: "utf8" }).trim();
assert.equal(actualHead, expectedHead, "fixture checkout must match the recorded source");
const { launchReviewBrowser } = await import(pathToFileURL(resolve(repo, "scripts/review/browser.mjs")).href);
const width = Number(process.env.REVIEW_STUDIO_WIDTH ?? 1440);
assert.ok(width === 390 || width === 1440, "use a 390 or 1440 pixel viewport");
const viewport = { width, height: width === 390 ? 844 : 900 };
const colorScheme = process.env.REVIEW_STUDIO_THEME ?? "light";
assert.ok(["light", "dark"].includes(colorScheme));
const username = required("PANEL_REVIEW_USER");
const password = required("PANEL_REVIEW_PASSWORD");
await mkdir(out, { recursive: true });

const existing = "studio-proof-existing";
const earlier = "studio-proof-earlier";
const later = "studio-proof-later";
const earlierTitle = "Studio Proof Earlier";
const laterTitle = "Studio Proof Later";
const browse = "/carbonpanel.v1.ModBrowseService";
const packs = "/api/v1/packwiz/packs";
const parentGate = Promise.withResolvers();
const catalogGate = Promise.withResolvers();
const checks = {};
const pageErrors = [];
const result = {
  source: actualHead,
  base: base.origin,
  viewport,
  colorScheme,
  scope: {
    real: ["packaged Studio detail route", "Chromium", "controller login", "Packwiz create, PUT, mod POST and GET readback"],
    fixture: ["loader list", "update candidates", "catalog search and version responses", "PUT and first lookup timing"],
  },
  checks,
  pageErrors,
  status: "failed",
};

function required(name) {
  const value = process.env[name];
  assert.ok(value, name + " is required");
  return value;
}

function pathOf(response) {
  return new URL(response.url()).pathname;
}

function version(project, channel) {
  const id = project + "-" + channel;
  return {
    id, name: id, versionNumber: id, versionType: channel,
    fileName: id + ".jar", downloadUrl: "https://example.invalid/" + id + ".jar",
    fileSize: "1", dependencies: [],
  };
}

const { browser, metadata } = await launchReviewBrowser();
result.browser = metadata;
try {
  const context = await browser.newContext({ viewport, colorScheme, serviceWorkers: "block" });
  const page = await context.newPage();
  page.setDefaultTimeout(15000);
  page.on("pageerror", (error) => pageErrors.push(error.message));
  await context.route((url) => url.origin !== base.origin, (route) => route.abort());

  const loginPath = "/carbonpanel.v1.AuthService/Login";
  await page.goto(new URL("/login", base).href);
  await page.getByTestId("auth-login-username").fill(username);
  await page.getByTestId("auth-login-password").fill(password);
  const [login] = await Promise.all([
    page.waitForResponse((response) => pathOf(response) === loginPath && response.request().method() === "POST"),
    page.locator('button[type="submit"]').click(),
  ]);
  assert.equal(login.status(), 200, "controller login");
  const { token } = await login.json();
  assert.ok(token, "controller login returned a session token");
  await page.locator('nav[aria-label="Main Navigation"]').waitFor();
  const headers = { Authorization: "Bearer " + token };
  const seedName = "Studio proof " + randomUUID();
  const seeded = await context.request.post(new URL(packs, base).href, {
    headers,
    data: {
      name: seedName, author: "Carbon Review", version: "1.0.0",
      mc_version: "1.21.1", mod_loader: "fabric", loader_version: "latest",
      mods: [{
        slug: existing, name: "Studio Proof Existing", side: "both", platform: "modrinth",
        project_id: existing, version_id: "fixture-v1", file_name: existing + ".jar",
        download_url: "https://example.invalid/" + existing + ".jar", file_size: 1,
      }],
    },
  });
  assert.equal(seeded.status(), 201, "seed real disposable pack");
  const { id } = await seeded.json();
  assert.match(id, /^[a-f0-9-]{36}$/);
  const packPath = packs + "/" + id;
  const packUrl = new URL(packPath, base).href;
  const detailPath = "/modpacks/studio/" + id;
  result.packId = id;
  result.route = detailPath;

  // Only provider-dependent observations are replaced. PUT is delayed and sent
  // through to the controller unchanged. Direct readbacks bypass routing.
  await context.route((url) => url.origin === base.origin &&
    /^\/api\/v1\/packwiz\/loaders\/(?:fabric|neoforge)\/versions$/.test(url.pathname),
    (route) => route.fulfill({ json: { versions: ["latest"] } }));
  await context.route(new URL(packPath + "/updates", base).href, (route) => route.fulfill({
    json: { updates: [{
      slug: existing, name: "Studio Proof Existing", platform: "modrinth",
      current_version_id: "fixture-v1", latest_version_id: "fixture-v2",
      latest_file_name: existing + "-v2.jar",
      latest_download_url: "https://example.invalid/" + existing + "-v2.jar",
      update_available: true, pinned: false,
    }] },
  }));
  let puts = 0;
  await context.route(packUrl, async (route) => {
    if (route.request().method() === "PUT" && ++puts === 1) await parentGate.promise;
    await route.continue();
  });

  async function readPack() {
    const response = await context.request.get(packUrl, { headers });
    assert.equal(response.status(), 200, "real Packwiz readback");
    return response.json();
  }

  await page.goto(new URL(detailPath, base).href);
  const workspace = page.getByTestId("showcase-studio-workspace");
  await workspace.getByRole("button", { name: "Check Updates", exact: true }).click();
  const badge = workspace.getByText("Update Ready", { exact: true });
  await badge.waitFor({ state: "attached" });
  await workspace.getByRole("button", { name: "Updates (1)", exact: true }).waitFor();
  await workspace.getByRole("button", { name: "Updates (1)", exact: true })
    .evaluate((element) => element.scrollIntoView({ block: "center" }));
  await page.screenshot({ path: resolve(out, "01-update-available.png"), animations: "disabled" });

  const save = workspace.getByRole("button", { name: "Save Settings", exact: true });
  const isPut = (request) => request.url() === packUrl && request.method() === "PUT";
  await workspace.getByLabel("Pack Name", { exact: true }).fill(seedName + " edited");
  const [firstPut] = await Promise.all([page.waitForRequest(isPut), save.click()]);
  assert.equal(firstPut.postDataJSON().mod_loader, "fabric");
  await workspace.getByLabel("Mod Loader", { exact: true }).selectOption("neoforge");
  const firstReply = page.waitForResponse((response) => isPut(response.request()));
  parentGate.resolve();
  assert.equal((await firstReply).status(), 200);
  await save.waitFor();
  const firstSaved = await readPack();
  assert.equal(firstSaved.name, seedName + " edited");
  assert.equal(firstSaved.mod_loader, "fabric", "first request captured the old loader");
  await badge.waitFor({ state: "attached" });
  const [secondReply] = await Promise.all([
    page.waitForResponse((response) => isPut(response.request())),
    save.click(),
  ]);
  assert.equal(secondReply.status(), 200);
  assert.equal(secondReply.request().postDataJSON().mod_loader, "neoforge");
  await save.waitFor();
  await badge.waitFor({ state: "detached" });
  await workspace.getByRole("button", { name: "Updates (0)", exact: true }).waitFor();
  await workspace.getByRole("button", { name: "Updates (0)", exact: true })
    .evaluate((element) => element.scrollIntoView({ block: "center" }));
  assert.equal(puts, 2, "exactly two settings writes reached the fixture");
  const runtimeSaved = await readPack();
  assert.equal(runtimeSaved.mod_loader, "neoforge");
  assert.equal(runtimeSaved.name, seedName + " edited");
  checks.delayedSave = {
    status: "passed", submittedLoaders: ["fabric", "neoforge"],
    persistedLoader: runtimeSaved.mod_loader, updateCount: 0,
  };
  await page.screenshot({ path: resolve(out, "02-update-cleared.png"), animations: "disabled" });

  const results = [
    { id: earlier + "-project", slug: earlier, title: earlierTitle, platform: "modrinth", downloads: "1" },
    { id: later + "-project", slug: later, title: laterTitle, platform: "modrinth", downloads: "1" },
  ];
  await context.route(new URL(browse + "/SearchMods", base).href,
    (route) => route.fulfill({ json: { results, count: results.length } }));
  const versionsPath = browse + "/GetModVersions";
  const isLookup = (request, project) => pathOf(request) === versionsPath &&
    request.method() === "POST" && request.postDataJSON().project === project;
  await context.route(new URL(versionsPath, base).href, async (route) => {
    const { project } = route.request().postDataJSON();
    if (project === earlier) await catalogGate.promise;
    assert.ok(project === earlier || project === later);
    await route.fulfill({ json: { versions: ["beta", "release", "alpha"].map((channel) => version(project, channel)) } });
  });

  await workspace.getByRole("button", { name: "Add Mods", exact: true }).click();
  const drawer = page.getByRole("dialog", { name: "Add Mods to Packwiz", exact: true });
  const search = drawer.getByPlaceholder("Search online mods...");
  await search.fill("Studio Proof");
  await search.press("Enter");
  const rows = drawer.locator('button[title="Add as client-only"]');
  const earlierButton = rows.nth(0);
  await rows.nth(1).waitFor();
  assert.equal(await rows.count(), 2);
  await Promise.all([page.waitForRequest((request) => isLookup(request, earlier)), earlierButton.click()]);
  await Promise.all([page.waitForRequest((request) => isLookup(request, later)), rows.nth(1).click()]);

  const picker = page.getByRole("dialog", { name: "Choose a version of " + laterTitle, exact: true });
  await picker.waitFor();
  const versionSelect = picker.getByTestId("studio-add-version");
  assert.equal(await versionSelect.inputValue(), later + "-release", "release is preselected");
  const alpha = version(later, "alpha");
  await versionSelect.selectOption(alpha.id);
  assert.ok(await earlierButton.isDisabled(), "the first lookup is still pending");
  const olderReply = page.waitForResponse((response) => isLookup(response.request(), earlier));
  catalogGate.resolve();
  assert.equal((await olderReply).status(), 200);
  // The first row only becomes enabled after the app handles the old response.
  await earlierButton.and(page.locator("button:enabled")).waitFor({ state: "attached" });
  await picker.waitFor();
  assert.equal(await versionSelect.inputValue(), alpha.id, "late older response cannot replace the choice");
  await page.screenshot({ path: resolve(out, "03-latest-picker.png"), animations: "disabled" });

  const [added] = await Promise.all([
    page.waitForResponse((response) => pathOf(response) === packPath + "/mods" &&
      response.request().method() === "POST"),
    picker.getByRole("button", { name: "Add to Pack", exact: true }).click(),
  ]);
  assert.equal(added.status(), 200);
  await picker.waitFor({ state: "hidden" });
  const savedMods = (await readPack()).mods;
  const installed = savedMods.find((mod) => mod.slug === later);
  assert.ok(installed, "controller persisted the later mod");
  assert.equal(installed.version_id, alpha.id);
  assert.equal(installed.file_name, alpha.fileName);
  assert.equal(installed.side, "client");
  assert.equal(savedMods.some((mod) => mod.slug === earlier), false);
  checks.delayedPicker = {
    status: "passed", responseOrder: [later, earlier], installed: installed.slug,
    version: installed.version_id, side: installed.side,
  };
  assert.deepEqual(pageErrors, [], "Studio must not report an uncaught page exception");
  result.status = "passed";
} catch (error) {
  result.error = error.message;
  throw error;
} finally {
  parentGate.resolve();
  catalogGate.resolve();
  try {
    await browser.close();
  } finally {
    await writeFile(resolve(out, "results.json"), JSON.stringify(result, null, 2) + "\n");
  }
}
