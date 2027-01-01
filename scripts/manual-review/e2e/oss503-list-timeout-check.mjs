// SPDX-License-Identifier: MPL-2.0
//
// OSS-503 browser evidence: bounded ListServers on the fleet and dashboard.
//
// This drives the real SvelteKit app in a real Chromium against a disposable
// loopback Connect fixture. The fixture can hold ListServers open forever (the
// never-settling case), return a fleet (Retry recovery), reject Unauthenticated
// or PermissionDenied, and records every RPC status/header it sees.
//
// Usage (from the repository root):
//   node scripts/manual-review/e2e/oss503-list-timeout-check.mjs
//
// Artifacts default to tmp/review-output/oss503-list-timeout (ignored), and the
// path can be overridden with OSS503_OUT. No real backend, Docker socket or
// container is used.

import assert from "node:assert/strict";
import fs from "node:fs/promises";
import http from "node:http";
import path from "node:path";
import { createRequire } from "node:module";
import { fileURLToPath, pathToFileURL } from "node:url";
import { launchReviewBrowser } from "../../review/browser.mjs";

const here = path.dirname(fileURLToPath(import.meta.url));
const project = path.resolve(here, "../../../web");
const outDir = path.resolve(
  process.env.OSS503_OUT ??
    path.join(here, "../../../tmp/review-output/oss503-list-timeout"),
);
const require = createRequire(path.join(project, "package.json"));
process.chdir(project);

const fleet = [
  {
    id: "srv-survival",
    name: "Survival",
    status: "SERVER_STATUS_RUNNING",
    modLoader: "MOD_LOADER_VANILLA",
    port: 25565,
    playersOnline: 4,
  },
  {
    id: "srv-creative",
    name: "Creative",
    status: "SERVER_STATUS_STOPPED",
    modLoader: "MOD_LOADER_VANILLA",
    port: 25566,
  },
];

const state = {
  listMode: "hang",
  listHeaders: [],
  listStatuses: [],
  requests: [],
  held: [],
  aborted: 0,
};

function resetFixture(mode) {
  state.listMode = mode;
  state.listHeaders = [];
  state.listStatuses = [];
  state.requests = [];
  state.aborted = 0;
}

function releaseHeld() {
  for (const entry of state.held.splice(0)) {
    try {
      entry.res.destroy();
    } catch {
      /* already gone */
    }
  }
}

function json(res, body, status = 200) {
  const payload = JSON.stringify(body);
  res.writeHead(status, {
    "content-type": "application/json",
    "content-length": Buffer.byteLength(payload),
  });
  res.end(payload);
}

const fixture = http.createServer((req, res) => {
  const url = new URL(req.url, "http://127.0.0.1");
  const method = url.pathname.split("/").at(-1) ?? "";
  const at = Date.now();
  state.requests.push({
    at,
    method,
    silent: req.headers["x-silent-request"] === "true",
    authorization: Boolean(req.headers.authorization),
  });

  if (method === "GetAuthStatus") {
    return json(res, {
      localAuthEnabled: true,
      oidcEnabled: false,
      anonymousAccessEnabled: false,
      firstUserSetup: false,
      allowRegistration: false,
    });
  }
  if (method === "GetCurrentUser") {
    return json(res, {
      user: {
        id: "fixture-admin",
        username: "Fixture Admin",
        roles: ["admin"],
      },
      permissions: [{ resource: "*", action: "*", objectId: "*" }],
    });
  }
  if (method === "Logout") return json(res, {});
  if (method === "ListNodes") return json(res, { nodes: [] });
  if (method === "ListServers") {
    state.listHeaders.push({
      at,
      mode: state.listMode,
      silent: req.headers["x-silent-request"] === "true",
      authorization: Boolean(req.headers.authorization),
    });
    if (state.listMode === "hang") {
      // Never write headers or finish. A real hung upstream looks like this
      // until the client aborts it.
      state.held.push({ req, res });
      req.on("close", () => {
        state.aborted += 1;
      });
      return;
    }
    if (state.listMode === "unauthenticated") {
      state.listStatuses.push(401);
      return json(
        res,
        { code: "unauthenticated", message: "Fixture session expired." },
        401,
      );
    }
    if (state.listMode === "permission-denied") {
      state.listStatuses.push(403);
      return json(
        res,
        { code: "permission_denied", message: "Fixture fleet access denied." },
        403,
      );
    }
    state.listStatuses.push(200);
    return json(res, { servers: fleet });
  }
  // The routes under test do not need any other RPC, but keep unrelated
  // background requests from failing the page load.
  return json(res, {});
});

