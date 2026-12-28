#!/usr/bin/env node
/**
 * Acceptance: drive a REAL single-harness task through the PACKAGED desktop app.
 *
 *   node tests/e2e_packaged.mjs [--port 8811] [--data-root D:\能力测试\temp\pkgdata]
 */
import { spawn, execSync } from "node:child_process";
import fs from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";
import { assertNotC, buildIsolatedChildEnvFromDirs } from "../src/cdrive_guard.js";

const HERE = path.dirname(fileURLToPath(import.meta.url));
const ROOT = path.resolve(HERE, "..");
const EXE = path.join(ROOT, "dist", "AgentFusion-win64", "AgentFusion.exe");
const args = process.argv.slice(2);
const val = (f, d) => {
  const i = args.indexOf(f);
  return i >= 0 ? args[i + 1] : d;
};
const PORT = Number(val("--port", 8811));
const DATA_ROOT = assertNotC(val("--data-root", "D:\\能力测试\\temp\\pkgdata"), "e2e_packaged data-root");
const BASE = `http://127.0.0.1:${PORT}`;

function log(...a) {
  console.log("[e2e-packaged]", ...a);
}

if (!fs.existsSync(EXE)) {
  console.error("missing exe:", EXE);
  process.exit(2);
}
fs.mkdirSync(DATA_ROOT, { recursive: true });

const env = buildIsolatedChildEnvFromDirs(
  {},
  DATA_ROOT,
  { FUSION_SINGLE_INSTANCE: "0", FUSION_PORT: String(PORT) },
  { isolateAppData: true, stripElectronRunAsNode: true },
);

const child = spawn(EXE, ["--port", String(PORT)], { env, detached: false, stdio: ["ignore", "pipe", "pipe"] });
const out = [];
child.stdout.on("data", (d) => out.push(d.toString()));
child.stderr.on("data", (d) => out.push(d.toString()));

async function waitHealth(timeout = 90000) {
  const t0 = Date.now();
  while (Date.now() - t0 < timeout) {
    try {
      const res = await fetch(`${BASE}/api/health`);
      if (res.ok) return await res.json();
    } catch {}
    await new Promise((r) => setTimeout(r, 400));
  }
  throw new Error("packaged app did not become healthy\n" + out.join("").slice(-2000));
}

const api = async (m, p, body) => {
  const res = await fetch(BASE + p, {
    method: m,
    headers: body ? { "Content-Type": "application/json" } : undefined,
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

function killTree() {
  try {
    execSync(`taskkill /PID ${child.pid} /T /F`, { stdio: "ignore" });
  } catch {}
}

try {
  const t0 = Date.now();
  const health = await waitHealth();
  log("health ok in", Date.now() - t0, "ms:", JSON.stringify(health).slice(0, 160));
  log("kernel:", health.kernel, "model:", health.model, "version:", health.version);

  // SSE stream stays open to confirm real-time events arrive for the session.
  const seenTopics = new Set();
  let sessionId = "";
  const streamAbort = new AbortController();
  (async () => {
    try {
      const res = await fetch(`${BASE}/api/events`, { signal: streamAbort.signal });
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
} catch (err) {
  log("ERROR:", err?.stack || err);
  process.exitCode = 1;
} finally {
  killTree();
  await new Promise((r) => setTimeout(r, 1200));
}
