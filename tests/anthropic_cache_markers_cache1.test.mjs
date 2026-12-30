import "./_helpers/env.mjs";
import test from "node:test";
import assert from "node:assert/strict";

import { createAnthropicAdapter } from "../src/kernel/model/adapters/anthropic.js";
import { TurnRunner } from "../src/kernel/turn/runner.js";
import { applyAnthropicCacheBreakpoints, PrefixCacheTracker } from "../src/engine/cache_optimizer.js";

/* ------------------------------------------------------------------ helpers */

const DIRECT_MODEL = Object.freeze({
  id: "claude-sonnet-4", provider: "anthropic", api: "anthropic-messages",
  baseUrl: "https://api.anthropic.com", reasoning: true, contextWindow: 200000,
});

/** Every `cache_control` occurrence in a serialized body, as JSON-pointer-ish paths. */
function markers(value, path = "$", out = []) {
  if (!value || typeof value !== "object") return out;
  if (Array.isArray(value)) {
    value.forEach((item, index) => markers(item, `${path}[${index}]`, out));
    return out;
  }
  if ("cache_control" in value) out.push(path);
  for (const key of Object.keys(value)) markers(value[key], `${path}.${key}`, out);
  return out;
}
const countMarkers = (value) => markers(value).length;

/** Minimal append-only KernelSession stand-in (mirrors tests/kernel_turn.test.mjs). */
function createSession({ id = "ks_cache1", modelId = DIRECT_MODEL.id, cwd = "/work" } = {}) {
  const entries = [];
  return {
    id, modelId, cwd, entries,
    appendMessage(message) {
      entries.push({ seq: entries.length + 1, entryId: `e${entries.length + 1}`, payload: { message } });
      return entries[entries.length - 1];
    },
    appendMessages(list) { for (const message of list) this.appendMessage(message); },
    messagesForModel() { return entries.map((entry) => entry.payload.message); },
    get leafEntryId() { return entries.length ? entries[entries.length - 1].entryId : null; },
  };
}

/** ToolExecutor stand-in: every call succeeds with a short result. */
function createTools() {
  return {
    async executeBatch(calls) {
      return calls.map((call) => ({
        toolCallId: call.id, toolName: call.name,
        content: [{ type: "text", text: `result:${call.name}` }], isError: false, durationMs: 1,
      }));
    },
  };
}

/** Drive the real anthropic adapter; return every serialized request body. */
function anthropicGateway(model, sseForStep) {
  const bodies = [];
  return {
    bodies,
    stream(request) {
      const step = bodies.length;
      return createAnthropicAdapter().stream({
        model, request, apiKey: "sk-test",
        fetchImpl: async (_url, init) => {
          bodies.push(JSON.parse(init.body));
          return new Response(sseForStep(step), { status: 200, headers: { "content-type": "text/event-stream" } });
        },
      });
    },
  };
}

const frame = (type, payload) => `event: ${type}\ndata: ${JSON.stringify({ type, ...payload })}\n\n`;
/** SSE script: an assistant turn with one tool call (`toolCall`) or a final text answer. */
function sseStep({ toolCall = null, text = "done" }) {
  const blocks = toolCall
    ? [{ type: "tool_use", id: toolCall.id, name: toolCall.name, input: toolCall.args }]
    : [{ type: "text", text }];
  const events = [
    frame("message_start", { message: { id: "m", role: "assistant", content: [], usage: { input_tokens: 10, output_tokens: 1 } } }),
    ...blocks.map((block, index) => [
      frame("content_block_start", { index, content_block: block.type === "text" ? { ...block, text: "" } : { ...block, input: {} } }),
      block.type === "text"
        ? frame("content_block_delta", { index, delta: { type: "text_delta", text: block.text } })
        : frame("content_block_delta", { index, delta: { type: "input_json_delta", partial_json: JSON.stringify(block.input) } }),
      frame("content_block_stop", { index }),
    ]).flat(),
    frame("message_delta", { delta: { stop_reason: toolCall ? "tool_use" : "end_turn" }, usage: { output_tokens: 2 } }),
    frame("message_stop", {}),
  ];
  return events.join("");
}

/* --------------------------------------------------------------------- H-1 */