async function start() {
  await fs.mkdir(outDir, { recursive: true });
  await new Promise((resolve, reject) => {
    fixture.once("error", reject);
    fixture.listen(0, "127.0.0.1", resolve);
  });
  const fixturePort = fixture.address().port;
  process.env.CARBONPANEL_API_TARGET = `http://127.0.0.1:${fixturePort}`;
  const { createServer } = await import(
    pathToFileURL(require.resolve("vite")).href
  );
  const vite = await createServer({
    root: project,
    server: { host: "127.0.0.1", port: 0, strictPort: false },
  });
  await vite.listen();
  return {
    vite,
    base: `http://127.0.0.1:${vite.httpServer.address().port}`,
    fixturePort,
  };
}

async function newPage(
  browser,
  theme,
  viewport = { width: 1280, height: 800 },
) {
  const context = await browser.newContext({ viewport });
  await context.addInitScript(
    ({ selectedTheme }) => {
      localStorage.setItem("auth_token", "fixture-token");
      localStorage.setItem("carbon-theme", selectedTheme);
      localStorage.setItem("carbon-motion", "reduced");
    },
    { selectedTheme: theme },
  );
  const page = await context.newPage();
  const log = {
    consoleErrors: [],
    consoleWarnings: [],
    pageErrors: [],
    responses: [],
    requestFailures: [],
  };
  page.on("console", (message) => {
    if (message.type() === "error") log.consoleErrors.push(message.text());
    if (message.type() === "warning") log.consoleWarnings.push(message.text());
  });
  page.on("pageerror", (error) => log.pageErrors.push(error.message));
  page.on("response", (response) => {
    const url = new URL(response.url());
    if (!url.pathname.startsWith("/carbonpanel.v1")) return;
    log.responses.push({
      method: url.pathname.split("/").at(-1),
      status: response.status(),
    });
  });
  page.on("requestfailed", (request) => {
    const url = new URL(request.url());
    if (!url.pathname.startsWith("/carbonpanel.v1")) return;
    log.requestFailures.push({
      method: url.pathname.split("/").at(-1),
      error: request.failure()?.errorText ?? "unknown",
    });
  });
  return { context, page, log };
}

async function assertNoToast(page, label) {
  const toastCount = await page.locator("[data-sonner-toast]").count();
  assert.equal(
    toastCount,
    0,
    `${label}: exactly one failure surface means no RPC toast`,
  );
}

async function failureSurface(page, routeName) {
  if (routeName === "servers") {
    const alert = page.locator('[role="alert"]');
    await alert.first().waitFor({ timeout: 35_000 });
    return {
      alert,
      title: "Failed to load servers",
      message: /timed out/i,
      retry: page.getByRole("button", { name: "Retry" }),
    };
  }
  const alert = page.locator('[role="alert"]');
  await page
    .getByText("Failed to load dashboard", { exact: true })
    .waitFor({ timeout: 35_000 });
  return {
    alert,
    title: "Failed to load dashboard",
    message: /timed out/i,
    retry: page.getByRole("button", { name: "Retry" }),
  };
}

async function setLightTheme(page) {
  await page.locator('header button[aria-haspopup="menu"]').click();
  await page.getByRole("menuitem", { name: "Preferences" }).click();
  await page.getByLabel("Theme").selectOption("light");
  await page.keyboard.press("Escape");
  await page.waitForFunction(
    () =>
      document.documentElement.getAttribute("data-carbon-theme") === "light" &&
      !document.documentElement.classList.contains("dark"),
  );
}

