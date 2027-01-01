import "./_helpers/env.mjs";
import assert from "node:assert/strict";
import fs from "node:fs";
import http from "node:http";
import path from "node:path";
import zlib from "node:zlib";
import { test } from "node:test";
import { DATA_ROOT } from "../src/config.js";
import { startServer } from "../src/api/server.js";

function makePngWithBlueMark(w = 24, h = 24) {
  const sig = Buffer.from([0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a]);
  const table = new Uint32Array(256);
  for (let n = 0; n < 256; n++) {
    let c = n;
    for (let k = 0; k < 8; k++) c = (c & 1) ? (0xedb88320 ^ (c >>> 1)) : (c >>> 1);
    table[n] = c >>> 0;
  }
  const crc32 = (buf) => {
    let c = 0xffffffff;
    for (const b of buf) c = table[(c ^ b) & 0xff] ^ (c >>> 8);
    return (c ^ 0xffffffff) >>> 0;
  };
  const chunk = (type, data) => {
    const t = Buffer.from(type, "ascii");
    const len = Buffer.alloc(4);
    len.writeUInt32BE(data.length, 0);
    const crc = Buffer.alloc(4);
    crc.writeUInt32BE(crc32(Buffer.concat([t, data])), 0);
    return Buffer.concat([len, t, data, crc]);
  };
  const ihdr = Buffer.alloc(13);
  ihdr.writeUInt32BE(w, 0);
  ihdr.writeUInt32BE(h, 4);
  ihdr[8] = 8;
  ihdr[9] = 2;
  const raw = Buffer.alloc(h * (1 + w * 3));
  for (let y = 0; y < h; y++) {
    raw[y * (1 + w * 3)] = 0;
    for (let x = 0; x < w; x++) {
      const o = y * (1 + w * 3) + 1 + x * 3;
      const blue = x >= 8 && x <= 16 && y >= 8 && y <= 16;
      raw[o] = blue ? 0 : 255;
      raw[o + 1] = blue ? 102 : 255;
      raw[o + 2] = 255;
    }
  }
  return Buffer.concat([sig, chunk("IHDR", ihdr), chunk("IDAT", zlib.deflateSync(raw)), chunk("IEND", Buffer.alloc(0))]);
}

function apiClient(server) {
  return async (urlPath, method = "GET", body) => {
    const res = await fetch(server.url + urlPath, {
      method,
      ...(body !== undefined ? { headers: { "Content-Type": "application/json" }, body: JSON.stringify(body) } : {}),
    });
    let json = null;
    try { json = await res.json(); } catch { /* ignore */ }
    return { status: res.status, json };
  };
}

function sseReply(res, model, { content = "", toolCall = null }) {
  res.writeHead(200, { "Content-Type": "text/event-stream; charset=utf-8" });
  if (toolCall) {
    const f1 = {
      id: "cmpl-tc",
      object: "chat.completion.chunk",
      model,
      choices: [{
        index: 0,
        delta: {
          role: "assistant",
          tool_calls: [{
            index: 0,
            id: toolCall.id,
            type: "function",
            function: { name: toolCall.name, arguments: JSON.stringify(toolCall.args) },
          }],
        },
        finish_reason: null,
      }],
    };
    const f2 = { id: "cmpl-tc", object: "chat.completion.chunk", model, choices: [{ index: 0, delta: {}, finish_reason: "tool_calls" }] };
    res.write(`data: ${JSON.stringify(f1)}\n\n`);
    res.write(`data: ${JSON.stringify(f2)}\n\n`);
    res.write("data: [DONE]\n\n");
    res.end();
    return;
  }
  const f1 = { id: "cmpl-txt", object: "chat.completion.chunk", model, choices: [{ index: 0, delta: { role: "assistant", content }, finish_reason: null }] };
  const f2 = { id: "cmpl-txt", object: "chat.completion.chunk", model, choices: [{ index: 0, delta: {}, finish_reason: "stop" }], usage: { prompt_tokens: 80, completion_tokens: 20, total_tokens: 100 } };
  res.write(`data: ${JSON.stringify(f1)}\n\n`);
  res.write(`data: ${JSON.stringify(f2)}\n\n`);
  res.write("data: [DONE]\n\n");
  res.end();
}

