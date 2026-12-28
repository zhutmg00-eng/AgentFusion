/**
 * Session transcript + composer tests (single-harness front-end).
 * Checks the rendering pipeline for messages, tool rows, subagent cards and
 * the workbench/session composers against the new /api/sessions contract.
 */
import { describe, it } from "node:test";
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";

const ROOT = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "..");
const appJs = () => fs.readFileSync(path.join(ROOT, "web", "js", "app.js"), "utf8");
const apiJs = () => fs.readFileSync(path.join(ROOT, "web", "js", "api.js"), "utf8");

describe("Session transcript and composers", () => {
  it("renders user bubbles, assistant timelines, tool rows and subagent cards", () => {
    const text = appJs();
    for (const fn of ["userMessageHTML", "assistantMessageHTML", "timelineHTML", "toolRowHTML", "subrunCardHTML", "liveAssistantHTML", "renderTranscript"]) {
      assert.match(text, new RegExp(`function ${fn}\\(`), `missing ${fn}`);
    }
    assert.ok(text.includes('item.type === "subagent_call"'));
    assert.ok(text.includes("item.subrun_ids"));
    assert.ok(text.includes('item.type === "tool"'));
    assert.ok(text.includes('item.type === "text"'));
    assert.ok(text.includes("renderMarkdown("));
    assert.ok(text.includes("bindFencedCodeCopy(inner)"));
  });

  it("streams live assistant output through batched turn events", () => {
    const text = appJs();
    for (const type of ["text_segment", "tool_start", "tool_end", "subagent_started", "subagent_activity", "subagent_finished", "usage_sample"]) {
      assert.ok(text.includes(`type === "${type}"`), `turn reducer missing ${type}`);
    }
    assert.ok(text.includes("scheduleStreamRender"));
    assert.match(text, /stream\.liveText \+= delta/);
    assert.match(text, /run\.liveText = /);
  });

  it("session composer sends via /api/sessions/:id/messages and respects busy state", () => {
    const app = appJs();
    const api = apiJs();
    assert.ok(api.includes("sendMessage: (id, payload) => request(`/api/sessions/${enc(id)}/messages`"));
    assert.ok(app.includes("function sendMessage()"));
    assert.ok(app.includes('if (s.busy) { toast("主代理正在执行，请等当前回合结束", "error"); return; }'));
    assert.ok(app.includes('ev.key === "Enter" && !ev.shiftKey && !ev.isComposing'));
    assert.ok(app.includes("thinking_level"));
    assert.match(app, /send\.disabled = Boolean\(s\.busy \|\| state\.busy\.send\)/);
  });

  it("workbench composer validates attachments and submits the full harness payload", () => {
    const app = appJs();
    assert.ok(app.includes("state.draft.attachments.length >= 3"));
    assert.ok(app.includes("100 * 1024"));
    assert.ok(app.includes("/\\.(txt|md|csv|json|ya?ml|log)$/i"));
    assert.ok(app.includes("request_id: hexId()"));
    assert.ok(app.includes("inputs: state.draft.attachments.map((f) => ({ name: f.name, content: f.content }))"));
    assert.ok(app.includes('preset: state.draft.preset || "collaborate"'));
    assert.ok(app.includes("ctrlKey || ev.metaKey") && app.includes("submitNewTask()"));
  });
});
