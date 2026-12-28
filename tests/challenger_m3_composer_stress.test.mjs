/**
 * Composer hardening tests: attachment limits and busy-state guards exist in
 * both the front-end and the server session creation path.
 */
import { describe, it } from "node:test";
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";
import { api } from "../web/js/api.js";

const ROOT = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "..");
const appJs = fs.readFileSync(path.join(ROOT, "web", "js", "app.js"), "utf8");
const serverJs = fs.readFileSync(path.join(ROOT, "src", "api", "server.js"), "utf8");

describe("Composer input hardening", () => {
  it("front-end enforces 3 attachments, 100 KB each and the text extension set", () => {
    assert.ok(appJs.includes("state.draft.attachments.length >= 3"));
    assert.ok(appJs.includes("file.size > 100 * 1024"));
    assert.ok(appJs.includes("/\\.(txt|md|csv|json|ya?ml|log)$/i"));
    assert.ok(appJs.includes('accept=".txt,.md,.csv,.json,.yaml,.yml,.log"'));
    assert.ok(appJs.includes('placeholder="描述要做的事') || appJs.includes("描述要做的事"));
  });

  it("server enforces the same attachment limits and rejects malformed request ids", () => {
    assert.ok(serverJs.includes("inputs.length > 3"));
    assert.ok(serverJs.includes("Buffer.byteLength(file.content, \"utf8\") > 100 * 1024"));
    assert.ok(serverJs.includes("/^[0-9a-f]{32}$/.test(requestId)"));
    assert.ok(serverJs.includes("无效的任务请求标识"));
    assert.ok(serverJs.includes("任务描述须为 1 至 16000 字符"));
  });

  it("duplicate submits are blocked by the busy guard and request_id is 32 hex chars", () => {
    assert.ok(appJs.includes("if (state.busy.submit) return;"));
    assert.ok(appJs.includes("state.busy.submit = true;"));
    assert.ok(appJs.includes("function hexId()"));
    assert.ok(appJs.includes("crypto.getRandomValues(bytes)"));
    assert.ok(appJs.includes("b.toString(16).padStart(2, \"0\")"));
    assert.equal(typeof api.createSession, "function");
    assert.ok(fs.readFileSync(path.join(ROOT, "web", "js", "api.js"), "utf8").includes('createSession: (payload) => request("/api/sessions", { method: "POST"'));
  });

  it("follow-up sends are rejected while a turn is running", () => {
    assert.ok(appJs.includes("if (s.busy) { toast(\"主代理正在执行，请等当前回合结束\", \"error\"); return; }"));
    const sessionSrc = fs.readFileSync(path.join(ROOT, "src", "harness", "session.js"), "utf8");
    assert.ok(sessionSrc.includes("任务正在执行，请等当前回合结束"));
    assert.ok(sessionSrc.includes("statusError(\"任务正在执行，请等当前回合结束\", 409)"));
  });
});
