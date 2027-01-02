#!/usr/bin/env node
// SPDX-License-Identifier: MPL-2.0
import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import { randomBytes } from "node:crypto";
import { readFileSync, writeFileSync } from "node:fs";
import { createRequire } from "node:module";
import { resolve } from "node:path";
import { setTimeout as sleep } from "node:timers/promises";
import { pathToFileURL } from "node:url";

function minecraftClient() {
  const require = createRequire(resolve(process.env.QUALIFY_NPM_PREFIX, "package.json"));
  return require("minecraft-protocol").createClient;
}

const base = "http://127.0.0.1:18080";
const username = "compose-qualifier";
const player = "CarbonQual";
const version = "1.21.1";
const baselineDescription = "Compose qualification before upgrade";
const upgradedDescription = "Compose qualification after upgrade";
const [phase, stateFile] = process.argv.slice(2);
let token;

// Undici reports the socket error on error.cause.code, not in error.message.
export function transportCause(error) {
  const codes = [];
  let cause = error && error.cause;
  for (let depth = 0; cause && depth < 5; depth++) {
    if (cause.code) codes.push(String(cause.code));
    cause = cause.cause;
  }
  return { codes, text: codes.join(" ") + " " + String((error && error.message) || "") };
}

export function safeToRetry(service, method, body) {
  // Reads are always safe. Mutations are retried only with an idempotency key,
  // or when the only effect is re-issuing a deterministic fixture console
  // command (gamerule/save-all/list) whose repeated execution is harmless.
  const reads = new Set(["GetServer", "ListNodes", "GetNextAvailablePort", "GetImportJob",
    "GetUploadStatus", "GetBinding", "ListBackups", "ListActivityLogs", "CheckCompatibility", "Login"]);
  if (reads.has(method)) return true;
  // Connect clients in this harness use both proto (request_id) and JS
  // (requestId) spellings; either is a stable idempotency key.
  if (body && ((typeof body.request_id === "string" && body.request_id) ||
    (typeof body.requestId === "string" && body.requestId))) return true;
  if (service === "ServerService" && method === "SendCommand") return true;
  return false;
}

async function rpc(service, method, body = {}) {
  const headers = { "Content-Type": "application/json", "Connect-Protocol-Version": "1" };
  if (token) headers.Authorization = "Bearer " + token;
  let response;
  for (let attempt = 0; attempt < 3; attempt++) {
    try {
      response = await fetch(base + "/carbonpanel.v1." + service + "/" + method, {
        method: "POST", headers, body: JSON.stringify(body), signal: AbortSignal.timeout(20000),
      });
      break;
    } catch (error) {
      const cause = transportCause(error);
      const transient = /UND_ERR_SOCKET|ECONNRESET|EPIPE|ETIMEDOUT|UND_ERR_CONNECT_TIMEOUT/.test(cause.text);
      if (!transient || attempt === 2) {
        console.log("Controller RPC " + service + "/" + method + " failed: " + cause.text);
        throw error;
      }
      if (!safeToRetry(service, method, body)) {
        console.log("Non-idempotent mutation failed with " + cause.text + "; not replaying");
        throw error;
      }
      console.log("Transient controller socket close (" + cause.text + ") on " + service + "/" + method + "; retrying safely");
      await sleep(1000);
    }
  }
  if (!response.ok) throw new Error(service + "/" + method + ": " + response.status + " " + await response.text());
  return response.json();
}

async function waitFor(label, seconds, attempt) {
  const deadline = Date.now() + seconds * 1000;
  let lastError;
  do {
    try {
      return await attempt();
    } catch (error) {
      lastError = error;
      await sleep(2000);
    }
  } while (Date.now() < deadline);
  throw new Error(label + ": " + lastError.message);
}

async function serverRecord(id) {
  return (await rpc("ServerService", "GetServer", { id })).server;
}

async function command(id, text) {
  const result = await rpc("ServerService", "SendCommand", { id, command: text });
  assert.equal(result.success, true, result.error);
  assert.ok(result.output, "console did not return output for " + text);
  return result.output;
}

function connectPlayer(port) {
  return new Promise((resolve, reject) => {
    const client = minecraftClient()({
      host: "127.0.0.1", port, version, username: player, auth: "offline",
    });
    const timeout = setTimeout(() => fail(new Error("client never reached Play state")), 12000);
    function fail(reason) {
      clearTimeout(timeout);
      client.end("qualification connection failed");
      reject(reason);
    }
    client.on("error", fail);
    client.once("end", reason => fail(new Error("connection ended: " + reason)));
    // This packet is sent after the game login and configuration states and
    // requires a client acknowledgement before normal world movement.
    client.once("position", packet => {
      clearTimeout(timeout);
      client.write("teleport_confirm", { teleportId: packet.teleportId });
      resolve(client);
    });
  });
}

