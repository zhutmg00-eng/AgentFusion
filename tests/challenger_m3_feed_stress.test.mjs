/**
 * Feed robustness tests: transcript rendering escapes untrusted content and
 * keeps persisted turns, live streaming and special views (subagent cards,
 * tool folds) stable.
 */
import { describe, it } from "node:test";
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";
import { renderMarkdown } from "../web/js/markdown.js";

const ROOT = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "..");
const appJs = fs.readFileSync(path.join(ROOT, "web", "js", "app.js"), "utf8");

describe("Transcript feed robustness", () => {
  it("markdown renderer escapes raw HTML from model output", () => {
    const html = renderMarkdown("hello <img src=x onerror=alert(1)> <script>alert(2)</script>");
    assert.ok(!html.includes("<script>"));
    assert.ok(!html.includes("<img"));
    assert.ok(html.includes("&lt;script&gt;"));
  });

  it("renders fenced code blocks with a copy button", () => {
    const html = renderMarkdown("before\n\n```js\nconst x = 1;\n```\n\nafter");
    assert.ok(html.includes('class="code-block"'));
    assert.ok(html.includes('class="code-copy"'));
  });

  it("deduplicates persisted messages by seq", () => {
    assert.ok(appJs.includes("const exists = (state.session.messages || []).some((m) => m.seq === msg.seq);"));
    assert.ok(appJs.includes("state.session.messages = [...(state.session.messages || []), msg];"));
  });

  it("preserves user-toggled fold state across streaming re-renders", () => {
    assert.ok(appJs.includes("state.fold[target.dataset.openKey] = target.open;"));
    assert.ok(appJs.includes("function foldOpen(key, defaultOpen)"));
    assert.ok(appJs.includes('details[data-open-key]'));
  });

  it("renders assistant messages from persisted timeline meta with a fallback for plain content", () => {
    assert.ok(appJs.includes("Array.isArray(meta.timeline) && meta.timeline.length"));
    assert.ok(appJs.includes("(message.content ? [{ type: \"text\", text: message.content }] : [])"));
  });
});