async function focusRetryByKeyboard(page, retry) {
  await page.evaluate(() =>
    document.activeElement instanceof HTMLElement
      ? document.activeElement.blur()
      : null,
  );
  const seen = [];
  for (let i = 0; i < 150; i += 1) {
    await page.keyboard.press("Tab");
    const active = await page.evaluate(() => {
      const element = document.activeElement;
      if (!(element instanceof HTMLElement)) return null;
      return {
        tag: element.tagName,
        text: (element.textContent ?? "").trim().replace(/\s+/g, " "),
        outlineWidth: getComputedStyle(element).outlineWidth,
      };
    });
    if (!active) continue;
    seen.push(active.text);
    const focusedRetry = await retry.evaluate(
      (element) => document.activeElement === element,
    );
    if (focusedRetry) {
      assert.equal(
        active.outlineWidth,
        "2px",
        "keyboard focus shows the focus ring",
      );
      return seen;
    }
  }
  throw new Error(
    `Retry was not reached by keyboard. Tab order: ${seen.join(" | ")}`,
  );
}

async function runFleetScenario(browser, base, routeName) {
  const prefix = routeName === "servers" ? "servers" : "dashboard";
  const { context, page, log } = await newPage(browser, "dark");
  const started = Date.now();
  let recovered = false;
  const result = {
    route: routeName,
    startedAt: new Date(started).toISOString(),
    screenshots: {},
  };
  try {
    await page.goto(`${base}/${routeName === "servers" ? "servers" : ""}`, {
      waitUntil: "domcontentloaded",
    });
    if (routeName === "servers") {
      await page
        .locator('[role="status"][aria-label="Loading servers"]')
        .waitFor({ timeout: 15_000 });
    }
    const surface = await failureSurface(page, routeName);
    result.failureMs = Date.now() - started;
    result.title = surface.title;
    const alertCount = await page.locator('[role="alert"]').count();
    const alertText = (await surface.alert.first().innerText()).replace(
      /\s+/g,
      " ",
    );
    assert.equal(alertCount, 1, `${prefix}: exactly one failure surface`);
    assert.match(
      alertText,
      new RegExp(surface.title),
      `${prefix}: failure title`,
    );
    assert.match(alertText, surface.message, `${prefix}: timeout message`);
    assert.equal(
      await surface.retry.count(),
      1,
      `${prefix}: exactly one Retry`,
    );
    await assertNoToast(page, prefix);
    assert.equal(log.pageErrors.length, 0, `${prefix}: no page errors`);
    const silent = state.listHeaders.every((entry) => entry.silent);
    assert.ok(silent, `${prefix}: every ListServers request is silent`);
    result.listRequestsBeforeRetry = state.listHeaders.length;
    result.listRequestHeaders = state.listHeaders;
    result.failureScreenshot = `01-${prefix}-failure-1280x800-dark.png`;
    result.screenshots.desktopDark = result.failureScreenshot;
    await page.screenshot({
      path: path.join(outDir, result.failureScreenshot),
      fullPage: true,
    });

    await page.setViewportSize({ width: 390, height: 844 });
    result.screenshots.narrowDark = `02-${prefix}-failure-390x844-dark.png`;
    await page.screenshot({
      path: path.join(outDir, result.screenshots.narrowDark),
      fullPage: true,
    });
    const overflow = await page.evaluate(() => ({
      scrollWidth: document.documentElement.scrollWidth,
      clientWidth: document.documentElement.clientWidth,
    }));
    result.narrowOverflow = overflow;
    assert.ok(
      overflow.scrollWidth <= overflow.clientWidth + 1,
      `${prefix}: no horizontal overflow at 390px`,
    );

    await page.setViewportSize({ width: 1280, height: 800 });
    await setLightTheme(page);
    result.screenshots.desktopLight = `03-${prefix}-failure-1280x800-light.png`;
    await page.screenshot({
      path: path.join(outDir, result.screenshots.desktopLight),
      fullPage: true,
    });
    await page.setViewportSize({ width: 390, height: 844 });
    result.screenshots.narrowLight = `04-${prefix}-failure-390x844-light.png`;
    await page.screenshot({
      path: path.join(outDir, result.screenshots.narrowLight),
      fullPage: true,
    });

    await page.setViewportSize({ width: 1280, height: 800 });
    result.tabOrderToRetry = await focusRetryByKeyboard(page, surface.retry);
    state.listMode = "ok";
    const beforeRetry = state.listHeaders.length;
    await page.keyboard.press("Enter");
    await page
      .getByText(fleet[0].name, { exact: true })
      .first()
      .waitFor({ timeout: 10_000 });
    await page
      .getByText(fleet[1].name, { exact: true })
      .first()
      .waitFor({ timeout: 10_000 });
    // Let the row stagger settle so the recovered screenshot shows the fleet.
    await page.waitForTimeout(400);
    recovered = true;
    result.retryRequests = state.listHeaders.length - beforeRetry;
    assert.equal(
      result.retryRequests,
      1,
      `${prefix}: Retry starts exactly one fresh ListServers`,
    );
    assert.equal(
      await page.locator('[role="alert"]').count(),
      0,
      `${prefix}: Retry clears failure`,
    );
    await assertNoToast(page, `${prefix} recovered`);
    result.screenshots.desktopRecovered = `05-${prefix}-recovered-1280x800-light.png`;
    await page.screenshot({
      path: path.join(outDir, result.screenshots.desktopRecovered),
      fullPage: true,
    });

    const afterSuccess = state.listHeaders.length;
    await page.waitForTimeout(3_000);
    result.extraRequestsWithin3s = state.listHeaders.length - afterSuccess;
    assert.equal(
      result.extraRequestsWithin3s,
      0,
      `${prefix}: no tight retry/poll loop`,
    );
    // The layout's pre-existing 10s inventory watch is separate from the
    // deadline. Record it instead of pretending it does not exist.
    await page.waitForTimeout(8_500);
    result.requestsBetween3sAnd11_5s = state.listHeaders.length - afterSuccess;
    result.listRequestsTotal = state.listHeaders.length;
    result.listStatuses = state.listStatuses;
  } finally {
    releaseHeld();
    result.recovered = recovered;
    result.consoleErrors = log.consoleErrors;
    result.consoleWarnings = log.consoleWarnings;
    result.pageErrors = log.pageErrors;
    result.responses = log.responses;
    result.requestFailures = log.requestFailures;
    await context.close();
  }
  return result;
}