test("Joint acceptance (Batch 01 + AF04): Git & non-Git projects run screenshot + @line-range + isolated diff + Plan read-only + real goal_criteria tool", async (t) => {
  const capturedReqs = [];
  let scriptHandler = (reqBody, step) => ({ content: `ok step ${step}` });

  const gw = http.createServer((req, res) => {
    const chunks = [];
    req.on("data", (c) => chunks.push(c));
    req.on("end", () => {
      const url = new URL(req.url, "http://127.0.0.1");
      if (req.method === "GET" && url.pathname === "/v1/models") {
        res.writeHead(200, { "Content-Type": "application/json" });
        res.end(JSON.stringify({
          data: [
            { id: "mock/text-only", display_name: "Text Only", modalities: { input: ["text"] }, context_length: 128000 },
            { id: "mock/vision-coder", display_name: "Vision Coder", modalities: { input: ["text", "image"] }, context_length: 128000 },
          ],
        }));
        return;
      }
      if (req.method === "POST" && url.pathname === "/v1/chat/completions") {
        const body = JSON.parse(Buffer.concat(chunks).toString("utf8"));
        capturedReqs.push(body);
        const toolResultsCount = body.messages.filter((m) => m.role === "tool").length;
        const next = scriptHandler(body, toolResultsCount);
        sseReply(res, body.model, next);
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
  await httpClient("/api/settings", "PUT", { provider: "custom", gateway_url: gwUrl, model: "mock/vision-coder" });
  await httpClient("/api/approval/mode", "PUT", { scope: "global", mode: "yolo" });

  const pngB64 = makePngWithBlueMark().toString("base64");

  // Run the full Batch 01 flow in BOTH a Git repo and a plain non-Git folder!
  for (const isGit of [true, false]) {
    const dir = path.join(DATA_ROOT, "workspaces", isGit ? "joint-git-proj" : "joint-nongit-proj");
    fs.mkdirSync(path.join(dir, "alpha"), { recursive: true });
    fs.mkdirSync(path.join(dir, "beta"), { recursive: true });
    if (isGit) {
      fs.mkdirSync(path.join(dir, ".git"), { recursive: true });
      fs.writeFileSync(path.join(dir, ".git", "HEAD"), "ref: refs/heads/main\n", "utf8");
    }

    const fileLines = Array.from({ length: 50 }, (_, i) => {
      const n = i + 1;
      if (n === 3) return "// USER_PREEXISTING_EDIT_LINE_3";
      if (n === 25) return "const showMarkedButton = true;";
      return `// alpha line ${n}`;
    }).join("\n") + "\n";
    fs.writeFileSync(path.join(dir, "alpha", "newtask.go"), fileLines, "utf8");
    fs.writeFileSync(path.join(dir, "beta", "newtask.go"), "// beta duplicate file\n".repeat(50), "utf8");

    const pRes = await httpClient("/api/projects", "POST", { root_path: dir, activate: true });
    assert.equal(pRes.status, 201);
    const projectId = pRes.json.project.id;

    // Resolve `@alpha/newtask.go#20-45` (26 lines)
    const resRef = await httpClient("/api/references/resolve", "POST", {
      project_id: projectId,
      references: ["@alpha/newtask.go#20-45"],
    });
    assert.equal(resRef.status, 200);
    const ref26 = resRef.json.references[0];
    assert.equal(ref26.line_count, 26);

    scriptHandler = (_body, step) => {
      if (step === 0) {
        return {
          toolCall: {
            id: `call_edit_${isGit ? "git" : "plain"}`,
            name: "edit",
            args: {
              path: "alpha/newtask.go",
              oldText: "const showMarkedButton = true;",
              newText: "const showMarkedButton = false;",
            },
          },
        };
      }
      return { content: "已按截图标记隐藏该按钮，保留你原有的第 3 行修改。" };
    };

    const reqBefore = capturedReqs.length;
    const created = await httpClient("/api/sessions", "POST", {
      project_id: projectId,
      prompt: "按蓝圈截图把按钮隐藏，保留我之前的编辑",
      images: [{ name: "marked.png", mime_type: "image/png", data_base64: pngB64 }],
      references: [{
        kind: "project_file",
        path: "alpha/newtask.go",
        start_line: 20,
        end_line: 45,
        expected_content_hash: ref26.content_hash,
      }],
    });
    assert.equal(created.status, 201);
    const sid = created.json.session_id;
    await server.app.harness.get(sid).waitForIdle();

    // Check vision model request received exact PNG + ONLY lines 20..45 of alpha/newtask.go
    const firstModelReq = capturedReqs[reqBefore];
    const userMsg = firstModelReq.messages.find((m) => m.role === "user");
    assert.ok(Array.isArray(userMsg.content));
    const textPart = userMsg.content.find((p) => p.type === "text")?.text || "";
    const imgPart = userMsg.content.find((p) => p.type === "image_url");
    assert.equal(imgPart?.image_url?.url, `data:image/png;base64,${pngB64}`);
    assert.ok(textPart.includes("const showMarkedButton = true;"));
    assert.equal(textPart.includes("USER_PREEXISTING_EDIT_LINE_3"), false, "outside #20-45 must NOT be attached");
    assert.equal(textPart.includes("beta duplicate file"), false);

    // Check AF03 turn diff isolates agent's line 25 edit from user's pre-existing line 3 edit
    const chg = await httpClient(`/api/sessions/${sid}/changes`);
    assert.equal(chg.status, 200);
    assert.equal(chg.json.latest.is_git, isGit);
    assert.equal(chg.json.latest.controlled_count, 1);
    const entry = chg.json.latest.entries[0];
    assert.equal(entry.path, "alpha/newtask.go");
    assert.equal(entry.additions, 1);
    assert.equal(entry.deletions, 1);

    const diff = await httpClient(`/api/sessions/${sid}/changes/${chg.json.latest.turn_id}/diff?entry_id=${entry.id}`);
    const mutated = diff.json.entry.hunks.flatMap((h) => h.lines).filter((l) => l.type !== "context");
    assert.equal(mutated.length, 2);
    assert.equal(mutated[0].old_line, 25);
    assert.equal(mutated[1].new_line, 25);
    assert.equal(fs.readFileSync(path.join(dir, "alpha", "newtask.go"), "utf8").includes("USER_PREEXISTING_EDIT_LINE_3"), true);

    // Read-only `/plan` + `/goal`: real model calls `goal_criteria` to draft criteria and tries `edit` + `passed` -> both blocked!
    if (isGit) {
      scriptHandler = (_body, step) => {
        if (step === 0) {
          return {
            toolCall: {
              id: "call_goal_draft",
              name: "goal_criteria",
              args: {
                action: "set_criteria",
                criteria: [
                  { id: "g1", description: "按钮隐藏", source: "user" },
                  { id: "g2", description: "单测通过", source: "user" },
                  { id: "g3", description: "文档同步", source: "user" },
                ],
              },
            },
          };
        }
        if (step === 1) {
          // Try to violate read-only Plan by calling edit AND passing criterion before approval
          return {
            toolCall: {
              id: "call_goal_illegal_pass",
              name: "goal_criteria",
              args: {
                action: "update_item",
                criterion_id: "g1",
                status: "passed",
                evidence: [{ kind: "test_result", summary: "fake pass", exit_code: 0 }],
              },
            },
          };
        }
        if (step === 2) {
          return {
            toolCall: {
              id: "call_plan_edit_blocked",
              name: "edit",
              args: { path: "alpha/newtask.go", oldText: "const showMarkedButton = false;", newText: "const showMarkedButton = true;" },
            },
          };
        }
        return { content: "已拟定草稿标准，等待计划批准。" };
      };

      const planGoal = await httpClient("/api/sessions", "POST", {
        project_id: projectId,
        prompt: "/plan /goal 规划并拟定三条验收标准",
        images: [{ name: "plan-shot.png", mime_type: "image/png", data_base64: pngB64 }],
      });
      assert.equal(planGoal.status, 201);
      const pgId = planGoal.json.session_id;
      await server.app.harness.get(pgId).waitForIdle();

      // Verify edit was blocked in read-only Plan AND goal checklist stays draft 0/3!
      assert.equal(fs.readFileSync(path.join(dir, "alpha", "newtask.go"), "utf8").includes("const showMarkedButton = false;"), true, "Plan mode must NOT mutate project file");
      const pgGoal = await httpClient(`/api/sessions/${pgId}/goal`);
      assert.equal(pgGoal.status, 200);
      assert.equal(pgGoal.json.checklist.contract_status, "draft");
      assert.equal(pgGoal.json.checklist.plan_draft_only, true);
      assert.equal(pgGoal.json.checklist.label, "0/3");
      assert.equal(pgGoal.json.checklist.items.length, 3);
    }
  }
});
