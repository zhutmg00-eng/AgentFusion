/**
 * Desktop controlled-start protocol v1 (docs/DESKTOP_PROTOCOL.md §7, Node side).
 *
 * Every case spawns the real `src/desktop/entry.js` against a throw-away data
 * root, on an ephemeral port (port 0 → actual port comes from the `ready`
 * frame), and never touches Electron or the network.
 */
import { TEST_DATA_ROOT } from "./_helpers/env.mjs";
import assert from "node:assert/strict";
import { spawn } from "node:child_process";
import crypto from "node:crypto";
import fs from "node:fs";
import http from "node:http";
import path from "node:path";
import readline from "node:readline";
import { test } from "node:test";
import { fileURLToPath } from "node:url";
import {
  MAX_INBOUND_FRAME_BYTES,
  PROTOCOL_VERSION,
  bearerToken,
  createInboundFramer,
  createFrameWriter,
  encodeFrame,
  isValidToken,
  tokensMatch,
} from "../src/desktop/protocol.js";

const REPO_ROOT = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "..");
const ENTRY = path.join(REPO_ROOT, "src", "desktop", "entry.js");
const CLI_ENTRY = path.join(REPO_ROOT, "src", "main.js");
const PACKAGE_VERSION = JSON.parse(fs.readFileSync(path.join(REPO_ROOT, "package.json"), "utf8")).version;

/** Booting the workspace (store, skills, hooks, harness) can take a few seconds. */
const BOOT_TIMEOUT_MS = 45_000;
/** init deadline in the contract is 10 s; leave room for scheduling noise. */
const SILENT_TIMEOUT_MS = 30_000;

let rootSeq = 0;

function freshDataRoot(label) {
  rootSeq += 1;
  return path.join(TEST_DATA_ROOT, `desktop-${label}-${rootSeq}`);
}

function newToken() {
  return crypto.randomBytes(32).toString("hex");
}

const delay = (ms) => new Promise((resolve) => setTimeout(resolve, ms));

function withTimeout(promise, ms, message) {
  return new Promise((resolve, reject) => {
    const timer = setTimeout(() => reject(new Error(message)), ms);
    timer.unref?.();
    promise.then(
      (value) => {
        clearTimeout(timer);
        resolve(value);
      },
      (err) => {
        clearTimeout(timer);
        reject(err);
      },
    );
  });
}

/**
 * Spawn the desktop entry and expose the NDJSON control channel.
 * Teardown kills the child and waits for it, so no process outlives the test.
 */
function startDesktop(t, { args, dataRoot }) {
  const child = spawn(process.execPath, [ENTRY, ...args], {
    cwd: REPO_ROOT,
    env: { ...process.env, FUSION_DATA_ROOT: dataRoot, FUSION_VERBOSE: "0" },
    stdio: ["pipe", "pipe", "pipe"],
  });
  const frames = [];
  const strayLines = [];
  const stderrLines = [];
  const waiters = new Set();
  child.stdin.on("error", () => {
    /* the child may exit mid-write (EPIPE) — the assertions below catch it */
  });

  const stdoutLines = readline.createInterface({ input: child.stdout });
  stdoutLines.on("line", (line) => {
    const text = line.trim();
    if (!text) return;
    let frame;
    try {
      frame = JSON.parse(text);
    } catch {
      strayLines.push(line); // stdout must carry control frames only
      return;
    }
    frames.push(frame);
    for (const waiter of [...waiters]) waiter(frame);
  });
  const stderrRl = readline.createInterface({ input: child.stderr });
  stderrRl.on("line", (line) => {
    stderrLines.push(line);
    if (stderrLines.length > 200) stderrLines.shift();
  });

  const exited = new Promise((resolve) => {
    child.on("exit", (code, signal) => resolve({ code, signal }));
  });
  child.on("error", () => {
    /* reported through the exit promise / assertions */
  });

  const handle = {
    child,
    frames,
    strayLines,
    stderrLines,
    exited,
    send(frame) {
      if (child.stdin.destroyed) return;
      child.stdin.write(`${typeof frame === "string" ? frame : JSON.stringify(frame)}\n`);
    },
    writeRaw(chunk) {
      if (child.stdin.destroyed) return;
      child.stdin.write(chunk);
    },
    waitForFrame(predicate, what, timeoutMs = BOOT_TIMEOUT_MS) {
      const seen = frames.find(predicate);
      if (seen) return Promise.resolve(seen);
      return new Promise((resolve, reject) => {
        const timer = setTimeout(() => {
          waiters.delete(onFrame);
          reject(new Error(`timed out waiting for ${what}; frames=${JSON.stringify(frames)}; stderr:\n${stderrLines.join("\n")}`));
        }, timeoutMs);
        const onFrame = (frame) => {
          if (!predicate(frame)) return;
          clearTimeout(timer);
          waiters.delete(onFrame);
          resolve(frame);
        };
        waiters.add(onFrame);
      });
    },
    waitForExit(timeoutMs = BOOT_TIMEOUT_MS) {
      return withTimeout(
        exited,
        timeoutMs,
        `child did not exit within ${timeoutMs}ms; frames=${JSON.stringify(frames)}; stderr:\n${stderrLines.join("\n")}`,
      );
    },
    async cleanup() {
      try {
        child.stdin.destroy();
      } catch {
        /* already gone */
      }
      try {
        if (child.exitCode === null && child.signalCode === null) child.kill("SIGKILL");
      } catch {
        /* already gone */
      }
      await withTimeout(exited, 5_000, "child survived SIGKILL").catch(() => {});
      stdoutLines.close();
      stderrRl.close();
    },
  };
  t.after(() => handle.cleanup());
  return handle;
}

