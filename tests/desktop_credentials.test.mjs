/**
 * Desktop credential bridge (docs/DESKTOP_PROTOCOL.md §8, Node side).
 *
 * Two layers:
 *   1. unit tests of `src/desktop/credentials.js` against a scripted `send()`;
 *   2. an end-to-end run of the real `src/desktop/entry.js` where the test
 *      plays the Go host: it answers `crypto_request` frames with a fixed
 *      reversible transform and then drives `PUT /api/settings` / `GET
 *      /api/settings` with the bearer token to prove the provider key is
 *      persisted in `os` mode and never hits the disk in plaintext.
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
  CRYPTO_REQUEST_TYPE,
  CRYPTO_RESPONSE_TYPE,
  DEFAULT_CRYPTO_TIMEOUT_MS,
  MAX_CRYPTO_BYTES,
  createCryptoBridge,
} from "../src/desktop/credentials.js";

const REPO_ROOT = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "..");
const ENTRY = path.join(REPO_ROOT, "src", "desktop", "entry.js");

/** Booting the workspace (store, skills, hooks, harness) takes a few seconds. */
const BOOT_TIMEOUT_MS = 60_000;

let rootSeq = 0;

function freshDataRoot(label) {
  rootSeq += 1;
  return path.join(TEST_DATA_ROOT, `credentials-${label}-${rootSeq}`);
}

function newToken() {
  return crypto.randomBytes(32).toString("hex");
}

const b64 = (text) => Buffer.from(text, "utf8").toString("base64");
const unb64 = (data) => Buffer.from(data, "base64").toString("utf8");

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

/** The host's stand-in for DPAPI: reverse the bytes, then base64. Invertible. */
function protect(bytes) {
  return Buffer.from([...bytes].reverse()).toString("base64");
}

function unprotect(text) {
  return Buffer.from([...Buffer.from(text, "base64")].reverse());
}

/* ------------------------------------------------------------------ unit */

test("crypto bridge: request frames, id order and response decoding", async () => {
  const sent = [];
  const bridge = createCryptoBridge({ send: (frame) => sent.push(frame) });

  const pendingEncrypt = bridge.providerCrypto.encrypt("秘密-value");
  const pendingDecrypt = bridge.providerCrypto.decrypt("QUJD");

  /* §8: type/id/op/data with a base64 payload, ids starting at 1 */
  assert.equal(sent.length, 2);
  assert.deepEqual(Object.keys(sent[0]).sort(), ["data", "id", "op", "type"]);
  assert.equal(sent[0].type, CRYPTO_REQUEST_TYPE);
  assert.equal(sent[0].id, 1);
  assert.equal(sent[0].op, "encrypt");
  assert.equal(sent[0].data, b64("秘密-value"));
  assert.equal(sent[1].type, CRYPTO_REQUEST_TYPE);
  assert.equal(sent[1].id, 2);
  assert.equal(sent[1].op, "decrypt");
  assert.equal(sent[1].data, "QUJD");
  assert.equal(bridge.pending, 2);

  /* responses are matched by id, in any order */
  assert.equal(bridge.handleFrame({ type: CRYPTO_RESPONSE_TYPE, id: 2, ok: true, data: b64("明文") }), true);
  assert.equal(await pendingDecrypt, "明文");
  assert.equal(bridge.handleFrame({ type: CRYPTO_RESPONSE_TYPE, id: 1, ok: true, data: "c2VhbGVk" }), true);
  assert.equal(await pendingEncrypt, "c2VhbGVk", "the raw response data string is what the vault stores");
  assert.equal(bridge.pending, 0);

  /* the id counter keeps increasing across requests */
  const third = bridge.providerCrypto.encrypt("x");
  assert.equal(sent[2].id, 3);
  bridge.handleFrame({ type: CRYPTO_RESPONSE_TYPE, id: 3, ok: true, data: "eA==" });
  assert.equal(await third, "eA==");
});

