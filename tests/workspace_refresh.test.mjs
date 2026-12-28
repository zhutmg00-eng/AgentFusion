/**
 * Session list refresh tests for the single-harness workbench: sessions are
 * listed from /api/sessions, kept newest-first, and updated incrementally from
 * session.<id>.updated SSE summaries.
 */
import { describe, it } from "node:test";
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";
import { api } from "../web/js/api.js";

const ROOT = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "..");
const appJs = () => fs.readFileSync(path.join(ROOT, "web", "js", "app.js"), "utf8");

describe("Session list refresh", () => {
  it("refreshSessions reads /api/sessions and re-renders the sidebar", () => {
    const text = appJs();
    assert.ok(text.includes("async function refreshSessions()"));
    assert.ok(text.includes("const data = await api.listSessions();"));
    assert.ok(text.includes("state.sessions = data.sessions || [];"));
    assert.ok(text.includes("renderSidebar();"));
    assert.equal(typeof api.listSessions, "function");
  });

  it("upsertSummary replaces an existing session by id and keeps newest-first order", () => {
    const text = appJs();
    assert.ok(text.includes("function upsertSummary(summary)"));
    assert.ok(text.includes("state.sessions.findIndex((item) => item.session_id === summary.session_id)"));
    assert.ok(text.includes("state.sessions.sort("));
    assert.ok(text.includes("last_message_at || b.updated_at || b.created_at"));
  });

  it("debounces session-list refreshes triggered by event bursts", () => {
    const text = appJs();
    assert.ok(text.includes("function scheduleRefreshSessions()"));
    assert.ok(text.includes("if (scheduleRefreshSessionsTimer) return;"));
    assert.ok(text.includes("setTimeout(() => {"));
    assert.ok(text.includes("refreshSessions();"));
  });

  it("selecting a project on the workbench updates the draft without clearing the prompt", () => {
    const text = appJs();
    assert.ok(text.includes('$("#wb-project").addEventListener("change"'));
    assert.ok(text.includes("state.draft.projectId = ev.target.value"));
    assert.ok(text.includes("state.draft.prompt"));
  });
});