/** Spawn any entry point once, collect raw output and wait for exit. */
async function runOnce(t, { entry, args, stdin, timeoutMs = BOOT_TIMEOUT_MS }) {
  const child = spawn(process.execPath, [entry, ...args], {
    cwd: REPO_ROOT,
    env: { ...process.env, FUSION_VERBOSE: "0" },
    stdio: ["pipe", "pipe", "pipe"],
  });
  let stdout = "";
  let stderr = "";
  child.stdout.on("data", (chunk) => {
    stdout += chunk.toString("utf8");
  });
  child.stderr.on("data", (chunk) => {
    stderr += chunk.toString("utf8");
  });
  child.stdin.on("error", () => {});
  if (stdin !== undefined) child.stdin.end(stdin);
  const exited = new Promise((resolve) => child.on("exit", (code, signal) => resolve({ code, signal })));
  t.after(async () => {
    try {
      child.stdin.destroy();
    } catch {
      /* already gone */
    }
    try {
      if (child.exitCode === null && child.signalCode === null) child.kill("SIGKILL");
    } catch {
      /* already gone */
    }
    await withTimeout(exited, 5_000, "child survived SIGKILL").catch(() => {});
  });
  const exit = await withTimeout(exited, timeoutMs, `child did not exit within ${timeoutMs}ms`);
  const frames = stdout
    .split("\n")
    .map((line) => line.trim())
    .filter(Boolean)
    .map((line) => {
      try {
        return JSON.parse(line);
      } catch {
        return null;
      }
    });
  return { exit, stdout, stderr, frames, frames_ok: frames.every(Boolean) };
}

/** Plain HTTP request that never retries and never follows redirects. */
function request(url, { method = "GET", headers = {} } = {}) {
  return new Promise((resolve, reject) => {
    const req = http.request(url, { method, headers, agent: false }, (res) => {
      const chunks = [];
      res.on("data", (chunk) => chunks.push(chunk));
      res.on("end", () => {
        resolve({
          status: res.statusCode,
          headers: res.headers,
          body: Buffer.concat(chunks).toString("utf8"),
        });
      });
    });
    req.on("error", reject);
    req.end();
  });
}

/** Request that resolves as soon as response headers arrive (for SSE). */
function requestHead(url, headers = {}) {
  return new Promise((resolve, reject) => {
    const req = http.request(url, { headers, agent: false }, (res) => {
      const result = { status: res.statusCode, headers: res.headers };
      res.destroy();
      req.destroy();
      resolve(result);
    });
    req.on("error", (err) => {
      if (err?.code === "ECONNRESET") return; // expected: we destroyed the stream
      reject(err);
    });
    req.end();
  });
}

function assertNoCors(headers, label) {
  for (const name of Object.keys(headers)) {
    assert.equal(name.startsWith("access-control-"), false, `${label} must not send ${name}`);
  }
}

const UUID_V4 = /^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/;