test("crypto bridge: concurrent requests pair out of order", async () => {
  const sent = [];
  const bridge = createCryptoBridge({ send: (frame) => sent.push(frame) });

  const a = bridge.providerCrypto.encrypt("a");
  const b = bridge.providerCrypto.encrypt("b");
  const c = bridge.providerCrypto.decrypt("Yw==");
  assert.deepEqual(sent.map((frame) => frame.id), [1, 2, 3]);

  bridge.handleFrame({ type: CRYPTO_RESPONSE_TYPE, id: 3, ok: true, data: b64("C") });
  bridge.handleFrame({ type: CRYPTO_RESPONSE_TYPE, id: 1, ok: true, data: "AAA" });
  bridge.handleFrame({ type: CRYPTO_RESPONSE_TYPE, id: 2, ok: true, data: "BBB" });

  assert.deepEqual(await Promise.all([a, b, c]), ["AAA", "BBB", "C"]);
  assert.equal(bridge.pending, 0);
});

test("crypto bridge: error responses reject without leaking payloads", async () => {
  const secret = "sk-test-do-not-leak";
  const sent = [];
  const bridge = createCryptoBridge({ send: (frame) => sent.push(frame) });

  for (const code of ["unavailable", "invalid", "failed"]) {
    const promise = bridge.providerCrypto.encrypt(secret);
    const id = sent.at(-1).id;
    bridge.handleFrame({ type: CRYPTO_RESPONSE_TYPE, id, ok: false, error: code });
    await assert.rejects(promise, (err) => {
      assert.equal(err instanceof Error, true);
      assert.match(err.message, new RegExp(code));
      assert.equal(err.message.includes(secret), false, "the error must not carry the plaintext");
      assert.equal(err.message.includes(b64(secret)), false, "the error must not carry the ciphertext");
      return true;
    });
  }
  /* a malformed/unknown error code still rejects as invalid */
  const unknown = bridge.providerCrypto.decrypt("QUJD");
  bridge.handleFrame({ type: CRYPTO_RESPONSE_TYPE, id: sent.at(-1).id, ok: false, error: "wat" });
  await assert.rejects(unknown, /invalid/);

  /* ok:true without a data string is a failure, not an empty credential */
  const empty = bridge.providerCrypto.encrypt("x");
  bridge.handleFrame({ type: CRYPTO_RESPONSE_TYPE, id: sent.at(-1).id, ok: true, data: "" });
  await assert.rejects(empty, /empty ciphertext/);
  assert.equal(bridge.pending, 0);
});

test("crypto bridge: a silent host times out and the pending slot is cleared", async (t) => {
  // The real deadline is unreferenced: only an active desktop host owns process lifetime.
  t.mock.timers.enable({ apis: ["setTimeout"] });
  const bridge = createCryptoBridge({ send: () => {}, timeoutMs: 60 });
  const promise = bridge.providerCrypto.encrypt("sk-test-timeout");
  assert.equal(bridge.pending, 1);
  const rejected = assert.rejects(promise, (err) => {
    assert.match(err.message, /timed out/);
    assert.equal(err.message.includes("sk-test-timeout"), false);
    return true;
  });
  t.mock.timers.tick(59);
  assert.equal(bridge.pending, 1, "not before the configured deadline");
  t.mock.timers.tick(1);
  await rejected;
  assert.equal(bridge.pending, 0, "the timed out request must be dropped");

  /* a late response for the timed out id is ignored, not thrown */
  assert.equal(bridge.handleFrame({ type: CRYPTO_RESPONSE_TYPE, id: 1, ok: true, data: "AAA" }), true);

  /* and the bridge keeps working afterwards */
  const sent = [];
  const next = createCryptoBridge({ send: (frame) => sent.push(frame), timeoutMs: 60 });
  const ok = next.providerCrypto.decrypt("QUJD");
  next.handleFrame({ type: CRYPTO_RESPONSE_TYPE, id: 1, ok: true, data: b64("回") });
  assert.equal(await ok, "回");
});

