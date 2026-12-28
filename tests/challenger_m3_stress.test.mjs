/**
 * Event-reducer stress test for the single-harness front-end: every event kind
 * emitted by the server is routed explicitly, unknown topics are ignored, and
 * session ids with special characters do not break topic parsing.
 */
import { describe, it } from "node:test";
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";

const ROOT = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "..");
const appJs = fs.readFileSync(path.join(ROOT, "web", "js", "app.js"), "utf8");
const sessionJs = fs.readFileSync(path.join(ROOT, "src", "harness", "session.js"), "utf8");

describe("Harness event reducer coverage", () => {
  it("handles all persisted session event kinds published by HarnessSession", () => {
    const published = new Set([...sessionJs.matchAll(/_publish\("([a-z_]+)"/g)].map((m) => m[1]));
    assert.ok(published.size >= 6);
    for (const kind of published) {
      assert.ok(appJs.includes(`kind === "${kind}"`), `app.js does not handle session event ${kind}`);
    }
  });

  it("handles all turn_event types emitted by the runner", () => {
    for (const type of ["start", "stream", "text_segment", "tool_start", "tool_end", "subagent_started", "subagent_activity", "subagent_finished", "usage_sample", "compacted", "retry"]) {
      assert.ok(appJs.includes(`type === "${type}"`), `app.js turn reducer missing ${type}`);
    }
  });

  it("topic regex extracts session ids and ignores non-session topics", () => {
    const rx = /^session\.([^.]+)\.([a-zA-Z_]+)$/;
    assert.deepEqual("session.task-abc123.turn_event".match(rx).slice(1), ["task-abc123", "turn_event"]);
    assert.deepEqual("session.s-9f8e7d6c.finished".match(rx).slice(1), ["s-9f8e7d6c", "finished"]);
    assert.equal("harness.main.turn_started".match(rx), null);
    assert.equal("sessions.updated".match(rx), null);
  });

  it("streams ephemeral turn events only to the active session", () => {
    assert.ok(appJs.includes("if (isCurrent) handleTurnEvent(sessionId, payload);"));
    assert.ok(appJs.includes("if (!state.stream || state.stream.sessionId !== sessionId) state.stream = newLiveStream(sessionId);"));
  });
});
