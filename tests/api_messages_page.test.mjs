/**
 * 千会话扩展性 — tasks 4 + 5 over HTTP: the fs/promises rewrite of the
 * preview/artifact/static paths (status codes, error bodies, size caps
 * unchanged) and the new backwards-pagination endpoint
 * GET /api/sessions/:id/messages?before=&limit= (pure addition).
 */
import "./_helpers/env.mjs";
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import { test } from "node:test";
import { startServer } from "../src/api/server.js";

function client(server) {
  return async (urlPath, method = "GET", body) => {
    const response = await fetch(server.url + urlPath, {
      method,
      ...(body !== undefined ? { headers: { "Content-Type": "application/json" }, body: JSON.stringify(body) } : {}),
    });
    let json = null;
    try { json = await response.json(); } catch { /* non-JSON */ }
    return { status: response.status, json, headers: response.headers, response };
  };
}

function installFakeRunner(server, result = {}) {
  const create = server.app.harness.create.bind(server.app.harness);
  server.app.harness.create = (input) => {
    const session = create(input);
    session.ensureRunner = () => ({
      engine: session.engine,
      run: async () => ({
        text: "答复内容",
        segments: ["答复内容"],
        usage: { input: 10, output: 5, cacheRead: 2, cacheWrite: 0 },
        ms: 12,
        model: "deepseek-flash",
        toolsUsed: [],
        toolCalls: [],
        ...result,
      }),
      dispose() {},
    });
    return session;
  };
}

test("GET /api/sessions/:id/messages pages history backwards; POST on the same path unchanged", { timeout: 30_000 }, async (t) => {
  const server = await startServer({ host: "127.0.0.1", port: 0, skipGateway: true });
  t.after(() => server.close());
  installFakeRunner(server);
  const http = client(server);

  const created = await http("/api/sessions", "POST", { session_id: "page-1", preset: "collaborate", prompt: "第一条" });
  assert.equal(created.status, 201);
  await server.app.harness.get("page-1").waitForIdle();
  for (const content of ["第二条", "第三条", "第四条", "第五条"]) {
    const res = await http("/api/sessions/page-1/messages", "POST", { content });
    assert.equal(res.status, 202);
    await server.app.harness.get("page-1").waitForIdle();
  }
  // 10 messages: 5 user + 5 assistant, seq 1..10.
  assert.equal(server.app.store.listHarnessMessages("page-1", { limit: 5000 }).length, 10);

  // Default page: everything, oldest-first, no cursor.
  const all = await http("/api/sessions/page-1/messages");
  assert.equal(all.status, 200);
  assert.equal(all.json.session_id, "page-1");
  assert.equal(all.json.limit, 200);
  assert.equal(all.json.before, null);
  assert.deepEqual(all.json.messages.map((m) => m.seq), [1, 2, 3, 4, 5, 6, 7, 8, 9, 10]);
  assert.equal(all.json.has_more, false);
  assert.equal(all.json.next_before, null);
  assert.equal(all.json.messages[0].speaker, "user");
  assert.equal(typeof all.json.messages[1].meta.usage.input, "number");

  // Newest-3 page.
  const tail = await http("/api/sessions/page-1/messages?limit=3");
  assert.deepEqual(tail.json.messages.map((m) => m.seq), [8, 9, 10]);
  assert.equal(tail.json.has_more, true);
  assert.equal(tail.json.next_before, 8);

  // One page below a cursor.
  const mid = await http("/api/sessions/page-1/messages?before=8&limit=3");
  assert.deepEqual(mid.json.messages.map((m) => m.seq), [5, 6, 7]);
  assert.equal(mid.json.has_more, true);
  assert.equal(mid.json.next_before, 5);

  // Tail page below a cursor: shorter than the limit, nothing older.
  const head = await http("/api/sessions/page-1/messages?before=5&limit=10");
  assert.deepEqual(head.json.messages.map((m) => m.seq), [1, 2, 3, 4]);
  assert.equal(head.json.has_more, false);
  assert.equal(head.json.next_before, null);

  // below the oldest seq → empty page.
  const empty = await http("/api/sessions/page-1/messages?before=1");
  assert.deepEqual(empty.json.messages, []);
  assert.equal(empty.json.has_more, false);

  // Validation + 404 + limit clamping.
  assert.equal((await http("/api/sessions/page-1/messages?before=abc")).status, 400);
  assert.equal((await http("/api/sessions/page-1/messages?limit=abc")).status, 400);
  assert.equal((await http("/api/sessions/no-such/messages")).status, 404);
  const capped = await http("/api/sessions/page-1/messages?limit=99999");
  assert.equal(capped.json.limit, 500, "limit is capped at 500");
  const tiny = await http("/api/sessions/page-1/messages?limit=0");
  assert.equal(tiny.json.limit, 1, "limit is clamped to at least 1");
  assert.deepEqual(tiny.json.messages.map((m) => m.seq), [10]);

  // The session list (cached summaries) reflects the paged session too.
  const list = await http("/api/sessions");
  const summary = list.json.sessions.find((item) => item.session_id === "page-1");
  assert.equal(summary.message_count, 10);
  assert.equal(summary.state, "ready");
});