test("crypto bridge: dispose fails in-flight and later requests", async () => {
  const sent = [];
  const bridge = createCryptoBridge({ send: (frame) => sent.push(frame) });

  const inflight = bridge.providerCrypto.encrypt("sk-test-dispose");
  const decrypting = bridge.providerCrypto.decrypt("QUJD");
  assert.equal(bridge.pending, 2);

  bridge.dispose(new Error("desktop entry shutting down"));
  await assert.rejects(inflight, /shutting down/);
  await assert.rejects(decrypting, /shutting down/);
  assert.equal(bridge.pending, 0, "dispose must clear every pending request");

  await assert.rejects(bridge.providerCrypto.encrypt("late"), /shutting down/);
  assert.equal(sent.length, 2, "a disposed bridge sends nothing");
  /* a response arriving after dispose is consumed but harmless */
  assert.equal(bridge.handleFrame({ type: CRYPTO_RESPONSE_TYPE, id: 1, ok: true, data: "AAA" }), true);

  /* dispose without an argument still rejects with an Error */
  const quiet = createCryptoBridge({ send: () => {} });
  const orphan = quiet.providerCrypto.encrypt("x");
  quiet.dispose();
  await assert.rejects(orphan, /disposed/);
});

test("crypto bridge: only crypto_response frames are handled, unknown frames are ignored", async () => {
  const bridge = createCryptoBridge({ send: () => {} });
  for (const frame of [
    { type: "ready", protocol: 1, port: 5000 },
    { type: "shutdown" },
    { type: "crypto_request", id: 1, op: "encrypt", data: "AAA" },
    { type: "unknown" },
    {},
    null,
    undefined,
    "crypto_response",
  ]) {
    assert.equal(bridge.handleFrame(frame), false, `frame ${JSON.stringify(frame)} must be ignored`);
  }
  /* a crypto_response for an unknown id is consumed and dropped */
  assert.equal(bridge.handleFrame({ type: CRYPTO_RESPONSE_TYPE, id: 42, ok: true, data: "AAA" }), true);
  assert.equal(bridge.handleFrame({ type: CRYPTO_RESPONSE_TYPE, id: "1", ok: true, data: "AAA" }), true);
  assert.equal(bridge.pending, 0);
});

test("crypto bridge: payloads above 64 KiB are refused before they reach the host", async () => {
  const sent = [];
  const bridge = createCryptoBridge({ send: (frame) => sent.push(frame) });
  await assert.rejects(bridge.providerCrypto.encrypt("x".repeat(MAX_CRYPTO_BYTES + 1)), /exceeds/);
  await assert.rejects(bridge.providerCrypto.decrypt("A".repeat(MAX_CRYPTO_BYTES * 2)), /exceeds/);
  assert.deepEqual(sent, [], "an oversized credential must never be sent");

  /* non-string input is a programming error, not a silent plaintext fallback */
  await assert.rejects(bridge.providerCrypto.encrypt(42), /requires a string/);
  await assert.rejects(bridge.providerCrypto.decrypt(""), /no stored credential/);
  assert.equal(DEFAULT_CRYPTO_TIMEOUT_MS, 5_000);
});

/* ------------------------------------------------------------ integration */