test("protocol primitives: line cap, chunk splits and token comparison", async () => {
  /* framing: split lines, CRLF, blank lines and two frames in one chunk */
  const frames = [];
  const errors = [];
  const framer = createInboundFramer({ onFrame: (frame) => frames.push(frame), onError: (err) => errors.push(err) });
  const init = JSON.stringify({ type: "init", protocol: PROTOCOL_VERSION, token: "a".repeat(64) });
  framer.push(init.slice(0, 10));
  framer.push(`${init.slice(10)}\r\n\n`);
  framer.push(`${JSON.stringify({ type: "shutdown" })}\n`);
  assert.deepEqual(frames.map((frame) => frame.type), ["init", "shutdown"]);
  assert.equal(frames[0].protocol, PROTOCOL_VERSION);
  assert.deepEqual(errors, []);

  /* exactly at the 64 KiB cap is fine, one byte over is a protocol error */
  const exact = createInboundFramer({ onFrame: () => {}, onError: (err) => errors.push(err) });
  const pad = "x".repeat(MAX_INBOUND_FRAME_BYTES - `{"p":""}`.length);
  exact.push(`${JSON.stringify({ p: pad })}\n`);
  assert.deepEqual(errors, []);
  const over = createInboundFramer({ onFrame: () => {}, onError: (err) => errors.push(err) });
  over.push(`{"p":"${"x".repeat(MAX_INBOUND_FRAME_BYTES)}"}\n`);
  assert.equal(errors.at(-1)?.code, "protocol_error");
  assert.equal(over.failed, true);

  /* malformed JSON and non-object frames are protocol errors */
  const broken = createInboundFramer({ onFrame: () => {}, onError: (err) => errors.push(err) });
  broken.push("not json\n");
  assert.equal(errors.at(-1)?.code, "protocol_error");
  const arrayFrame = createInboundFramer({ onFrame: () => {}, onError: (err) => errors.push(err) });
  arrayFrame.push("[1,2,3]\n");
  assert.equal(arrayFrame.failed, true);

  /* token shape and constant-time comparison */
  const token = newToken();
  assert.equal(isValidToken(token), true);
  assert.equal(isValidToken("A".repeat(64)), false);
  assert.equal(isValidToken("a".repeat(63)), false);
  assert.equal(isValidToken(null), false);
  assert.equal(tokensMatch(token, token), true);
  assert.equal(tokensMatch(token, newToken()), false);
  assert.equal(tokensMatch(token, `${token}0`), false);
  assert.equal(tokensMatch("not-a-token", "not-a-token"), false);
  assert.equal(bearerToken(`Bearer ${token}`), token);
  assert.equal(bearerToken(`bearer ${token}`), token);
  assert.equal(bearerToken(`Basic ${token}`), null);
  assert.equal(bearerToken(undefined), null);

  /* serialization: one NDJSON line per frame, flushed through a stream */
  const payload = encodeFrame({ type: "ready", protocol: PROTOCOL_VERSION });
  assert.equal(payload.toString("utf8").endsWith("\n"), true);
  assert.equal(JSON.parse(payload.toString("utf8")).protocol, PROTOCOL_VERSION);
  assert.throws(() => encodeFrame({ p: "x".repeat(2048) }, { maxBytes: 512 }), /exceeds/);
  const written = [];
  const writer = createFrameWriter({ write: (buffer, callback) => (written.push(buffer), callback(null)) });
  await writer.write({ type: "stopped", code: 0 });
  assert.equal(written.length, 1);
  assert.deepEqual(JSON.parse(written[0].toString("utf8")), { type: "stopped", code: 0 });
});