async function runUnauthenticated(browser, base) {
  resetFixture("unauthenticated");
  const { context, page, log } = await newPage(browser, "dark");
  const result = {
    route: "servers",
    scenario: "unauthenticated",
    screenshots: {},
  };
  try {
    await page.goto(`${base}/servers`, { waitUntil: "domcontentloaded" });
    await page.waitForURL("**/login", { timeout: 15_000 });
    assert.equal(new URL(page.url()).pathname, "/login");
    const token = await page.evaluate(() => localStorage.getItem("auth_token"));
    assert.equal(token, null, "Unauthenticated clears the stored session");
    assert.match(await page.locator("body").innerText(), /sign in/i);
    await assertNoToast(page, "unauthenticated");
    result.finalPath = new URL(page.url()).pathname;
    result.tokenAfter = token;
    result.logoutRequests = state.requests.filter(
      (entry) => entry.method === "Logout",
    ).length;
    result.listStatuses = state.listStatuses;
    result.screenshots.login = "06-unauthenticated-login-1280x800-dark.png";
    await page.screenshot({
      path: path.join(outDir, result.screenshots.login),
      fullPage: true,
    });
    result.consoleErrors = log.consoleErrors;
    result.pageErrors = log.pageErrors;
    result.responses = log.responses;
  } finally {
    releaseHeld();
    await context.close();
  }
  return result;
}

async function runPermissionDenied(browser, base) {
  resetFixture("permission-denied");
  const { context, page, log } = await newPage(browser, "dark");
  const result = {
    route: "library",
    scenario: "permission-denied",
    screenshots: {},
  };
  try {
    await page.goto(`${base}/library`, { waitUntil: "domcontentloaded" });
    // The Library route appends denial copy after #830; match the stable
    // prefix so the appended sentence is tolerated.
    const denial = page.getByText(
      /^Running server inventory access was denied\./,
    );
    await denial.waitFor({ timeout: 15_000 });
    assert.equal(
      await denial.count(),
      1,
      "one existing permission state is shown",
    );
    assert.equal(state.listStatuses.at(-1), 403);
    await assertNoToast(page, "permission denied");
    result.denialText = await denial.innerText();
    result.listStatuses = state.listStatuses;
    result.screenshots.libraryDenied =
      "07-permission-denied-library-1280x800-dark.png";
    await page.screenshot({
      path: path.join(outDir, result.screenshots.libraryDenied),
      fullPage: true,
    });
    result.consoleErrors = log.consoleErrors;
    result.pageErrors = log.pageErrors;
    result.responses = log.responses;
  } finally {
    releaseHeld();
    await context.close();
  }
  return result;
}