function startDesktop(t, { dataRoot }) {
  const child = spawn(process.execPath, [ENTRY, "--data-root", dataRoot], {
    cwd: REPO_ROOT,
    env: { ...process.env, FUSION_DATA_ROOT: dataRoot, FUSION_VERBOSE: "0" },
    stdio: ["pipe", "pipe", "pipe"],
  });
  const frames = [];
  const strayLines = [];
  const stderrLines = [];
  const waiters = new Set();
  child.stdin.on("error", () => {
    /* the child may exit mid-write — assertions below catch it */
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
    waitForFrame(predicate, what, timeoutMs = BOOT_TIMEOUT_MS) {
      const seen = frames.find(predicate);
      if (seen) return Promise.resolve(seen);
      return new Promise((resolve, reject) => {
        const timer = setTimeout(() => {
          waiters.delete(onFrame);
          reject(
            new Error(
              `timed out waiting for ${what}; frames=${JSON.stringify(frames)}; stderr:\n${stderrLines.join("\n")}`,
            ),
          );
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
    /** Register a listener for every control frame (already seen and future). */
    listen(listener) {
      for (const frame of [...frames]) listener(frame);
      waiters.add(listener);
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

/** Plain HTTP request that never retries and never follows redirects. */
function request(url, { method = "GET", headers = {}, body } = {}) {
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
    if (body !== undefined) req.write(body);
    req.end();
  });
}

/** Every byte of every file under `dir`, concatenated as latin1 (byte safe). */
function readTreeBytes(dir) {
  const out = [];
  const walk = (current) => {
    for (const entry of fs.readdirSync(current, { withFileTypes: true })) {
      const full = path.join(current, entry.name);
      if (entry.isDirectory()) walk(full);
      else if (entry.isFile()) out.push(fs.readFileSync(full).toString("latin1"));
    }
  };
  if (fs.existsSync(dir)) walk(dir);
  return out.join("\n");
}

/** Loopback route so the provider settings stay valid without any network use. */
const PROVIDER_ROUTE = { provider: "custom", gateway_url: "http://127.0.0.1:3425/v1" };

test(
  "the desktop entry routes provider credentials through the host (DPAPI bridge)",
  { timeout: 180_000 },
  async (t) => {
    const dataRoot = freshDataRoot("bridge");
    const token = newToken();
    const secret = "sk-test-desktop-bridge-0001";
    const desktop = startDesktop(t, { dataRoot });
    desktop.send({ type: "init", protocol: 1, token });
    const ready = await desktop.waitForFrame((frame) => frame.type === "ready", "ready frame");

    const base = `http://127.0.0.1:${ready.port}`;
    const auth = { Authorization: `Bearer ${token}`, "Content-Type": "application/json" };

    /* --- the test plays the Go host: answer every crypto_request --- */
    const answered = new Set();
    desktop.listen((frame) => {
      if (frame.type !== CRYPTO_REQUEST_TYPE) return;
      if (answered.has(frame.id)) return;
      answered.add(frame.id);
      try {
        const payload = Buffer.from(String(frame.data ?? ""), "base64");
        const out = frame.op === "encrypt" ? protect(payload) : unprotect(payload);
        desktop.send({ type: CRYPTO_RESPONSE_TYPE, id: frame.id, ok: true, data: out });
      } catch {
        desktop.send({ type: CRYPTO_RESPONSE_TYPE, id: frame.id, ok: false, error: "failed" });
      }
    });

    /* --- E05: store the API key; the vault must protect it via the bridge --- */
    const put = await request(`${base}/api/settings`, {
      method: "PUT",
      headers: auth,
      body: JSON.stringify({ ...PROVIDER_ROUTE, api_key: secret }),
    });
    assert.equal(put.status, 200, `PUT /api/settings failed: ${put.body}`);
    const saved = JSON.parse(put.body);
    assert.equal(saved.api_key_configured, true, "the key must be live");
    assert.equal(saved.credential_persistence, "os", "the credential must be stored OS-protected");
    /* the response never echoes the key back */
    assert.equal(put.body.includes(secret), false);

    /* §8: crypto_request frames really went out, with sequential ids */
    const requests = desktop.frames.filter((frame) => frame.type === CRYPTO_REQUEST_TYPE);
    assert.ok(requests.length >= 1, "the vault must have asked the host to protect the key");
    assert.deepEqual(
      requests.map((frame) => frame.id),
      requests.map((_, index) => index + 1),
      "ids start at 1 and increase by one",
    );
    for (const frame of requests) {
      assert.deepEqual(Object.keys(frame).sort(), ["data", "id", "op", "type"], "§8 request field set");
      assert.ok(["encrypt", "decrypt"].includes(frame.op), `unexpected op ${frame.op}`);
      assert.equal(typeof frame.data, "string");
      assert.equal(frame.data.includes(secret), false, "the plaintext must never travel as-is");
    }
    assert.equal(requests[0].op, "encrypt", "storing a key starts with an encrypt request");
    assert.equal(requests[0].data, b64(JSON.stringify({ id: JSON.stringify(["custom", PROVIDER_ROUTE.gateway_url]), key: secret })));

    /* --- GET /api/settings reports the persisted credential --- */
    const got = await request(`${base}/api/settings`, { headers: auth });
    assert.equal(got.status, 200);
    const view = JSON.parse(got.body);
    assert.equal(view.api_key_configured, true);
    assert.equal(view.credential_persistence, "os");
    assert.equal(got.body.includes(secret), false, "settings view must not echo the key");

    /* --- nothing under the data root holds the plaintext key --- */
    const blob = readTreeBytes(dataRoot);
    assert.ok(blob.length > 0, "the data root must contain the store");
    assert.equal(blob.includes(secret), false, "no file under the data root may contain the plaintext key");
    assert.equal(blob.includes(b64(secret)), false, "nor the trivially base64 encoded key");

    /* --- stdout stayed pure NDJSON for the whole exchange --- */
    assert.deepEqual(desktop.strayLines, [], "stdout must only carry control frames");

    /* --- shutdown still works with the bridge in place --- */
    desktop.send({ type: "shutdown" });
    const stopped = await desktop.waitForFrame((frame) => frame.type === "stopped", "stopped frame", 20_000);
    assert.deepEqual(stopped, { type: "stopped", code: 0 });
    const exit = await desktop.waitForExit(20_000);
    assert.equal(exit.code, 0);
    assert.deepEqual(desktop.strayLines, []);
  },
);

test(
  "a silent host makes the vault fall back to session-only storage without plaintext",
  { timeout: 180_000 },
  async (t) => {
    const dataRoot = freshDataRoot("silent");
    const token = newToken();
    const secret = "sk-test-no-host-crypto";
    const desktop = startDesktop(t, { dataRoot });
    desktop.send({ type: "init", protocol: 1, token });
    const ready = await desktop.waitForFrame((frame) => frame.type === "ready", "ready frame");

    const base = `http://127.0.0.1:${ready.port}`;
    const auth = { Authorization: `Bearer ${token}`, "Content-Type": "application/json" };

    /* No crypto_response is ever sent: the bridge must time out (5 s) and the
       vault must degrade to session-only storage. */
    const put = await request(`${base}/api/settings`, {
      method: "PUT",
      headers: auth,
      body: JSON.stringify({ ...PROVIDER_ROUTE, api_key: secret }),
    });
    assert.equal(put.status, 200, `PUT /api/settings failed: ${put.body}`);
    const saved = JSON.parse(put.body);
    assert.equal(saved.api_key_configured, true, "the key stays usable for this session");
    assert.equal(saved.credential_persistence, "session", "no host crypto → session-only");

    /* the request really was attempted */
    assert.equal(
      desktop.frames.some((frame) => frame.type === CRYPTO_REQUEST_TYPE),
      true,
      "a crypto_request must have been sent",
    );
    /* and nothing was written to disk in plaintext */
    const blob = readTreeBytes(dataRoot);
    assert.equal(blob.includes(secret), false, "no plaintext fallback on disk");

    /* a later GET still reports session-only persistence */
    const view = JSON.parse((await request(`${base}/api/settings`, { headers: auth })).body);
    assert.equal(view.credential_persistence, "session");
    assert.equal(view.api_key_configured, true);

    /* shutdown must not hang on the abandoned request */
    desktop.send({ type: "shutdown" });
    const stopped = await desktop.waitForFrame((frame) => frame.type === "stopped", "stopped frame", 20_000);
    assert.equal(stopped.code, 0);
    const exit = await desktop.waitForExit(20_000);
    assert.equal(exit.code, 0);
    assert.deepEqual(desktop.strayLines, []);
  },
);