test("H-1: anthropic body marks system tail + last 2 message turns, <= 4 breakpoints", async () => {
  const gateway = anthropicGateway(DIRECT_MODEL, () => sseStep({}));
  for await (const event of gateway.stream({
    modelId: DIRECT_MODEL.id,
    system: "static persona",
    messages: [
      { role: "system", content: "folded rule" },
      { role: "user", content: "u1" },
      { role: "assistant", content: [{ type: "text", text: "a1" }] },
      { role: "user", content: "u2" },
      { role: "assistant", content: [{ type: "text", text: "a2" }] },
      { role: "user", content: "u3" },
    ],
    tools: [{ name: "read", description: "r", parameters: { type: "object" } }],
  })) {
    assert.notEqual(event.type, "error", event.message);
  }
  const body = gateway.bodies[0];

  // system: string → single text block carrying the marker at the very end.
  assert.deepEqual(body.system, [{
    type: "text", text: "static persona\n\nfolded rule", cache_control: { type: "ephemeral" },
  }]);
  assert.equal(markers(body.system)[0], "$[0]", "marker sits on the last system block");

  // tools: marker on the last declaration only.
  assert.equal(markers(body.tools).length, 1);
  assert.equal(markers(body.tools)[0], "$[0]");
  assert.equal(body.tools[0].cache_control.type, "ephemeral");

  // messages: last 2 user turns (u3 and u2), never older ones, never the assistant turns.
  assert.deepEqual(markers(body.messages), ["$[2].content[0]", "$[4].content[0]"]);
  assert.equal(body.messages[4].content[0].text, "u3");
  assert.equal(body.messages[2].content[0].text, "u2");
  assert.equal(countMarkers(body), 4, "system + tools + 2 messages == exactly the budget");
  assert.ok(countMarkers(body) <= 4);
});

test("H-1: cache_control is gated per endpoint (direct Anthropic yes, proxies opt-in, default off)", async () => {
  const run = async (model) => {
    const gateway = anthropicGateway(model, () => sseStep({}));
    for await (const event of gateway.stream({
      modelId: model.id, system: "p", messages: [{ role: "user", content: "hi" }],
      tools: [{ name: "read", description: "r", parameters: { type: "object" } }],
    })) assert.notEqual(event.type, "error", event.message);
    return gateway.bodies[0];
  };
  // Loopback gateway (the production Magpie path) stays byte-identical unless it opts in.
  const gatewayModel = { ...DIRECT_MODEL, id: "zcode/claude-sonnet-4", provider: "magpie", baseUrl: "http://127.0.0.1:3425" };
  const viaGateway = await run(gatewayModel);
  assert.equal(viaGateway.system, "p", "no markers through an unverified proxy");
  assert.equal(countMarkers(viaGateway), 0);

  const optedIn = await run({ ...gatewayModel, cacheControl: true });
  assert.equal(countMarkers(optedIn), 3, "gateway opt-in: system + tools + 1 message");

  const forcedOff = await run({ ...DIRECT_MODEL, cacheControl: false });
  assert.equal(countMarkers(forcedOff), 0, "explicit disable wins even on api.anthropic.com");
});

test("H-1: applyAnthropicCacheBreakpoints is idempotent and strips stale markers (no double marking)", () => {
  const once = applyAnthropicCacheBreakpoints({
    system: "s", tools: [{ name: "t" }],
    messages: [{ role: "user", content: "a" }, { role: "user", content: "b" }, { role: "user", content: "c" }],
  });
  const twice = applyAnthropicCacheBreakpoints(once);
  assert.deepEqual(twice, once, "re-applying must not accumulate markers");
  assert.equal(countMarkers(twice), 4);
  assert.deepEqual(markers(twice.messages), ["$[1].content[0]", "$[2].content[0]"], "still the last two turns");
});

/* --------------------------------------------------------------------- H-2 */

