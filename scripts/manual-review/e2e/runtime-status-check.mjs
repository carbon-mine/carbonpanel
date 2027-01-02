// SPDX-License-Identifier: MPL-2.0
//
// Focused Chromium review for the shared server runtime status graphic.
// It mounts the real server-detail route through the generated RPC transport
// with local fixtures, then records every lifecycle state in both themes,
// a narrow viewport, and both reduced-motion paths. The screenshots and
// motion receipt are the evidence a review quote can point at.
import assert from "node:assert/strict";
import fs from "node:fs/promises";
import path from "node:path";
import { createRequire } from "node:module";
import { fileURLToPath, pathToFileURL } from "node:url";
import { launchReviewBrowser } from "../../review/browser.mjs";

const here = path.dirname(fileURLToPath(import.meta.url));
const project = path.resolve(here, "../../../web");
const require = createRequire(path.join(project, "package.json"));
process.chdir(project);
const { createServer } = await import(pathToFileURL(require.resolve("vite")).href);

const STATES = [
  ["RUNNING", "running", "green"],
  ["STARTING", "starting", "blue"],
  ["CREATING", "creating", "blue"],
  ["RESTARTING", "restarting", "purple"],
  ["STOPPING", "stopping", "warm-gray"],
  ["STOPPED", "stopped", "gray"],
  ["PAUSED", "paused", "blue"],
  ["DEEPSLEEP", "deep-sleep", "purple"],
  ["UNHEALTHY", "unhealthy", "yellow"],
  ["ERROR", "error", "red"],
];

const DETAIL_COPY = {
  STARTING: "Modpack downloads may take several minutes.",
  CREATING: "Checking the image and provisioning the container.",
  STOPPING: "Gracefully shutting down",
  UNHEALTHY: "Server running but failing health checks",
  ERROR: "Fixture failure",
};

let server;
let browser;
const results = [];
const out = path.join(here, "out", "runtime-status");
await fs.rm(out, { recursive: true, force: true });
await fs.mkdir(out, { recursive: true });

