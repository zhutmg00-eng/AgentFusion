/**
 * In-app file preview: inline raw endpoint for binary task files, the
 * `task_file_save` source_path copy path, and the vendored preview modules
 * referenced by web/js/preview.js.
 */
import "./_helpers/env.mjs";
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import { test } from "node:test";
import { fileURLToPath } from "node:url";

import { startServer } from "../src/api/server.js";
import { taskFileTools } from "../src/harness/tools.js";
import { TEST_DATA_ROOT } from "./_helpers/env.mjs";

const ROOT = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "..");

function client(server) {
  return async (urlPath, method = "GET") => {
    const response = await fetch(server.url + urlPath, { method });
    return { status: response.status, headers: response.headers, response };
  };
}

function putBinaryFile(server, session, name, fileId, bytes, description = "") {
  const { abs, rel } = session.fileSpace.absPath(name);
  fs.mkdirSync(path.dirname(abs), { recursive: true });
  fs.writeFileSync(abs, bytes);
  server.app.store.upsertHarnessFile(session.session_id, {
    file_id: fileId,
    path: rel,
    description,
    tags: ["deliverable"],
    updated_at: new Date().toISOString(),
  });
  return fileId;
}

test("raw artifact endpoint serves binary task files inline with their real MIME type", { timeout: 20000 }, async (t) => {
  const server = await startServer({ host: "127.0.0.1", port: 0, skipGateway: true });
  t.after(() => server.close());
  const http = client(server);

  const blank = await fetch(server.url + "/api/sessions", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ session_id: "preview_raw", preset: "document", allow_empty: true }),
  });
  assert.equal(blank.status, 201);
  const session = server.app.harness.get("preview_raw");
  assert.ok(session);

  const pdfBytes = Buffer.from("%PDF-1.4\n1 0 obj\n<< /Type /Catalog >>\nendobj\n%%EOF\n", "latin1");
  const docxBytes = Buffer.concat([Buffer.from([0x50, 0x4b, 0x03, 0x04]), Buffer.from("word/document.xml")]);
  const pptxBytes = Buffer.concat([Buffer.from([0x50, 0x4b, 0x03, 0x04]), Buffer.from("ppt/presentation.xml")]);
  const xlsxBytes = Buffer.concat([Buffer.from([0x50, 0x4b, 0x03, 0x04]), Buffer.from("xl/workbook.xml")]);
  const pdfId = putBinaryFile(server, session, "报告.pdf", "aa000001", pdfBytes, "PDF 报告");
  const docxId = putBinaryFile(server, session, "report.docx", "aa000002", docxBytes, "Word 报告");
  const pptxId = putBinaryFile(server, session, "slides.pptx", "aa000003", pptxBytes, "PPT 汇报");
  const xlsxId = putBinaryFile(server, session, "metrics.xlsx", "aa000004", xlsxBytes, "Excel 指标");

  // The JSON preview endpoint keeps reporting binary files as binary with no text.
  const meta = await fetch(`${server.url}/api/sessions/preview_raw/files/${pdfId}`);
  assert.equal(meta.status, 200);
  const metaJson = await meta.json();
  assert.equal(metaJson.binary, true);
  assert.equal(metaJson.content, "");
  assert.equal(metaJson.name, "报告.pdf");
  assert.equal(metaJson.size, pdfBytes.length);

  const expectations = [
    [pdfId, "application/pdf", pdfBytes],
    [docxId, "application/vnd.openxmlformats-officedocument.wordprocessingml.document", docxBytes],
    [pptxId, "application/vnd.openxmlformats-officedocument.presentationml.presentation", pptxBytes],
    [xlsxId, "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet", xlsxBytes],
  ];
  for (const [fileId, mime, bytes] of expectations) {
    const res = await fetch(`${server.url}/api/sessions/preview_raw/artifacts/${fileId}/raw`);
    assert.equal(res.status, 200);
    assert.equal(res.headers.get("content-type"), mime);
    assert.equal(res.headers.get("content-disposition"), "inline");
    assert.equal(res.headers.get("x-content-type-options"), "nosniff");
    const body = Buffer.from(await res.arrayBuffer());
    assert.deepEqual(body, bytes, `raw bytes for ${fileId}`);
  }

  // The download route is unchanged: attachment disposition, octet-stream.
  const download = await fetch(`${server.url}/api/sessions/preview_raw/artifacts/${pdfId}/download`);
  assert.equal(download.status, 200);
  assert.equal(download.headers.get("content-type"), "application/octet-stream");
  assert.match(download.headers.get("content-disposition"), /^attachment;/);

  // Unknown ids and cross-session ids are 404.
  assert.equal((await http("/api/sessions/preview_raw/artifacts/deadbeef/raw")).status, 404);
  assert.equal((await http("/api/sessions/no-such-session/artifacts/aa000001/raw")).status, 404);
  const other = await fetch(server.url + "/api/sessions", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ session_id: "preview_other", preset: "document", allow_empty: true }),
  });
  assert.equal(other.status, 201);
  assert.equal((await http("/api/sessions/preview_other/artifacts/aa000001/raw")).status, 404);
});