test("H-2: a 5-step tool loop keeps markers on each step's own last two turns, <= 4 total", async () => {
  // Steps 1..4 issue a tool call; step 5 answers. The runner persists assistant +
  // tool messages between steps, so step k's history ends with step k-1's results.
  const steps = [
    { toolCall: { id: "t1", name: "bash", args: { cmd: "1" } } },
    { toolCall: { id: "t2", name: "bash", args: { cmd: "2" } } },
    { toolCall: { id: "t3", name: "bash", args: { cmd: "3" } } },
    { toolCall: { id: "t4", name: "bash", args: { cmd: "4" } } },
    { text: "finished" },
  ];
  const gateway = anthropicGateway(DIRECT_MODEL, (index) => sseStep(steps[index]));
  const runner = new TurnRunner({
    session: createSession(), gateway, tools: createTools(),
    systemPrompt: "static persona", modelId: DIRECT_MODEL.id, maxSteps: 8,
    toolSpecs: [{ name: "bash", description: "run", parameters: { type: "object" } }],
  });
  const result = await runner.run({ input: "start" });
  assert.equal(result.error, null, JSON.stringify(result));
  assert.equal(result.steps, 5);
  assert.equal(gateway.bodies.length, 5);

  gateway.bodies.forEach((body, k) => {
    const step = k + 1;
    const msgs = body.messages;
    const messageMarkers = markers(msgs);
    // The runner rebuilds each request from kernel messages (which never carry
    // cache_control), so the adapter re-marks the newest tail every step: the
    // stale tail from step k-1 is gone and nothing accumulates.
    assert.ok(countMarkers(body) <= 4, `step ${step}: ${countMarkers(body)} markers exceeds the budget`);
    // Step 1 has a single user turn to mark; every later step has two.
    assert.equal(messageMarkers.length, step === 1 ? 1 : 2, `step ${step}: tail turns marked`);
    assert.equal(countMarkers(body), 2 + messageMarkers.length, `step ${step}: system + tools + tail turns`);
    // Step k's marked user turns are exactly the last two user turns in the
    // step-k history: the tool results of step k-1 (merged into one user turn
    // by the adapter) and the user turn before it (user/assistant alternation
    // means an assistant turn may sit between them, which is expected).
    const indexed = messageMarkers.map((path) => Number(path.match(/^\$\[(\d+)\]/)[1]));
    const userTurns = msgs.map((m, i) => (m.role === "user" ? i : -1)).filter((i) => i >= 0);
    const expected = userTurns.slice(-2);
    assert.deepEqual(indexed, expected, `step ${step}: markers sit on step k's last two user turns`);
    for (const idx of indexed) assert.equal(msgs[idx].role, "user", `step ${step}: only user turns are marked`);
    // The newest marked message is the tail of the step-k history: it must be
    // the tool_result of step k-1's call (or the initial prompt at step 1).
    const lastIdx = indexed[indexed.length - 1];
    assert.equal(lastIdx, msgs.length - 1, `step ${step}: newest marker is on the tail message`);
    const tail = msgs[msgs.length - 1];
    if (step === 1) {
      assert.ok(tail.content.some((block) => block.type === "text" && block.text === "start"));
    } else {
      assert.equal(tail.content.find((block) => block.type === "tool_result").tool_use_id, `t${step - 1}`);
    }
    // Nothing outside the current window carries a marker: the previous step's
    // markers were not persisted into the store and cannot leak back in.
    const firstIdx = indexed[0];
    const stale = msgs.slice(0, firstIdx).flatMap((m, i) => markers(m, `$[${i}]`));
    assert.deepEqual(stale, [], `step ${step}: no stale markers before the window`);
  });

  // The store is untouched: no cache_control ever reaches the session.
  const persisted = runner.session.messagesForModel();
  assert.equal(persisted.length, 1 + 5 + 4, "input + 5 assistant + 4 tool messages");
  assert.equal(countMarkers(persisted), 0, "runner must not write cache_control into the store");

  // The economic guarantee: each step's payload is a byte-identical extension of
  // the previous step's (markers excluded), so the prefix cached at the previous
  // tail marker is re-read at the next step instead of re-billed in full.
  const tracker = new PrefixCacheTracker({ sessionKey: "cache1" });
  const reports = gateway.bodies.map((body) => tracker.inspectRequest(body));
  assert.equal(reports.filter((r) => r.turnIndex > 1).every((r) => !r.prefixBreak), true,
    "no step may break the prefix of the step before it");
  assert.equal(reports.at(-1).staticPrefixStable, true, "system + tools stay frozen across the loop");
});
