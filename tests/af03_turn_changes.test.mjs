import "./_helpers/env.mjs";
import assert from "node:assert/strict";
import fs from "node:fs";
import http from "node:http";
import path from "node:path";
import { test } from "node:test";
import { DATA_ROOT } from "../src/config.js";
import { startServer } from "../src/api/server.js";
import { TurnChangeTracker, computeLineDiff, MAX_DIFF_BYTES } from "../src/harness/turn_changes.js";
import { ToolRegistry } from "../src/kernel/tools/registry.js";
import { ToolExecutor } from "../src/kernel/tools/executor.js";
import { createEditTool } from "../src/kernel/tools/builtins/edit.js";
import { createWriteTool } from "../src/kernel/tools/builtins/write.js";

function apiClient(server) {
  return async (urlPath, method = "GET", body) => {
    const response = await fetch(server.url + urlPath, {
      method,
      ...(body !== undefined ? { headers: { "Content-Type": "application/json" }, body: JSON.stringify(body) } : {}),
    });
    let json = null;
    try { json = await response.json(); } catch { /* non-JSON */ }
    return { status: response.status, json };
  };
}

test("AF03 unit: isolates pre-existing user uncommitted edits, separates terminal/external changes, marks binary/huge/incomplete and never falsely reports no_changes", async () => {
  const dir = path.join(DATA_ROOT, "workspaces", "af03-unit-nongit");
  fs.mkdirSync(dir, { recursive: true });

  // File already has uncommitted user edit on line 2 BEFORE the turn begins
  const targetFile = path.join(dir, "app.js");
  const preTurnText = [
    "line 1: header",
    "line 2: USER_PREEXISTING_UNCOMMITTED_EDIT",
    "line 3: keep",
    "line 4: keep",
    "line 5: old_button_visible = true",
    "line 6: footer",
  ].join("\n") + "\n";
  fs.writeFileSync(targetFile, preTurnText, "utf8");

  // Pre-existing file to be modified externally (not via edit/write)
  const extTarget = path.join(dir, "external.txt");
  fs.writeFileSync(extTarget, "before external\n", "utf8");

  // Binary and huge files to test explicit annotations
  const binFile = path.join(dir, "icon.bin");
  fs.writeFileSync(binFile, Buffer.from([0x89, 0x50, 0x00, 0x01, 0x02]));

  const tracker = new TurnChangeTracker({
    sessionId: "s-unit",
    turnId: "t-1",
    projectRoot: dir,
  }).begin();

  const registry = new ToolRegistry();
  registry.register(createEditTool(dir));
  registry.register(createWriteTool(dir));
  const executor = new ToolExecutor({
    registry,
    hooks: {
      onBeforeFileWrite: (info) => tracker.beforeControlledWrite(info),
      onAfterFileWrite: (info) => tracker.afterControlledWrite(info),
    },
  });

  // Agent edits ONLY line 5 via builtin edit tool
  const editRes = await executor.execute({
    name: "edit",
    args: {
      path: "app.js",
      oldText: "line 5: old_button_visible = true",
      newText: "line 5: old_button_visible = false",
    },
    context: { cwd: dir },
  });
  assert.equal(editRes.isError, false);

  // Agent creates a new file via builtin write tool
  const writeRes = await executor.execute({
    name: "write",
    args: { path: "notes/added.txt", content: "hello\nworld\n" },
    context: { cwd: dir },
  });
  assert.equal(writeRes.isError, false);

  // Agent writes an oversized file (> MAX_DIFF_BYTES) via builtin write tool
  const hugeContent = "A".repeat(MAX_DIFF_BYTES + 1024);
  const hugeRes = await executor.execute({
    name: "write",
    args: { path: "huge.txt", content: hugeContent },
    context: { cwd: dir },
  });
  assert.equal(hugeRes.isError, false);

  // Simulate terminal/external changes outside edit/write
  tracker.noteUncontrolledTool("powershell");
  fs.writeFileSync(extTarget, "changed by external shell\n", "utf8");
  fs.writeFileSync(path.join(dir, "shell-created.bin"), Buffer.from([0x00, 0xff, 0x10, 0x20]));

  const report = tracker.finalize({ turnStatus: "completed" });
  assert.equal(report.is_git, false, "works cleanly in non-git directory");
  assert.equal(report.summary_state, "has_changes");
  assert.equal(report.capture_status, "complete");

  // 1) Controlled edit on app.js must include ONLY line 5, NOT line 2 user edit
  const appEntry = report.entries.find((e) => e.path === "app.js" && e.attribution === "controlled");
  assert.ok(appEntry);
  assert.equal(appEntry.change_type, "modified");
  assert.equal(appEntry.additions, 1);
  assert.equal(appEntry.deletions, 1);
  const diffLines = appEntry.hunks.flatMap((h) => h.lines);
  const changedLines = diffLines.filter((l) => l.type === "add" || l.type === "del");
  assert.equal(changedLines.length, 2);
  assert.equal(changedLines[0].type, "del");
  assert.equal(changedLines[0].old_line, 5);
  assert.equal(changedLines[1].type, "add");
  assert.equal(changedLines[1].new_line, 5);
  assert.equal(changedLines.some((l) => l.text.includes("USER_PREEXISTING_UNCOMMITTED_EDIT")), false);

  // 2) Controlled added file
  const addedEntry = report.entries.find((e) => e.path === "notes/added.txt" && e.attribution === "controlled");
  assert.ok(addedEntry);
  assert.equal(addedEntry.change_type, "added");
  assert.equal(addedEntry.additions, 2);

  // 3) Huge file is listed with explicit too_large annotation
  const hugeEntry = report.entries.find((e) => e.path === "huge.txt");
  assert.ok(hugeEntry);
  assert.equal(hugeEntry.too_large, true);
  assert.equal(hugeEntry.diff_status, "too_large");
  assert.ok(hugeEntry.status_note.includes("超大文件"));

  // 4) Terminal/external changes are separated as "归属待确认"
  const extEntry = report.entries.find((e) => e.path === "external.txt");
  assert.ok(extEntry);
  assert.equal(extEntry.attribution, "unattributed");
  assert.equal(extEntry.attribution_label, "归属待确认");

  const binEntry = report.entries.find((e) => e.path === "shell-created.bin");
  assert.ok(binEntry);
  assert.equal(binEntry.attribution, "unattributed");
  assert.equal(binEntry.binary, true);
  assert.equal(binEntry.diff_status, "binary");

  // 5) Anti-false-negative: incomplete capture with 0 detected changes MUST NOT report "no_changes"
  const truncatedTracker = new TurnChangeTracker({
    sessionId: "s-trunc",
    turnId: "t-trunc",
    projectRoot: dir,
    maxInventoryEntries: 2, // force truncation
  }).begin();
  const truncReport = truncatedTracker.finalize({ turnStatus: "completed" });
  assert.equal(truncReport.capture_status, "partial");
  assert.equal(truncReport.summary_state, "incomplete", "must NEVER falsely report no_changes when truncated");
  assert.ok(truncReport.warnings.length > 0);
});