test("desktop mode gates every route behind the bearer token and drops the static root", { timeout: 120_000 }, async (t) => {
  const dataRoot = freshDataRoot("gate");
  const token = newToken();
  const desktop = startDesktop(t, { args: ["--data-root", dataRoot], dataRoot });
  desktop.send({ type: "init", protocol: 1, token });
  const ready = await desktop.waitForFrame((frame) => frame.type === "ready", "ready frame");

  /* §7: ready frame fields */
  assert.equal(ready.protocol, 1);
  assert.ok(Number.isInteger(ready.port) && ready.port >= 1 && ready.port <= 65535, `port=${ready.port}`);
  assert.match(String(ready.instanceId), UUID_V4);
  assert.equal(ready.version, PACKAGE_VERSION);
  assert.equal(ready.pid, desktop.child.pid);

  const base = `http://127.0.0.1:${ready.port}`;
  const auth = { Authorization: `Bearer ${token}` };

  /* §7: no token → 401 on every route, including SSE, raw bytes and downloads */
  for (const pathname of [
    "/api/health",
    "/api/events",
    "/api/sessions",
    "/api/context",
    "/api/sessions/abc/artifacts/file-1/raw",
    "/api/sessions/abc/artifacts/file-1/download",
    "/",
    "/static/app.js",
  ]) {
    const res = await request(base + pathname);
    assert.equal(res.status, 401, `${pathname} without a token must be 401`);
    assert.deepEqual(JSON.parse(res.body), { error: "unauthorized" }, `${pathname} 401 body`);
    assertNoCors(res.headers, `${pathname} (401)`);
  }

  /* wrong, truncated and over-long tokens are rejected too */
  for (const bad of ["b".repeat(64), token.slice(0, 63), `${token}0`, "not-a-token", ""]) {
    const res = await request(`${base}/api/health`, {
      headers: { Authorization: bad ? `Bearer ${bad}` : "Basic abc" },
    });
    assert.equal(res.status, 401, `token ${JSON.stringify(bad)} must be 401`);
    assertNoCors(res.headers, "bad token");
  }

  /* §7: with the token /api/health is 200 and keeps the CLI response shape */
  const health = await request(`${base}/api/health`, { headers: auth });
  assert.equal(health.status, 200);
  assertNoCors(health.headers, "/api/health");
  const payload = JSON.parse(health.body);
  assert.equal(payload.status, "ok");
  assert.equal(payload.version, PACKAGE_VERSION);
  assert.equal(path.resolve(payload.data_root), path.resolve(dataRoot));

  /* §7: the static root is closed even with a valid token, and never sends CORS */
  for (const pathname of ["/", "/static/app.js", "/static/index.html", "/favicon.ico"]) {
    const res = await request(base + pathname, { headers: auth });
    assert.equal(res.status, 404, `${pathname} must 404 in desktop mode`);
    assertNoCors(res.headers, `${pathname} (404)`);
  }

  /* §7: any Origin, a spoofed Host and cross-site fetch metadata are 403 */
  for (const origin of ["https://evil.example", "http://evil.example", base]) {
    const res = await request(`${base}/api/health`, { headers: { ...auth, Origin: origin } });
    assert.equal(res.status, 403, `Origin ${origin} must be 403`);
    assertNoCors(res.headers, "origin 403");
  }
  for (const host of ["evil.example", `evil.example:${ready.port}`, `127.0.0.1:${ready.port + 1}`]) {
    const res = await request(`${base}/api/health`, { headers: { ...auth, Host: host } });
    assert.equal(res.status, 403, `Host ${host} must be 403`);
  }
  for (const site of ["cross-site", "same-site"]) {
    const res = await request(`${base}/api/health`, { headers: { ...auth, "Sec-Fetch-Site": site } });
    assert.equal(res.status, 403, `Sec-Fetch-Site ${site} must be 403`);
  }
  /* the CLI navigation exception for "/" must not exist in desktop mode */
  const navigation = { ...auth, "Sec-Fetch-Site": "cross-site", "Sec-Fetch-Mode": "navigate", "Sec-Fetch-Dest": "document" };
  assert.equal((await request(base, { headers: navigation })).status, 403);

  /* §4.4: OPTIONS is 401 without a token and 204 with one, never any CORS header */
  const optionUnknown = await request(`${base}/api/sessions`, { method: "OPTIONS" });
  assert.equal(optionUnknown.status, 401);
  const optionAllowed = await request(`${base}/api/sessions`, { method: "OPTIONS", headers: auth });
  assert.equal(optionAllowed.status, 204);
  assertNoCors(optionAllowed.headers, "OPTIONS");

  /* SSE stays available (and gated) with the token */
  assert.equal((await requestHead(`${base}/api/events`)).status, 401);
  const sse = await requestHead(`${base}/api/events`, auth);
  assert.equal(sse.status, 200);
  assert.match(String(sse.headers["content-type"]), /^text\/event-stream/);
  assertNoCors(sse.headers, "/api/events");

  /* §7: shutdown → stopped → exit 0, and stdout carried frames only */
  assert.ok(desktop.stderrLines.some((line) => line.includes("[desktop]")), "logs belong on stderr");
  desktop.send({ type: "shutdown" });
  const stopped = await desktop.waitForFrame((frame) => frame.type === "stopped", "stopped frame", 15_000);
  assert.deepEqual(stopped, { type: "stopped", code: 0 });
  const exit = await desktop.waitForExit(15_000);
  assert.equal(exit.code, 0);
  assert.deepEqual(desktop.strayLines, [], "stdout must only carry control frames");
  assert.equal(desktop.frames.filter((frame) => frame.type === "ready").length, 1);
  /* a second shutdown must not produce a second terminal frame */
  assert.equal(desktop.frames.filter((frame) => frame.type === "stopped").length, 1);
});