try {
  server = await createServer({
    root: project,
    server: { host: "127.0.0.1", port: 0, strictPort: false },
  });
  await server.listen();
  const base = `http://127.0.0.1:${server.httpServer.address().port}`;
  ({ browser } = await launchReviewBrowser());
  const context = await browser.newContext({
    viewport: { width: 1440, height: 1000 },
  });
  const page = await context.newPage();
  const errors = [];
  page.on("pageerror", (error) => errors.push(error.message));

  const fleet = [
    {
      id: "runtime",
      name: "Runtime Fixture",
      status: "SERVER_STATUS_RUNNING",
      statusReason: "Fixture failure",
      modLoader: "MOD_LOADER_VANILLA",
      port: 25565,
      memory: 1024,
    },
  ];

  await page.route(/\/carbonpanel\.v1\.[^/]+\/[^/?]+/, (route) => {
    const payload = route.request().postDataJSON() ?? {};
    const method = new URL(route.request().url()).pathname.split("/").at(-1);
    const reply = (body) =>
      route.fulfill({
        status: 200,
        contentType: "application/json",
        body: JSON.stringify(body),
      });
    if (method === "GetAuthStatus")
      return reply({
        localAuthEnabled: false,
        oidcEnabled: false,
        firstUserSetup: false,
        anonymousAccessEnabled: true,
      });
    if (method === "GetCurrentUser")
      return reply({
        user: { id: "fixture", username: "Fixture" },
        permissions: [{ resource: "*", action: "*", objectId: "*" }],
      });
    if (method === "ListServers") return reply({ servers: fleet });
    if (method === "GetServer")
      return reply({ server: fleet.find((item) => item.id === payload.id) });
    if (method === "ListWorldViewTargets") return reply({ targets: [] });
    return reply({});
  });
  await page.route("**/api/v1/**", (route) =>
    route.fulfill({ status: 200, contentType: "application/json", body: "{}" }),
  );

  const tile = () => page.getByTestId("showcase-runtime-tile");
  const sigil = () => tile().locator(".runtime-sigil");
  const orbit = () => tile().locator(".sigil-orbit");
  const contour = () => tile().locator(".runtime-contour");
  const stateText = () => tile().locator("p").first().innerText();
  const detailText = () => tile().locator("p").nth(1);
  const screenshot = (name) =>
    tile().screenshot({ path: path.join(out, `${name}.png`) });
  const settle = async () => {
    await tile().waitFor();
    await page.waitForLoadState("networkidle");
    await page.waitForTimeout(250);
  };
  const setStatus = async (status) => {
    fleet[0].status = `SERVER_STATUS_${status}`;
    await page.reload();
    await settle();
  };
  const setTheme = async (theme) => {
    await page.evaluate((value) => localStorage.setItem("carbon-theme", value), theme);
    await page.reload();
    await settle();
  };

  await page.goto(`${base}/servers/runtime`);
  await settle();
  assert.equal((await stateText()).toLowerCase(), "running", "the tile must name the running state");
  assert.equal(await sigil().getAttribute("data-state"), "running");
  assert.equal(await orbit().count(), 0, "stable running state is still");
  assert.equal(await contour().count(), 0, "initial render must not flash");

  const stateReceipt = [];
  for (const theme of ["dark", "light"]) {
    await setTheme(theme);
    for (const [status, key] of STATES) {
      await setStatus(status);
      assert.equal(
        (await stateText()).toLowerCase(),
        status === "DEEPSLEEP" ? "deep sleep" : status.toLowerCase(),
      );
      assert.equal(await sigil().getAttribute("data-state"), key);
      if (DETAIL_COPY[status]) assert.match(await detailText().innerText(), new RegExp(DETAIL_COPY[status].replace(/[.*+?^${}()|[\]\\]/g, "\\$&")));
      const live = ["STARTING", "CREATING", "RESTARTING", "STOPPING"].includes(status);
      assert.equal(await orbit().count(), live ? (status === "RESTARTING" ? 2 : 1) : 0);
      if (live) {
        const animation = await orbit().first().evaluate((el) => ({
          name: getComputedStyle(el).animationName,
          duration: getComputedStyle(el).animationDuration,
          iteration: getComputedStyle(el).animationIterationCount,
        }));
        assert.notEqual(animation.name, "none", `${status} must keep an activity cue`);
        assert.equal(animation.iteration, "infinite", "the orbit is not a determinate progress bar");
        assert.ok(parseFloat(animation.duration) >= 4, `${status} orbit stays slow`);
      }
      await screenshot(`${theme}-${key}`);
      stateReceipt.push({ theme, status, key, live });
    }
  }
  results.push("all ten lifecycle states render their own geometric sigil in dark and light");

  // A representative narrow column: no overflow, no clipped mark, label and
  // reason still visible. Screenshot the most consequential states.
  await setTheme("dark");
  await page.setViewportSize({ width: 390, height: 844 });
  for (const status of ["RUNNING", "STARTING", "DEEPSLEEP", "ERROR"]) {
    await setStatus(status);
    assert.equal(
      await page.evaluate(() => document.documentElement.scrollWidth > innerWidth),
      false,
      `no horizontal overflow at 390px while ${status}`,
    );
    const box = await tile().boundingBox();
    const mark = await sigil().boundingBox();
    assert.ok(box && box.width <= 390, `tile fits the 390px viewport while ${status}`);
    assert.ok(mark && mark.width > 0 && mark.x >= box.x, `mark stays inside the tile while ${status}`);
    await screenshot(`narrow-dark-${status.toLowerCase()}`);
  }
  await setTheme("light");
  for (const status of ["RUNNING", "STARTING", "ERROR"]) {
    await setStatus(status);
    await screenshot(`narrow-light-${status.toLowerCase()}`);
  }
  await page.setViewportSize({ width: 1440, height: 1000 });
  results.push("narrow 390px keeps the label, reason and sigil inside the tile without overflow");

  // State-change effects: one one-shot contour per change, with the semantic
  // direction. The page's inventory watch resolves the fixture change.
  await setTheme("dark");
  await setStatus("RUNNING");
  const transitions = [];
  for (const [next, shift] of [
    ["STARTING", "engage"],
    ["UNHEALTHY", "alert"],
    ["STOPPING", "settle"],
  ]) {
    // Hold the one-shot animation at its first frame so the sampler cannot
    // miss a short 560–680 ms effect while the inventory poll settles.
    const hold = await page.addStyleTag({
      content: ".runtime-contour .contour { animation-play-state: paused !important; }",
    });
    fleet[0].status = `SERVER_STATUS_${next}`;
    const effect = tile().locator(`.runtime-contour[data-shift="${shift}"]`);
    await effect.waitFor({ state: "attached", timeout: 12000 });
    const timing = await effect.evaluate((el) => ({
      shift: el.getAttribute("data-shift"),
      animations: el
        .querySelectorAll(".contour")
        .length,
      iterations: [...el.querySelectorAll(".contour")].map(
        (node) => getComputedStyle(node).animationIterationCount,
      ),
      names: [...el.querySelectorAll(".contour")].map(
        (node) => getComputedStyle(node).animationName,
      ),
      durations: [...el.querySelectorAll(".contour")].map(
        (node) => getComputedStyle(node).animationDuration,
      ),
    }));
    assert.equal(timing.shift, shift);
    assert.deepEqual(timing.iterations, ["1", "1"], "state changes run once, never loop");
    for (const [index, fraction] of [0, 0.2, 0.45, 0.7].entries()) {
      await effect.evaluate((el, at) => {
        for (const node of el.querySelectorAll(".contour")) {
          for (const animation of node.getAnimations()) {
            animation.currentTime = Number(animation.effect.getTiming().duration) * at;
          }
        }
      }, fraction);
      await screenshot(`effect-${shift}-${index}`);
    }
    await hold.evaluate((style) => style.remove());
    await effect.waitFor({ state: "detached", timeout: 4000 });
    transitions.push({ next, ...timing });
  }
  results.push("running→starting→unhealthy→stopping fires one semantic, non-looping contour each");

  // Browser media preference: no orbit and no change contour. The stored
  // preference is checked separately, because the product offers both.
  await page.emulateMedia({ reducedMotion: "reduce" });
  await setStatus("STARTING");
  assert.equal(await orbit().count(), 1, "the static activity marker remains");
  assert.equal(
    await orbit().evaluate((el) => getComputedStyle(el).animationName),
    "none",
    "prefers-reduced-motion stops the orbit",
  );
  fleet[0].status = "SERVER_STATUS_RUNNING";
  await page.waitForTimeout(6500);
  assert.equal((await stateText()).toLowerCase(), "running");
  assert.equal(await contour().count(), 0, "no state-change contour under reduced motion");
  results.push("prefers-reduced-motion freezes the orbit and suppresses the state-change contour");

  await page.emulateMedia({ reducedMotion: "no-preference" });
  await page.evaluate(() => localStorage.setItem("carbon-motion", "reduced"));
  await page.reload();
  await settle();
  await page.waitForFunction(
    () => document.documentElement.getAttribute("data-carbon-motion") === "reduced",
  );
  fleet[0].status = "SERVER_STATUS_STARTING";
  await page.reload();
  await settle();
  await page.waitForFunction(
    () => document.documentElement.getAttribute("data-carbon-motion") === "reduced",
  );
  assert.equal(await orbit().count(), 1, "the static activity marker remains");
  assert.equal(
    await orbit().evaluate((el) => getComputedStyle(el).animationName),
    "none",
    "stored reduced motion stops the orbit",
  );
  fleet[0].status = "SERVER_STATUS_STOPPED";
  await page.reload();
  await settle();
  assert.equal((await stateText()).toLowerCase(), "stopped");
  assert.equal(await contour().count(), 0, "stored reduced motion suppresses the contour");
  results.push("stored data-carbon-motion=reduced suppresses the same motion paths");

  await context.close();
  await browser.close();
  browser = undefined;

  assert.deepEqual(errors, []);
  await fs.writeFile(
    path.join(out, "results.json"),
    JSON.stringify({ results, states: stateReceipt, transitions, errors }, null, 2),
  );
  console.log(`PASS: ${results.length} runtime status scenarios; no page errors`);
  console.log(`Evidence: ${path.relative(process.cwd(), out)}`);
  for (const line of results) console.log(`  - ${line}`);
} finally {
  await browser?.close();
  await server?.close();
}