async function assertJoin(id, port) {
  await waitFor("Minecraft Play and online roster", 120, async () => {
    const client = await connectPlayer(port);
    try {
      const roster = await command(id, "list");
      assert.match(roster, new RegExp("\\b" + player + "\\b"));
      console.log("Joined Minecraft " + version + ", acknowledged position, and appeared in server console roster");
    } finally {
      client.end("qualification finished");
    }
  });
}

async function main() {
  const fresh = phase === "create";
  const state = fresh ? { password: randomBytes(24).toString("hex") } : JSON.parse(readFileSync(stateFile));
  await waitFor("Panel health", 90, async () => {
    const response = await fetch(base + "/healthz", { signal: AbortSignal.timeout(5000) });
    assert.ok(response.ok, "/healthz status " + response.status);
  });
  const credentials = { username, password: state.password };
  if (fresh) await rpc("AuthService", "Register", credentials);
  token = (await rpc("AuthService", "Login", credentials)).token;
  assert.ok(token, "fixture admin could not sign in");

  if (fresh) {
    // Shipped Compose has no auto-registered local node row. Register the
    // Unix-socket node explicitly if absent and place fixture servers on its
    // real UUID so the supported node-id/endpoint-generation path is tested.
    const { nodes = [] } = await rpc("NodeService", "ListNodes");
    let node = nodes.find(candidate => candidate.host === "unix:///var/run/docker.sock" && candidate.enabled !== false);
    if (!node) {
      node = (await rpc("NodeService", "CreateNode", {
        name: "qualification-local", host: "unix:///var/run/docker.sock",
        enabled: true, maxMemoryMb: 4096, maxServers: 4,
      })).node;
    }
    assert.equal(node.isLocal, true, "Unix-socket fixture node must be classified local");
    state.nodeId = node.id;
    assert.ok(state.nodeId, "fixture node has no id");
    state.port = (await rpc("ServerService", "GetNextAvailablePort")).port;
    assert.ok(state.port, "no game port allocated");
    const memoryOverrideMib = process.env.QUALIFY_MEMORY_LIMIT_MIB
      ? Number(process.env.QUALIFY_MEMORY_LIMIT_MIB)
      : undefined;
    const dockerOverrides = { environment: { ONLINE_MODE: "FALSE" } };
    if (memoryOverrideMib) {
      // Proto/docker client unit is MiB; 2048 MiB becomes 2147483648 bytes in
      // HostConfig.Memory/MemorySwap (the visual "2048 MB" editor value).
      dockerOverrides.memoryLimit = String(memoryOverrideMib);
      state.memoryLimitMib = memoryOverrideMib;
    }
    const result = await rpc("ServerService", "CreateServer", {
      name: "compose-qualification",
      description: baselineDescription,
      mcVersion: version,
      modLoader: "MOD_LOADER_VANILLA",
      memory: 1024,
      maxPlayers: 5,
      port: state.port,
      node_id: state.nodeId,
      startImmediately: true,
      autoStart: true,
      dockerOverrides,
      requestId: "compose-qualification-create",
    });
    state.id = result.server.id;
    assert.ok(state.id, "create did not return a server ID");
    assert.equal(result.server.nodeId, state.nodeId,
      "server must be placed on the registered local node UUID");
    writeFileSync(stateFile, JSON.stringify(state), { mode: 0o600 });
  }

  function dockerHostMemory(containerId) {
    const inspected = JSON.parse(execFileSync("docker", [
      "inspect", "--format", "{{json .HostConfig}}", containerId,
    ], { encoding: "utf8" }).trim());
    return { Memory: inspected.Memory, MemorySwap: inspected.MemorySwap };
  }

  function expectedMemoryLimitBytes(mib) {
    return mib * 1024 * 1024;
  }

  if (phase === "assert-memory") {
    const expectedMib = Number(process.env.QUALIFY_MEMORY_LIMIT_MIB || state.memoryLimitMib);
    assert.ok(expectedMib, "assert-memory requires QUALIFY_MEMORY_LIMIT_MIB or state.memoryLimitMib");
    const server = await serverRecord(state.id);
    assert.equal(server.memory, 1024, "standard server memory must remain the requested 1024 MiB");
    const override = server.dockerOverrides;
    assert.ok(override, "GetServer must return dockerOverrides");
    assert.equal(String(override.memoryLimit), String(expectedMib),
      "GetServer must persist the exact memoryLimit override independently of standard memory");
    assert.equal(override.environment?.ONLINE_MODE, "FALSE",
      "existing fixture docker override environment must be preserved");
    const containerId = server.containerId || readFileSync(stateFile + ".container", "utf8").trim();
    assert.ok(containerId, "server has no container id for Docker memory inspection");
    const host = dockerHostMemory(containerId);
    const expectedBytes = expectedMemoryLimitBytes(expectedMib);
    assert.equal(host.Memory, expectedBytes, "Docker HostConfig.Memory must match the memory override");
    assert.equal(host.MemorySwap, expectedBytes, "Docker HostConfig.MemorySwap must match the 0-swap policy");
    console.log("Memory override verified: server.memory=1024 MiB, dockerOverrides.memoryLimit=" + expectedMib +
      " MiB, HostConfig.Memory=" + host.Memory + ", HostConfig.MemorySwap=" + host.MemorySwap);
    return;
  }

  if (phase === "update-memory") {
    const nextMib = Number(process.env.QUALIFY_MEMORY_LIMIT_MIB);
    assert.ok(nextMib, "update-memory requires QUALIFY_MEMORY_LIMIT_MIB");
    // Retain the existing fixture environment while changing only the memory
    // override, matching the normal server-settings edit path.
    await rpc("ServerService", "UpdateServer", {
      id: state.id,
      dockerOverrides: {
        environment: { ONLINE_MODE: "FALSE" },
        memoryLimit: String(nextMib),
      },
    });
    state.memoryLimitMib = nextMib;
    writeFileSync(stateFile, JSON.stringify(state), { mode: 0o600 });
    const server = await serverRecord(state.id);
    assert.equal(String(server.dockerOverrides?.memoryLimit), String(nextMib),
      "UpdateServer must persist the updated memoryLimit override");
    assert.equal(server.dockerOverrides?.environment?.ONLINE_MODE, "FALSE",
      "UpdateServer must retain the existing fixture environment");
    console.log("Updated memory override to " + nextMib + " MiB via UpdateServer");
    return;
  }

  if (phase === "start") {
    await rpc("ServerService", "StartServer", { id: state.id, requestId: "compose-qualification-start" });
    const server = await waitFor("fixture Minecraft startup after memory update", 250, async () => {
      const current = await serverRecord(state.id);
      assert.equal(current.status, "SERVER_STATUS_RUNNING");
      assert.ok(current.containerId, "server has no Docker container after start");
      return current;
    });
    writeFileSync(stateFile + ".container", server.containerId + "\n");
    console.log("Server started after memory override update, container " + server.containerId);
    return;
  }

  if (phase === "stop" || phase === "stop-after-memory-update") {
    // The two stops target different container incarnations.
    await rpc("ServerService", "StopServer", { id: state.id, requestId: "compose-qualification-" + phase });
    await waitFor("fixture Minecraft shutdown", 90, async () => {
      const server = await serverRecord(state.id);
      assert.equal(server.status, "SERVER_STATUS_STOPPED");
    });
    return;
  }

  const server = await waitFor("Minecraft startup", 250, async () => {
    const current = await serverRecord(state.id);
    assert.equal(current.status, "SERVER_STATUS_RUNNING");
    assert.ok(current.containerId, "server has no Docker container");
    return current;
  });
  assert.equal(server.description, phase === "post-change" ? upgradedDescription : baselineDescription);
  await assertJoin(state.id, state.port);

  if (fresh) {
    assert.match(await command(state.id, "gamerule keepInventory true"), /keepInventory.*true/i);
    await command(state.id, "save-all flush");
  }
  if (phase === "restart") {
    const startTime = () => execFileSync("docker", ["inspect", "--format", "{{.State.StartedAt}}", server.containerId], {
      encoding: "utf8",
    }).trim();
    const before = startTime();
    await rpc("ServerService", "RestartServer", { id: state.id, requestId: "compose-qualification-restart" });
    await waitFor("game container restart", 150, () => assert.notEqual(startTime(), before));
    await assertJoin(state.id, state.port);
  }
  assert.match(await command(state.id, "gamerule keepInventory"), /keepInventory.*true/i);
  console.log("World gamerule keepInventory remained true");
  if (phase === "post-upgrade") {
    await rpc("ServerService", "UpdateServer", { id: state.id, description: upgradedDescription });
    assert.equal((await serverRecord(state.id)).description, upgradedDescription);
    console.log("Post-upgrade database edit committed");
  }
  writeFileSync(stateFile + ".container", server.containerId + "\n");
}

if (process.argv[1] && pathToFileURL(resolve(process.argv[1])).href === import.meta.url) {
  await main();
}