test("init split across chunks is reassembled and stdin EOF stops the service", { timeout: 120_000 }, async (t) => {
  const dataRoot = freshDataRoot("eof");
  const token = newToken();
  const desktop = startDesktop(t, { args: ["--data-root", dataRoot], dataRoot });

  /* §3.3: the init line arrives in two chunks — the framer must rejoin them */
  const line = `${JSON.stringify({ type: "init", protocol: 1, token })}\n`;
  desktop.writeRaw(line.slice(0, 24));
  await delay(150);
  desktop.writeRaw(line.slice(24));

  const ready = await desktop.waitForFrame((frame) => frame.type === "ready", "ready frame");
  assert.equal(ready.protocol, 1);
  assert.ok(fs.existsSync(dataRoot), "the data root exists once the service is up");
  assert.equal((await request(`http://127.0.0.1:${ready.port}/api/health`, { headers: { Authorization: `Bearer ${token}` } })).status, 200);

  /* §2/§7: stdin EOF is equivalent to a shutdown frame */
  desktop.child.stdin.end();
  const stopped = await desktop.waitForFrame((frame) => frame.type === "stopped", "stopped frame", 15_000);
  assert.equal(stopped.code, 0);
  const exit = await desktop.waitForExit(15_000);
  assert.equal(exit.code, 0);
  assert.deepEqual(desktop.strayLines, []);
});

test("stdin closed before init emits no ready, no data root and exits non-zero", { timeout: 60_000 }, async (t) => {
  const dataRoot = freshDataRoot("closed");
  const desktop = startDesktop(t, { args: ["--data-root", dataRoot], dataRoot });
  desktop.child.stdin.end();
  const exit = await desktop.waitForExit(30_000);

  assert.notEqual(exit.code, 0, "must exit non-zero");
  assert.equal(desktop.frames.some((frame) => frame.type === "ready"), false, "no ready without init");
  assert.equal(desktop.frames.find((frame) => frame.type === "fatal")?.code, "bad_init");
  assert.equal(fs.existsSync(dataRoot), false, "the data root must not be created before init");
  assert.deepEqual(desktop.strayLines, []);
});

test("a frame other than init before init is rejected and creates nothing", { timeout: 60_000 }, async (t) => {
  const dataRoot = freshDataRoot("preinit");
  const desktop = startDesktop(t, { args: ["--data-root", dataRoot], dataRoot });
  desktop.send({ type: "shutdown" });
  const exit = await desktop.waitForExit(30_000);

  assert.notEqual(exit.code, 0);
  assert.equal(desktop.frames.some((frame) => frame.type === "ready"), false);
  assert.equal(desktop.frames.find((frame) => frame.type === "fatal")?.code, "bad_init");
  assert.equal(fs.existsSync(dataRoot), false);
  assert.deepEqual(desktop.strayLines, []);
});

test("an oversized inbound frame is a protocol error", { timeout: 60_000 }, async (t) => {
  const dataRoot = freshDataRoot("oversize");
  const desktop = startDesktop(t, { args: ["--data-root", dataRoot], dataRoot });
  /* 64 KiB cap: send a single JSON line far beyond it */
  desktop.writeRaw(`{"type":"init","protocol":1,"token":"${"a".repeat(80 * 1024)}"}\n`);
  const exit = await desktop.waitForExit(30_000);

  assert.notEqual(exit.code, 0);
  assert.equal(desktop.frames.some((frame) => frame.type === "ready"), false);
  const fatalFrame = desktop.frames.find((frame) => frame.type === "fatal");
  assert.equal(fatalFrame?.code, "protocol_error");
  assert.equal(fs.existsSync(dataRoot), false);
  assert.deepEqual(desktop.strayLines, []);
});