let vite;
let browser;
const report = {
  schemaVersion: 1,
  kind: "oss503-list-timeout-browser-evidence",
  generatedAt: new Date().toISOString(),
  head: process.env.OSS503_HEAD ?? null,
  browser: null,
  base: null,
  scenarios: {},
  limits: [],
};

async function writeReport() {
  await fs.mkdir(outDir, { recursive: true });
  await fs.writeFile(
    path.join(outDir, "report.json"),
    JSON.stringify(report, null, 2),
  );
  await fs.writeFile(
    path.join(outDir, "report.md"),
    [
      "# OSS-503 ListServers deadline browser evidence",
      "",
      `Head: ${report.head ?? "(not set; see run command)"}`,
      `Browser: ${report.browser?.browserVersion ?? "(not launched)"} (Playwright ${report.browser?.driverVersion ?? "?"})`,
      `Base: ${report.base ?? "(not started)"}`,
      "",
      ...Object.entries(report.scenarios).flatMap(([name, value]) => [
        `## ${name}`,
        "",
        "```json",
        JSON.stringify(value, null, 2),
        "```",
        "",
      ]),
      ...(report.error ? [`## Error`, "", "```", report.error, "```", ""] : []),
    ].join("\n"),
  );
}

try {
  const started = await start();
  vite = started.vite;
  report.base = started.base;
  report.fixturePort = started.fixturePort;
  const launched = await launchReviewBrowser();
  browser = launched.browser;
  report.browser = launched.metadata;

  // Let Vite finish dependency optimization against a normal response before
  // the timed scenarios; a first-load reload would corrupt the 20s measurement.
  resetFixture("ok");
  const warm = await newPage(browser, "dark");
  try {
    await warm.page.goto(`${report.base}/servers`, {
      waitUntil: "domcontentloaded",
    });
    await warm.page
      .getByText(fleet[0].name, { exact: true })
      .first()
      .waitFor({ timeout: 45_000 });
    report.warmup = {
      requests: state.requests.length,
      statuses: state.listStatuses,
    };
  } finally {
    await warm.context.close();
    releaseHeld();
  }
  resetFixture("hang");
  report.scenarios.servers = await runFleetScenario(
    browser,
    report.base,
    "servers",
  );
  await writeReport();

  resetFixture("hang");
  report.scenarios.dashboard = await runFleetScenario(
    browser,
    report.base,
    "dashboard",
  );
  await writeReport();

  report.scenarios.unauthenticated = await runUnauthenticated(
    browser,
    report.base,
  );
  await writeReport();
  report.scenarios.permissionDenied = await runPermissionDenied(
    browser,
    report.base,
  );

  report.limits = [
    "Real Chromium against the real SvelteKit route, but the RPC transport is a disposable loopback Connect JSON fixture, not the Go server or Docker.",
    "The hung ListServers is a held HTTP response; it does not exercise the Go server\u2019s 15s HTTP write_timeout itself.",
    "Auth, permissions and the fleet payload are fixture-generated; no live controller state is read.",
    "Theme is switched through the real Preferences dialog after the failure state is reached.",
    "The layout\u2019s pre-existing 10s inventory watch is recorded separately; the deadline adds no retry loop.",
  ];
  await writeReport();
  console.log(JSON.stringify(report, null, 2));
} catch (error) {
  report.error =
    error instanceof Error ? `${error.stack ?? error.message}` : String(error);
  await writeReport();
  console.error(report.error);
  process.exitCode = 1;
} finally {
  releaseHeld();
  await browser?.close();
  await vite?.close();
  fixture.close();
}
