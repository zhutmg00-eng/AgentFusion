#!/usr/bin/env node
// Exercise the packaged desktop service through the same control channel as Go.
// --smoke runs offline. Without it this test sends a real model request.
import { spawn } from "node:child_process";
import { once } from "node:events";
import { createInterface } from "node:readline";
import { randomBytes } from "node:crypto";
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";
import { assertNotC, buildIsolatedChildEnvFromDirs } from "../src/cdrive_guard.js";

const HERE = path.dirname(fileURLToPath(import.meta.url));
const ROOT = path.resolve(HERE, "..");
const app = path.join(ROOT, "dist", "AgentFusion-win64");
const smoke = process.argv.includes("--smoke");
const temp = assertNotC(path.join(ROOT, "temp"), "test temp");
fs.mkdirSync(temp, { recursive: true });
const arg = process.argv.indexOf("--data-root");
const DATA_ROOT = !smoke && arg >= 0 ? assertNotC(path.resolve(process.argv[arg + 1]), "test data")
  : fs.mkdtempSync(path.join(temp, "packaged-"));
const token = randomBytes(32).toString("hex");
const headers = { Authorization: "Bearer " + token };
const log = (...args) => console.log("[e2e-packaged]", ...args);
assert.ok(fs.existsSync(path.join(app, "AgentFusion.exe")), "Run npm run build first");
const env = buildIsolatedChildEnvFromDirs({}, DATA_ROOT, smoke ? { FUSION_GATEWAY: "http://127.0.0.1:1/v1" } : {}, { isolateAppData: true });
const child = spawn(path.join(app, "node/node.exe"), ["src/desktop/entry.js", "--data-root", DATA_ROOT], {
  cwd: app, env, windowsHide: true, stdio: ["pipe", "pipe", "inherit"],
});
const frames = createInterface({ input: child.stdout });
const closed = once(child, "close");
const timeout = setTimeout(() => child.kill(), 30000);
let BASE;
const api = async (m, p, body) => {
  const res = await fetch(BASE + p, {
    method: m,
    headers: body ? { ...headers, "Content-Type": "application/json" } : headers,
    body: body ? JSON.stringify(body) : undefined,
  });
  const text = await res.text();
  if (!res.ok) throw new Error(`${m} ${p} -> ${res.status} ${text.slice(0, 300)}`);
  try {
    return JSON.parse(text);
  } catch {
    return text;
  }
};

try {
  const readyLine = once(frames, "line");
  child.stdin.write(JSON.stringify({ type: "init", protocol: 1, token }) + "\n");
  const first = await Promise.race([readyLine, closed]);
  const ready = JSON.parse(first[0]);
  assert.equal(ready?.type, "ready");
  assert.equal(ready.pid, child.pid);
  BASE = "http://127.0.0.1:" + ready.port;
  const health = await api("GET", "/api/health");
  assert.equal(health.status, "ok");
  assert.equal(health.errors, undefined);
  assert.equal(health.data_root, DATA_ROOT);
  assert.equal((await fetch(BASE + "/api/health")).status, 401);
  for (const route of ["/", "/static/app.js"]) assert.equal((await fetch(BASE + route, { headers })).status, 404);
  clearTimeout(timeout);
  if (!smoke) await runTask();
} finally {
  clearTimeout(timeout);
  if (child.stdin.writable) child.stdin.end(JSON.stringify({ type: "shutdown" }) + "\n");
  const stop = setTimeout(() => child.kill(), 8000);
  const [code] = await closed;
  clearTimeout(stop);
  assert.equal(code, 0);
}
if (smoke) log("PASS packaged desktop service");

async function runTask() {
  // SSE stream stays open to confirm real-time events arrive for the session.
  const seenTopics = new Set();
  let sessionId = "";
  const streamAbort = new AbortController();
  (async () => {
    try {
      const res = await fetch(`${BASE}/api/events`, { headers, signal: streamAbort.signal });
      const reader = res.body.getReader();
      const dec = new TextDecoder();
      let buf = "";
      while (true) {
        const { value, done: fin } = await reader.read();
        if (fin) break;
        buf += dec.decode(value, { stream: true });
        const frames = buf.split("\n\n");
        buf = frames.pop() || "";
        for (const f of frames) {
          const m = f.match(/^data:\s*(.*)$/m);
          if (!m) continue;
          try {
            const e = JSON.parse(m[1]);
            if (sessionId && String(e.topic).startsWith(`session.${sessionId}.`)) seenTopics.add(e.topic);
          } catch {}
        }
      }
    } catch {}
  })();

  const created = await api("POST", "/api/sessions", {
    preset: "collaborate",
    prompt: "用一句话介绍打包版 AgentFusion（30 字内），再用 task_file_save 保存为 note.md 并给出 file_id。",
  });
  sessionId = created.session_id;
  log("session:", sessionId, "preset:", created.preset, "state:", created.state);

  const waitStart = Date.now();
  const TIMEOUT_MS = Number(process.env.E2E_TIMEOUT_MS || 480000);
  let snap = created;
  while (["queued", "running"].includes(snap.state) && Date.now() - waitStart < TIMEOUT_MS) {
    await new Promise((r) => setTimeout(r, 1000));
    snap = await api("GET", `/api/sessions/${sessionId}`);
  }
  streamAbort.abort();
  log("finished:", snap.state, "elapsed", Math.round((Date.now() - waitStart) / 1000) + "s", "error:", snap.error || "none");

  const files = await api("GET", `/api/sessions/${sessionId}/files`);
  const list = snap.messages || [];
  log("messages:", list.length, "subruns:", (snap.subruns || []).length);
  for (const m of list) log(`  [${m.speaker}]`, String(m.content).replace(/\s+/g, " ").slice(0, 120));
  log("files:", JSON.stringify((files.files || []).map((f) => ({ id: f.file_id, path: f.path }))));
  log("sse topics:", [...seenTopics].sort().join(", "));

  const assistant = list.filter((m) => m.speaker === "assistant");
  const ok = snap.state === "ready" && assistant.length >= 1 && String(assistant.at(-1).content || "").trim().length > 0;
  log(ok ? "RESULT: PASS" : "RESULT: FAIL");
  process.exitCode = ok ? 0 : 1;
}