test("without init the service neither listens nor touches the data root", { timeout: 90_000 }, async (t) => {
  const dataRoot = freshDataRoot("silent");
  const desktop = startDesktop(t, { args: ["--data-root", dataRoot], dataRoot });

  await delay(3_000);
  assert.equal(fs.existsSync(dataRoot), false, "no data directory before init");
  assert.deepEqual(desktop.frames, [], "no control frame before init");

  /* contract §2: no init within 10 s → the process gives up instead of booting */
  const exit = await desktop.waitForExit(SILENT_TIMEOUT_MS);
  assert.notEqual(exit.code, 0, "a missing init must not exit cleanly");
  assert.equal(desktop.frames.some((frame) => frame.type === "ready"), false);
  assert.equal(fs.existsSync(dataRoot), false, "still no data directory");
  assert.deepEqual(desktop.strayLines, []);
});

test("a duplicate init frame is a protocol error", { timeout: 120_000 }, async (t) => {
  const dataRoot = freshDataRoot("dupinit");
  const token = newToken();
  const desktop = startDesktop(t, { args: ["--data-root", dataRoot], dataRoot });
  desktop.send({ type: "init", protocol: 1, token });
  await desktop.waitForFrame((frame) => frame.type === "ready", "ready frame");

  desktop.send({ type: "init", protocol: 1, token });
  const fatalFrame = await desktop.waitForFrame((frame) => frame.type === "fatal", "fatal frame", 15_000);
  assert.equal(fatalFrame.code, "protocol_error");
  const exit = await desktop.waitForExit(15_000);
  assert.equal(exit.code, 1);
  assert.deepEqual(desktop.strayLines, []);
});

test("invalid init payloads are rejected without bootstrapping the data root", { timeout: 60_000 }, async (t) => {
  const cases = [
    { type: "init", protocol: 2, token: newToken() },
    { type: "init", protocol: 1, token: "A".repeat(64) },
    { type: "init", protocol: 1, token: "abc" },
    { type: "init", protocol: 1 },
  ];
  for (const [index, init] of cases.entries()) {
    const dataRoot = freshDataRoot(`badinit${index}`);
    const desktop = startDesktop(t, { args: ["--data-root", dataRoot], dataRoot });
    desktop.send(init);
    const exit = await desktop.waitForExit(30_000);
    assert.notEqual(exit.code, 0, `case ${JSON.stringify(init)} must exit non-zero`);
    assert.equal(desktop.frames.some((frame) => frame.type === "ready"), false);
    assert.equal(desktop.frames.find((frame) => frame.type === "fatal")?.code, "bad_init");
    assert.equal(fs.existsSync(dataRoot), false);
    assert.deepEqual(desktop.strayLines, []);
    await desktop.cleanup();
  }
});

test("bad arguments fail with bad_args and exit 2", { timeout: 60_000 }, async (t) => {
  const cases = [
    [],
    ["--data-root"],
    ["--data-root", "relative/path"],
    ["--data-root=relative/path"],
    ["--data-root", path.join(TEST_DATA_ROOT, "desktop-args"), "--port", "8720"],
  ];
  for (const args of cases) {
    const result = await runOnce(t, { entry: ENTRY, args });
    assert.equal(result.exit.code, 2, `${JSON.stringify(args)} must exit 2`);
    assert.equal(result.frames_ok, true, "stdout must carry control frames only");
    assert.equal(result.frames.find((frame) => frame.type === "fatal")?.code, "bad_args", JSON.stringify(args));
    assert.equal(result.frames.some((frame) => frame.type === "ready"), false);
    assert.ok(result.stderr.trim().length > 0, "bad args must be explained on stderr");
  }
  assert.equal(fs.existsSync(path.join(TEST_DATA_ROOT, "desktop-args")), false);
});

test("the CLI entry point is unaffected by the desktop entry", { timeout: 60_000 }, async (t) => {
  const help = await runOnce(t, { entry: CLI_ENTRY, args: ["--help"] });
  assert.equal(help.exit.code, 0);
  assert.match(help.stdout, /AgentFusion server/);
  assert.match(help.stdout, /--data-root/);

  const unknown = await runOnce(t, { entry: CLI_ENTRY, args: ["--nope"] });
  assert.equal(unknown.exit.code, 2);
  assert.match(unknown.stderr, /未知参数/);
});