test("AF03 e2e: real kernel turn in Git repo isolates user edits and preserves changes even when turn fails or stops", async (t) => {
  const gitProj = path.join(DATA_ROOT, "workspaces", "af03-git-proj");
  fs.mkdirSync(path.join(gitProj, ".git"), { recursive: true });
  fs.writeFileSync(path.join(gitProj, ".git", "HEAD"), "ref: refs/heads/main\n", "utf8");
  const target = path.join(gitProj, "widget.go");
  fs.writeFileSync(target, [
    "package views",
    "// USER_LOCAL_EDIT_BEFORE_TURN",
    "func render() {",
    "\tshowRow := true",
    "}",
  ].join("\n") + "\n", "utf8");

  // Mock LLM that calls `edit` on step 1, then fails with HTTP 500 on step 2 (simulating mid-turn failure after a write!)
  let callCount = 0;
  const gw = http.createServer((req, res) => {
    const chunks = [];
    req.on("data", (c) => chunks.push(c));
    req.on("end", () => {
      const url = new URL(req.url, "http://127.0.0.1");
      if (req.method === "GET" && url.pathname === "/v1/models") {
        res.writeHead(200, { "Content-Type": "application/json" });
        res.end(JSON.stringify({
          data: [{ id: "mock/coder", display_name: "Mock Coder", modalities: { input: ["text"] }, context_length: 128000 }],
        }));
        return;
      }
      if (req.method === "POST" && url.pathname === "/v1/chat/completions") {
        callCount += 1;
        if (callCount === 1) {
          // Step 1: issue edit tool call
          res.writeHead(200, { "Content-Type": "text/event-stream; charset=utf-8" });
          const toolCall = {
            id: "chatcmpl-step1",
            object: "chat.completion.chunk",
            model: "mock/coder",
            choices: [{
              index: 0,
              delta: {
                role: "assistant",
                tool_calls: [{
                  index: 0,
                  id: "call_edit_1",
                  type: "function",
                  function: {
                    name: "edit",
                    arguments: JSON.stringify({
                      path: "widget.go",
                      oldText: "\tshowRow := true",
                      newText: "\tshowRow := false",
                    }),
                  },
                }],
              },
              finish_reason: null,
            }],
          };
          const endFrame = {
            id: "chatcmpl-step1",
            object: "chat.completion.chunk",
            model: "mock/coder",
            choices: [{ index: 0, delta: {}, finish_reason: "tool_calls" }],
          };
          res.write(`data: ${JSON.stringify(toolCall)}\n\n`);
          res.write(`data: ${JSON.stringify(endFrame)}\n\n`);
          res.write("data: [DONE]\n\n");
          res.end();
          return;
        }
        // Step 2: fail with non-retryable 400 to simulate agent failure AFTER file edit already occurred
        res.writeHead(400, { "Content-Type": "application/json" });
        res.end(JSON.stringify({ error: { message: "simulated post-write provider error" } }));
        return;
      }
      res.writeHead(404);
      res.end();
    });
  });
  await new Promise((resolve) => gw.listen(0, "127.0.0.1", resolve));
  const gwUrl = `http://127.0.0.1:${gw.address().port}/v1`;
  t.after(() => new Promise((resolve) => gw.close(resolve)));

  const server = await startServer({ host: "127.0.0.1", port: 0, skipGateway: true });
  t.after(() => server.close());
  const httpClient = apiClient(server);

  await httpClient("/api/settings", "PUT", { provider: "custom", gateway_url: gwUrl, model: "mock/coder" });
  // Set yolo approval so edit runs without interactive approval block in this test
  await httpClient("/api/approval/mode", "PUT", { scope: "global", mode: "yolo" });
  const projRes = await httpClient("/api/projects", "POST", { root_path: gitProj, activate: true });
  assert.equal(projRes.status, 201);
  const projectId = projRes.json.project.id;

  const created = await httpClient("/api/sessions", "POST", {
    project_id: projectId,
    prompt: "隐藏按钮行",
  });
  assert.equal(created.status, 201);
  const sid = created.json.session_id;
  await server.app.harness.get(sid).waitForIdle();

  // Turn failed on step 2 -> session enters attention, YET the change from step 1 MUST still be recorded & inspectable!
  const snap = await httpClient(`/api/sessions/${sid}`);
  assert.equal(snap.json.state, "attention");
  assert.equal(snap.json.latest_turn_changes.controlled_count, 1);
  assert.equal(snap.json.latest_turn_changes.is_git, true);
  assert.equal(snap.json.latest_turn_changes.turn_status, "failed");

  const changesRes = await httpClient(`/api/sessions/${sid}/changes`);
  assert.equal(changesRes.status, 200);
  const latest = changesRes.json.latest;
  assert.equal(latest.entries.length, 1);
  assert.equal(latest.entries[0].path, "widget.go");
  assert.equal(latest.entries[0].additions, 1);
  assert.equal(latest.entries[0].deletions, 1);

  const diffRes = await httpClient(`/api/sessions/${sid}/changes/${latest.turn_id}/diff?entry_id=${latest.entries[0].id}`);
  assert.equal(diffRes.status, 200);
  const changed = diffRes.json.entry.hunks.flatMap((h) => h.lines).filter((l) => l.type !== "context");
  assert.equal(changed.length, 2);
  assert.equal(changed[0].text, "\tshowRow := true");
  assert.equal(changed[1].text, "\tshowRow := false");
  assert.equal(changed.some((l) => l.text.includes("USER_LOCAL_EDIT_BEFORE_TURN")), false);

  // Verify persistence across server restart
  await server.close();
  const restarted = await startServer({ host: "127.0.0.1", port: 0, skipGateway: true });
  t.after(() => restarted.close());
  const http2 = apiClient(restarted);
  const afterRestart = await http2(`/api/sessions/${sid}/changes`);
  assert.equal(afterRestart.status, 200);
  assert.equal(afterRestart.json.latest.entries[0].path, "widget.go");
});

test("AF03 unit: computeLineDiff handles empty, additions, deletions, and line limit", () => {
  const d = computeLineDiff("a\nb\nc\n", "a\nB\nc\nd\n");
  assert.equal(d.status, "ok");
  assert.equal(d.additions, 2);
  assert.equal(d.deletions, 1);
  assert.equal(d.hunks.length, 1);

  const big = computeLineDiff("x\n".repeat(100), "y\n".repeat(100), { maxLines: 50 });
  assert.equal(big.status, "too_large");
  assert.equal(big.truncated, true);
});