test("fs/promises rewrite keeps preview / artifact / static behaviour identical", { timeout: 30_000 }, async (t) => {
  const server = await startServer({ host: "127.0.0.1", port: 0, skipGateway: true });
  t.after(() => server.close());
  const http = client(server);

  const created = await http("/api/sessions", "POST", { session_id: "fs-async", preset: "document", allow_empty: true });
  assert.equal(created.status, 201);
  const session = server.app.harness.get("fs-async");
  assert.ok(session);

  const putFile = (name, fileId, bytes) => {
    const { abs, rel } = session.fileSpace.absPath(name);
    fs.mkdirSync(path.dirname(abs), { recursive: true });
    fs.writeFileSync(abs, bytes);
    server.app.store.upsertHarnessFile("fs-async", { file_id: fileId, path: rel, description: "产物", tags: ["deliverable"] });
  };
  putFile("notes.md", "fsmd0001", Buffer.from("第一行\n第二行", "utf8"));
  putFile("big.txt", "fsbg0002", Buffer.from("x".repeat(250_000), "utf8"));
  putFile("img.png", "fsgn0003", Buffer.from([0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a]));

  // JSON preview: text content, truncation flag, binary detection.
  const md = await http("/api/sessions/fs-async/files/fsmd0001");
  assert.equal(md.status, 200);
  assert.equal(md.json.binary, false);
  assert.equal(md.json.content, "第一行\n第二行");
  assert.equal(md.json.truncated, false);
  const big = await http("/api/sessions/fs-async/files/fsbg0002");
  assert.equal(big.status, 200);
  assert.equal(big.json.truncated, true);
  assert.equal(big.json.content.length, 200_000, "preview capped at 200 KB");
  const png = await http("/api/sessions/fs-async/files/fsgn0003");
  assert.equal(png.status, 200);
  assert.equal(png.json.binary, true);
  assert.equal(png.json.content, "");

  // Missing ids and unknown sessions keep their 404s.
  assert.equal((await http("/api/sessions/fs-async/files/nope1234")).status, 404);
  assert.equal((await http("/api/sessions/no-such/files/fsmd0001")).status, 404);

  // Download + raw inline still stream the exact bytes.
  const download = await fetch(`${server.url}/api/sessions/fs-async/artifacts/fsgn0003/download`);
  assert.equal(download.status, 200);
  assert.equal(download.headers.get("content-type"), "application/octet-stream");
  assert.equal(Buffer.from(await download.arrayBuffer()).length, 6);
  const raw = await fetch(`${server.url}/api/sessions/fs-async/artifacts/fsgn0003/raw`);
  assert.equal(raw.status, 200);
  assert.equal(raw.headers.get("content-type"), "image/png");
  assert.equal((await http("/api/sessions/fs-async/artifacts/nope1234/download")).status, 404);

  // Static hosting (now async): index, favicon and 404s.
  const index = await fetch(`${server.url}/`);
  assert.equal(index.status, 200);
  assert.match(index.headers.get("content-type") || "", /text\/html/);
  const favicon = await fetch(`${server.url}/favicon.ico`);
  assert.equal(favicon.status, 200);
  assert.match(favicon.headers.get("content-type") || "", /image\//);
  assert.equal((await fetch(`${server.url}/static/no-such-file.js`)).status, 404);
  const traversal = await fetch(`${server.url}/static/..%2F..%2Fpackage.json`);
  assert.ok([400, 403, 404].includes(traversal.status), `traversal must not serve the file, got ${traversal.status}`);
});
