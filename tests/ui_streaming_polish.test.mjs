/**
 * Streaming polish tests for the single-harness front-end: SSE subscription,
 * event routing, batched renders and live subagent activity.
 */
import { describe, it } from "node:test";
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";

const ROOT = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "..");
const appJs = () => fs.readFileSync(path.join(ROOT, "web", "js", "app.js"), "utf8");

describe("Harness streaming polish", () => {
  it("subscribes to /api/events and routes session.<id>.<kind> topics", () => {
    const text = appJs();
    assert.ok(text.includes('new EventSource("/api/events")'));
    assert.ok(text.includes("/^session\\.([^.]+)\\.([a-zA-Z_]+)$/"));
    for (const kind of ['"turn_event"', '"state_changed"', '"updated"', '"created"', '"deleted"', '"message"', '"approval_requested"', '"approval_resolved"', '"file_saved"', '"file_removed"', '"turn_completed"']) {
      assert.ok(text.includes(`kind === ${kind}`), `event router missing ${kind}`);
    }
  });

  it("coalesces high-frequency deltas into throttled transcript renders", () => {
    const text = appJs();
    assert.ok(text.includes("function scheduleStreamRender()"));
    assert.ok(text.includes("if (renderScheduled) return;"));
    assert.ok(text.includes("setTimeout(() => {"));
    assert.ok(text.includes("renderTranscript();"));
    assert.ok(text.includes("isNearBottom(wrap, 140)"));
    assert.ok(text.includes("scrollToBottom(wrap)"));
  });

  it("shows live subagent progress and final results inside expandable cards", () => {
    const text = appJs();
    assert.ok(text.includes("stream.subruns[payload.run_id] = {"));
    assert.ok(text.includes('status: "running", result: ""'));
    assert.ok(text.includes("run.activity.push(inner)"));
    assert.ok(text.includes("if (Array.isArray(payload.activity)) run.activity = payload.activity"));
    assert.ok(text.includes("<span class=\"subrun-agent\">"));
    assert.ok(text.includes("activityBodyHTML(lines"));
    assert.ok(text.includes("foldOpen(key, defaultOpen)"));
  });

  it("keeps snapshot refresh debounced when a turn finishes", () => {
    const text = appJs();
    assert.ok(text.includes("function scheduleSnapshotRefresh()"));
    assert.ok(text.includes("snapshotTimerPending"));
    assert.ok(text.includes("setTimeout(async () => {"));
    assert.ok(text.includes("await refreshCurrentSession();"));
    assert.ok(text.includes("if (!snapshot.busy) state.stream = null;"));
  });
});
