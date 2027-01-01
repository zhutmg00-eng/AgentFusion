import { describe, it } from "node:test";
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";

const ROOT = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "..");
const serverJs = fs.readFileSync(path.join(ROOT, "src", "api", "server.js"), "utf8");

describe("Composer input hardening", () => {
  it("server enforces attachment limits and rejects malformed request ids", () => {
    assert.ok(serverJs.includes("inputs.length > 3"));
    assert.ok(serverJs.includes("Buffer.byteLength(file.content, \"utf8\") > 100 * 1024"));
    assert.ok(serverJs.includes("/^[0-9a-f]{32}$/.test(requestId)"));
    assert.ok(serverJs.includes("无效的任务请求标识"));
    assert.ok(serverJs.includes("任务描述须为 1 至 16000 字符"));
  });

  it("follow-up sends are rejected while a turn is running", () => {
    const sessionSrc = fs.readFileSync(path.join(ROOT, "src", "harness", "session.js"), "utf8");
    assert.ok(sessionSrc.includes("任务正在执行，请等当前回合结束"));
    assert.ok(sessionSrc.includes("statusError(\"任务正在执行，请等当前回合结束\", 409)"));
  });
});