test("task_file_save copies binary deliverables from the workspace via source_path", { timeout: 20000 }, async (t) => {
  const server = await startServer({ host: "127.0.0.1", port: 0, skipGateway: true });
  t.after(() => server.close());
  const blank = await fetch(server.url + "/api/sessions", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ session_id: "preview_save", preset: "document", allow_empty: true }),
  });
  assert.equal(blank.status, 201);
  const session = server.app.harness.get("preview_save");

  const workspace = path.join(TEST_DATA_ROOT, "preview-workspace");
  fs.mkdirSync(workspace, { recursive: true });
  const pptxBytes = Buffer.concat([Buffer.from([0x50, 0x4b, 0x03, 0x04]), Buffer.from("slides payload \u0000\u0001\u0002", "latin1")]);
  fs.writeFileSync(path.join(workspace, "deck.pptx"), pptxBytes);
  fs.writeFileSync(path.join(workspace, "notes.md"), "# 工作区笔记\n");
  const outside = path.join(TEST_DATA_ROOT, "outside-secret.pdf");
  fs.writeFileSync(outside, "%PDF-1.4 outside");

  const tools = taskFileTools({ fileSpace: session.fileSpace, allowWrite: true, workspaceRoot: workspace });
  const save = tools.find((tool) => tool.name === "task_file_save");
  assert.ok(save, "task_file_save is mounted");
  assert.deepEqual(Object.keys(save.parameters.properties).sort(), ["content", "deliver", "description", "name", "source_path", "tags"]);

  const rec = await save.execute("call-1", { name: "deck.pptx", source_path: "deck.pptx", description: "演示文稿" });
  assert.match(rec.content[0].text, /已保存：file_id=/);
  assert.equal(rec.details.path, "deck.pptx");
  const stored = fs.readFileSync(session.fileSpace.absPath("deck.pptx").abs);
  assert.deepEqual(stored, pptxBytes, "binary bytes are copied unchanged");
  const raw = await fetch(`${server.url}/api/sessions/preview_save/artifacts/${rec.details.file_id}/raw`);
  assert.equal(raw.status, 200);
  assert.equal(raw.headers.get("content-type"), "application/vnd.openxmlformats-officedocument.presentationml.presentation");
  assert.deepEqual(Buffer.from(await raw.arrayBuffer()), pptxBytes);

  // Relative and absolute paths inside the workspace both work.
  const rec2 = await save.execute("call-2", { name: "notes-copy.md", source_path: path.join(workspace, "notes.md") });
  assert.equal(rec2.details.path, "notes-copy.md");
  assert.equal(fs.readFileSync(session.fileSpace.absPath("notes-copy.md").abs, "utf8"), "# 工作区笔记\n");

  // Text saves with content still work, and neither content nor source_path is rejected outright.
  const rec3 = await save.execute("call-3", { name: "inline.md", content: "# 直接保存\n" });
  assert.equal(fs.readFileSync(session.fileSpace.absPath("inline.md").abs, "utf8"), "# 直接保存\n");
  await assert.rejects(() => save.execute("call-4", { name: "empty.md" }), /content is required/);

  // Paths outside the workspace are rejected, even with traversal or absolute paths.
  await assert.rejects(() => save.execute("call-5", { name: "leak.pdf", source_path: "../outside-secret.pdf" }), /工作区内/);
  await assert.rejects(() => save.execute("call-6", { name: "leak2.pdf", source_path: outside }), /工作区内/);
  await assert.rejects(() => save.execute("call-7", { name: "missing.pdf", source_path: "missing.pdf" }), /找不到源文件/);
  assert.ok(!fs.existsSync(session.fileSpace.absPath("leak.pdf").abs));
  assert.ok(!fs.existsSync(session.fileSpace.absPath("leak2.pdf").abs));
});

test("preview front-end ships lazy vendored parsers for md / pdf / docx / pptx / xlsx", () => {
  const preview = fs.readFileSync(path.join(ROOT, "web", "js", "preview.js"), "utf8");
  assert.match(preview, /export async function openFilePreview/);
  for (const kind of ["markdown", "pdf", "docx", "pptx", "sheet", "image", "audio", "video"]) {
    assert.ok(preview.includes(`"${kind}"`), `preview.js should handle ${kind}`);
  }
  const vendorFiles = [
    "web/vendor/pdfjs/pdf.min.mjs",
    "web/vendor/pdfjs/pdf.worker.min.mjs",
    "web/vendor/mammoth.browser.min.js",
    "web/vendor/pptx-preview.umd.js",
    "web/vendor/xlsx.full.min.js",
  ];
  for (const rel of vendorFiles) {
    const stat = fs.statSync(path.join(ROOT, rel));
    assert.ok(stat.size > 100_000, `${rel} should be a real vendored bundle`);
  }
  for (const dir of ["cmaps", "standard_fonts", "wasm"]) {
    assert.ok(fs.readdirSync(path.join(ROOT, "web", "vendor", "pdfjs", dir)).length > 0, `pdfjs ${dir} assets`);
  }
  const app = fs.readFileSync(path.join(ROOT, "web", "js", "app.js"), "utf8");
  assert.match(app, /openFilePreview\(\{ sessionId: s\.session_id, fileId \}\)/);
  const api = fs.readFileSync(path.join(ROOT, "web", "js", "api.js"), "utf8");
  assert.match(api, /artifactRawUrl/);
  const cells = serverHasInlinePreviewAsset();
  assert.equal(cells, true, "server exposes the raw preview route");
});

function serverHasInlinePreviewAsset() {
  const server = fs.readFileSync(path.join(ROOT, "src", "api", "server.js"), "utf8");
  return server.includes("sessionArtifactRaw") && server.includes('"Content-Disposition": "inline"');
}
