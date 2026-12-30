import "./_helpers/env.mjs";
import test from "node:test";
import assert from "node:assert/strict";
import http from "node:http";
import {
  adapterForModel,
  createAnthropicAdapter,
  createOpenAiChatAdapter,
  createOpenAiResponsesAdapter,
} from "../src/kernel/model/adapters/index.js";
import { createEngineTransportAdapter } from "../src/kernel/model/engine_transport.js";
import { createEngine, PROVIDER_ID } from "../src/engine/runtime.js";

/* ------------------------------------------------------------------ helpers */

const CHAT_MODEL = {
  id: "gpt-test",
  provider: PROVIDER_ID,
  api: "openai-completions",
  baseUrl: "https://gateway.example.test/v1",
  reasoning: false,
  contextWindow: 128000,
  maxTokens: 16384,
};

const REASONING_CHAT_MODEL = {
  ...CHAT_MODEL,
  id: "deepseek-v4-pro",
  baseUrl: "https://api.deepseek.com/v1",
  reasoning: true,
  thinkingLevelMap: { minimal: "low", low: "low", medium: "high", high: "high", xhigh: "high", max: "max" },
  compat: {
    supportsStore: false,
    supportsDeveloperRole: false,
    maxTokensField: "max_tokens",
    supportsReasoningEffort: true,
    thinkingFormat: "deepseek",
  },
};

const ANTHROPIC_MODEL = {
  id: "zcode/claude-sonnet-4",
  provider: PROVIDER_ID,
  api: "anthropic-messages",
  baseUrl: "http://127.0.0.1:3425",
  reasoning: true,
  contextWindow: 200000,
  maxTokens: 16384,
};

const RESPONSES_MODEL = {
  id: "gpt-responses-test",
  provider: PROVIDER_ID,
  api: "openai-responses",
  baseUrl: "https://gateway.example.test/v1",
  reasoning: true,
  contextWindow: 128000,
  maxTokens: 16384,
};

const dataFrame = (payload) => `data: ${JSON.stringify(payload)}\n\n`;
const eventFrame = (event, payload) => `event: ${event}\ndata: ${JSON.stringify(payload)}\n\n`;

function sseResponse(text, { status = 200, sliceSize = 0 } = {}) {
  const headers = { "content-type": "text/event-stream" };
  if (!sliceSize) return new Response(text, { status, headers });
  // Split the payload into tiny byte slices so frames straddle chunk boundaries.
  const bytes = new TextEncoder().encode(text);
  const body = new ReadableStream({
    start(controller) {
      for (let offset = 0; offset < bytes.length; offset += sliceSize) {
        controller.enqueue(bytes.slice(offset, offset + sliceSize));
      }
      controller.close();
    },
  });
  return new Response(body, { status, headers });
}

function jsonResponse(payload, { status = 200 } = {}) {
  return new Response(JSON.stringify(payload), { status, headers: { "content-type": "application/json" } });
}

/** Collect every event a transport adapter yields. */
async function collect(adapter, input) {
  const events = [];
  for await (const event of adapter.stream(input)) events.push(event);
  return events;
}

function types(events) {
  return events.map((event) => event.type);
}

function finishOf(events) {
  const finishes = events.filter((event) => event.type === "finish");
  assert.equal(finishes.length, 1, `expected exactly one finish event, got ${JSON.stringify(types(events))}`);
  return finishes[0];
}

function errorOf(events) {
  const errors = events.filter((event) => event.type === "error");
  assert.equal(errors.length, 1, `expected exactly one error event, got ${JSON.stringify(types(events))}`);
  return errors[0];
}

/* ------------------------------------------------------- openai chat adapter */

test("openai-chat: text stream, cross-chunk SSE frames, usage/cache tokens and request shape", async () => {
  const calls = [];
  const frames = [
    ": keep-alive comment\n\n",
    dataFrame({ choices: [{ index: 0, delta: { role: "assistant", content: "Hel" } }] }),
    dataFrame({ choices: [{ index: 0, delta: { content: "lo" } }] }),
    dataFrame({ choices: [{ index: 0, delta: {}, finish_reason: "stop" }] }),
    dataFrame({
      choices: [],
      usage: {
        prompt_tokens: 10,
        completion_tokens: 3,
        total_tokens: 13,
        prompt_tokens_details: { cached_tokens: 4 },
      },
    }),
    "data: [DONE]\n\n",
  ].join("").replace(/\n/g, "\r\n");

  const events = await collect(createOpenAiChatAdapter(), {
    model: CHAT_MODEL,
    apiKey: "test-key-1234",
    request: {
      modelId: CHAT_MODEL.id,
      system: "You are helpful.",
      messages: [
        { role: "user", content: "hi" },
        { role: "assistant", content: [{ type: "text", text: "hello" }, { type: "tool_call", id: "call_1", name: "read", args: { path: "a.txt" } }] },
        { role: "tool", toolCallId: "call_1", toolName: "read", content: [{ type: "text", text: "file body" }], isError: false },
        { role: "user", content: [{ type: "text", text: "continue" }] },
      ],
      tools: [{ name: "read", description: "read a file", parameters: { type: "object", properties: { path: { type: "string" } } } }],
      maxOutputTokens: 256,
    },
    fetchImpl: async (url, init) => {
      calls.push([String(url), init]);
      return sseResponse(frames, { sliceSize: 7 });
    },
  });

  assert.equal(calls.length, 1);
  const [url, init] = calls[0];
  assert.equal(url, "https://gateway.example.test/v1/chat/completions");
  assert.equal(init.method, "POST");
  assert.equal(init.redirect, "error");
  assert.ok(init.headers instanceof Headers, "headers must be a Headers instance");
  assert.equal(init.headers.get("authorization"), "Bearer test-key-1234");
  assert.equal(init.headers.get("content-type"), "application/json");

  const body = JSON.parse(init.body);
  assert.equal(body.model, "gpt-test");
  assert.equal(body.stream, true);
  // Unknown gateways get max_completion_tokens (matching the previous pi behaviour); max_tokens is opt-in per compat.
  assert.equal(body.max_completion_tokens, 256);
  assert.equal(body.max_tokens, undefined);
  assert.deepEqual(body.messages[0], { role: "system", content: "You are helpful." });
  assert.deepEqual(body.messages[1], { role: "user", content: "hi" });
  assert.deepEqual(body.messages[2].tool_calls[0], {
    id: "call_1",
    type: "function",
    function: { name: "read", arguments: '{"path":"a.txt"}' },
  });
  assert.deepEqual(body.messages[3], { role: "tool", tool_call_id: "call_1", content: "file body" });
  assert.deepEqual(body.messages[4], { role: "user", content: "continue" });
  assert.deepEqual(body.tools, [{
    type: "function",
    function: { name: "read", description: "read a file", parameters: { type: "object", properties: { path: { type: "string" } } } },
  }]);

  const finish = finishOf(events);
  assert.equal(finish.reason, "stop");
  assert.deepEqual(finish.message.content, [{ type: "text", text: "Hello" }]);
  assert.equal(finish.message.model, "gpt-test");
  assert.equal(finish.message.role, "assistant");
  assert.equal(finish.message.usage.input, 6);
  assert.equal(finish.message.usage.cacheRead, 4);
  assert.equal(finish.message.usage.totalPromptTokens, 10);
  assert.equal(finish.message.usage.output, 3);
  assert.equal(finish.message.usage.total, 13);
  assert.equal(finish.message.usage.cacheHitRatePct, 40);
  // Exactly one usage event (before `finish`): consumers sum usage events, so a
  // mid-stream sample plus the final one would double count.
  assert.equal(events.filter((event) => event.type === "usage").length, 1);
  assert.equal(types(events).at(-2), "usage");
  assert.equal(types(events).at(-1), "finish");
});

test("openai-chat: fragmented tool_calls aggregate by index and carry parsed arguments", async () => {
  const events = await collect(createOpenAiChatAdapter(), {
    model: CHAT_MODEL,
    apiKey: "k",
    request: { modelId: CHAT_MODEL.id, messages: [{ role: "user", content: "hi" }] },
    fetchImpl: async () => sseResponse([
      dataFrame({ choices: [{ index: 0, delta: { role: "assistant", tool_calls: [{ index: 0, id: "call_a", type: "function", function: { name: "read", arguments: "{\"path\":" } }] } }] }),
      dataFrame({ choices: [{ index: 0, delta: { tool_calls: [{ index: 0, function: { arguments: "\"a.txt\"}" } }] } }] }),
      dataFrame({ choices: [{ index: 0, delta: { tool_calls: [{ index: 1, id: "call_b", type: "function", function: { name: "ls", arguments: "{}" } }] } }] }),
      dataFrame({ choices: [{ index: 0, delta: {}, finish_reason: "tool_calls" }] }),
      "data: [DONE]\n\n",
    ].join("")),
  });

  const starts = events.filter((event) => event.type === "tool_call_start");
  assert.deepEqual(starts.map((event) => [event.id, event.name]), [["call_a", "read"], ["call_b", "ls"]]);
  const deltas = events.filter((event) => event.type === "tool_call_delta");
  assert.deepEqual(deltas.map((event) => event.id), ["call_a", "call_a", "call_b"]);
  assert.equal(deltas.filter((event) => event.id === "call_a").map((event) => event.delta).join(""), '{"path":"a.txt"}');

  const ends = events.filter((event) => event.type === "tool_call_end");
  assert.deepEqual(ends.map((event) => [event.id, event.name, event.args]), [
    ["call_a", "read", { path: "a.txt" }],
    ["call_b", "ls", {}],
  ]);

  const finish = finishOf(events);
  assert.equal(finish.reason, "tool_calls");
  assert.equal(finish.message.stopReason, "tool_calls");
  assert.deepEqual(finish.message.content, [
    { type: "tool_call", id: "call_a", name: "read", args: { path: "a.txt" } },
    { type: "tool_call", id: "call_b", name: "ls", args: {} },
  ]);
});

test("openai-chat: unparseable tool arguments degrade to {} with argumentsError and finish_reason length maps to length", async () => {
  const events = await collect(createOpenAiChatAdapter(), {
    model: CHAT_MODEL,
    apiKey: "k",
    request: { modelId: CHAT_MODEL.id, messages: [{ role: "user", content: "hi" }] },
    fetchImpl: async () => sseResponse([
      dataFrame({ choices: [{ index: 0, delta: { thinking_content: "ignored", tool_calls: [{ index: 0, id: "call_bad", type: "function", function: { name: "read", arguments: "{oops" } }] } }] }),
      dataFrame({ choices: [{ index: 0, delta: {}, finish_reason: "length" }] }),
      "data: [DONE]\n\n",
    ].join("")),
  });

  const end = events.find((event) => event.type === "tool_call_end");
  assert.deepEqual(end.args, {});
  assert.match(end.argumentsError, /JSON/);

  const finish = finishOf(events);
  assert.equal(finish.reason, "length");
  assert.equal(finish.message.stopReason, "length");
  assert.equal(finish.message.content[0].argumentsError.length > 0, true);
});

test("openai-chat: reasoning deltas, deepseek thinking payload and system/developer role", async () => {
  const bodies = [];
  const collectWith = async (model, thinkingLevel) => {
    const events = await collect(createOpenAiChatAdapter(), {
      model,
      apiKey: "k",
      request: { modelId: model.id, system: "sys", messages: [{ role: "user", content: "hi" }], thinkingLevel },
      fetchImpl: async (url, init) => {
        bodies.push(JSON.parse(init.body));
        return sseResponse([
          dataFrame({ choices: [{ index: 0, delta: { reasoning_content: "think" } }] }),
          dataFrame({ choices: [{ index: 0, delta: { content: "answer" } }] }),
          dataFrame({ choices: [{ index: 0, delta: {}, finish_reason: "stop" }] }),
          "data: [DONE]\n\n",
        ].join(""));
      },
    });
    return events;
  };

  const events = await collectWith(REASONING_CHAT_MODEL, "medium");
  assert.deepEqual(bodies[0].thinking, { type: "enabled" });
  assert.equal(bodies[0].reasoning_effort, "high");
  assert.equal(bodies[0].messages[0].role, "system");
  const finish = finishOf(events);
  assert.deepEqual(finish.message.content, [
    { type: "thinking", text: "think" },
    { type: "text", text: "answer" },
  ]);

  await collectWith(REASONING_CHAT_MODEL, "off");
  assert.deepEqual(bodies[1].thinking, { type: "disabled" });
  assert.equal(bodies[1].reasoning_effort, undefined);

  // A non-reasoning model never receives reasoning fields.
  await collectWith(CHAT_MODEL, "high");
  assert.equal(bodies[2].reasoning_effort, undefined);
  assert.equal(bodies[2].thinking, undefined);

  // `developer` is used only when the model opts in; the default stays `system`.
  await collectWith({ ...CHAT_MODEL, compat: { ...CHAT_MODEL.compat, supportsDeveloperRole: true } }, "off");
  assert.equal(bodies[3].messages[0].role, "developer");
  assert.equal(bodies[2].messages[0].role, "system");
});

test("openai-chat: HTTP 429 becomes a retryable error event and never leaks the api key", async () => {
  const secret = "sk-super-secret-key-value";
  const events = await collect(createOpenAiChatAdapter(), {
    model: CHAT_MODEL,
    apiKey: secret,
    request: { modelId: CHAT_MODEL.id, messages: [{ role: "user", content: "hi" }] },
    fetchImpl: async () => jsonResponse({ error: { message: `rate limited for ${secret}`, type: "rate_limit" } }, { status: 429 }),
  });

  const error = errorOf(events);
  assert.equal(error.retryable, true);
  assert.equal(error.code, 429);
  assert.match(error.message, /429/);
  assert.ok(!error.message.includes(secret), "the api key must never appear in an error event");
  assert.ok(!JSON.stringify(events).includes(secret));
  assert.equal(events.some((event) => event.type === "finish"), false);
});

test("openai-chat: a 200 response carrying an error object yields an error event", async () => {
  const events = await collect(createOpenAiChatAdapter(), {
    model: CHAT_MODEL,
    apiKey: "sk-another-secret",
    request: { modelId: CHAT_MODEL.id, messages: [{ role: "user", content: "hi" }] },
    fetchImpl: async () => sseResponse(dataFrame({ error: { message: "bad key sk-another-secret" } })),
  });
  const error = errorOf(events);
  assert.ok(!error.message.includes("sk-another-secret"));
  assert.match(error.message, /bad key/);
});

test("openai-chat: an AbortSignal ends the stream with an aborted error event", async () => {
  const controller = new AbortController();
  const body = {
    async *[Symbol.asyncIterator]() {
      yield dataFrame({ choices: [{ index: 0, delta: { role: "assistant", content: "partial" } }] });
      if (!controller.signal.aborted) {
        await new Promise((resolve) => controller.signal.addEventListener("abort", resolve, { once: true }));
      }
    },
  };

  const iterator = createOpenAiChatAdapter().stream({
    model: CHAT_MODEL,
    apiKey: "k",
    request: { modelId: CHAT_MODEL.id, messages: [{ role: "user", content: "hi" }] },
    fetchImpl: async () => new Response(body, { headers: { "content-type": "text/event-stream" } }),
    signal: controller.signal,
  });

  const seen = [];
  const started = await iterator.next();
  assert.equal(started.value.type, "start");
  const delta = await iterator.next();
  assert.deepEqual(delta.value, { type: "text_delta", delta: "partial" });
  seen.push(delta.value);

  controller.abort();
  const last = await iterator.next();
  assert.equal(last.value.type, "error");
  assert.equal(last.value.code, "aborted");
  assert.equal(last.value.retryable, false);
  const after = await iterator.next();
  assert.equal(after.done, true, "nothing may follow an error event");

  // A fetch that rejects on abort behaves the same way.
  const rejected = await collect(createOpenAiChatAdapter(), {
    model: CHAT_MODEL,
    apiKey: "k",
    request: { modelId: CHAT_MODEL.id, messages: [{ role: "user", content: "hi" }] },
    fetchImpl: async () => {
      const err = new Error("The operation was aborted");
      err.name = "AbortError";
      throw err;
    },
  });
  assert.equal(errorOf(rejected).code, "aborted");
});

/* --------------------------------------------------------- anthropic adapter */

test("anthropic: thinking/text/tool_use SSE, cache usage fields and request shape", async () => {
  const calls = [];
  const stream = [
    eventFrame("message_start", {
      type: "message_start",
      message: { id: "msg_1", type: "message", role: "assistant", model: ANTHROPIC_MODEL.id, content: [], usage: { input_tokens: 100, cache_read_input_tokens: 40, cache_creation_input_tokens: 10, output_tokens: 1 } },
    }),
    eventFrame("content_block_start", { type: "content_block_start", index: 0, content_block: { type: "thinking", thinking: "" } }),
    eventFrame("content_block_delta", { type: "content_block_delta", index: 0, delta: { type: "thinking_delta", thinking: "let me think" } }),
    eventFrame("content_block_delta", { type: "content_block_delta", index: 0, delta: { type: "signature_delta", signature: "sig" } }),
    eventFrame("content_block_stop", { type: "content_block_stop", index: 0 }),
    eventFrame("content_block_start", { type: "content_block_start", index: 1, content_block: { type: "text", text: "" } }),
    eventFrame("content_block_delta", { type: "content_block_delta", index: 1, delta: { type: "text_delta", text: "Hel" } }),
    eventFrame("content_block_delta", { type: "content_block_delta", index: 1, delta: { type: "text_delta", text: "lo" } }),
    eventFrame("content_block_stop", { type: "content_block_stop", index: 1 }),
    eventFrame("content_block_start", { type: "content_block_start", index: 2, content_block: { type: "tool_use", id: "toolu_1", name: "read", input: {} } }),
    eventFrame("content_block_delta", { type: "content_block_delta", index: 2, delta: { type: "input_json_delta", partial_json: "{\"path\":" } }),
    eventFrame("content_block_delta", { type: "content_block_delta", index: 2, delta: { type: "input_json_delta", partial_json: "\"a.txt\"}" } }),
    eventFrame("content_block_stop", { type: "content_block_stop", index: 2 }),
    eventFrame("message_delta", { type: "message_delta", delta: { stop_reason: "tool_use" }, usage: { output_tokens: 12 } }),
    eventFrame("message_stop", { type: "message_stop" }),
  ].join("");

  const events = await collect(createAnthropicAdapter(), {
    model: ANTHROPIC_MODEL,
    apiKey: "sk-ant-test-key",
    request: {
      modelId: ANTHROPIC_MODEL.id,
      system: "system prompt",
      messages: [
        { role: "user", content: [{ type: "text", text: "look" }] },
        { role: "assistant", content: [{ type: "text", text: "sure" }, { type: "tool_call", id: "toolu_0", name: "ls", args: { path: "." } }] },
        { role: "tool", toolCallId: "toolu_0", toolName: "ls", content: [{ type: "text", text: "a.txt" }], isError: false },
        { role: "user", content: [{ type: "text", text: "now" }] },
      ],
      tools: [{ name: "read", description: "read", parameters: { type: "object", properties: {} } }],
      thinkingLevel: "low",
    },
    fetchImpl: async (url, init) => {
      calls.push([String(url), init]);
      return sseResponse(stream, { sliceSize: 9 });
    },
  });

  assert.equal(calls.length, 1);
  const [url, init] = calls[0];
  assert.equal(url, "http://127.0.0.1:3425/v1/messages");
  assert.equal(init.redirect, "error");
  assert.equal(init.method, "POST");
  assert.ok(init.headers instanceof Headers);
  assert.equal(init.headers.get("x-api-key"), "sk-ant-test-key");
  assert.equal(init.headers.get("anthropic-version"), "2023-06-01");
  assert.equal(init.headers.get("authorization"), null, "anthropic must not receive an authorization header");

  const body = JSON.parse(init.body);
  assert.equal(body.model, ANTHROPIC_MODEL.id);
  assert.equal(body.stream, true);
  assert.equal(body.system, "system prompt");
  assert.deepEqual(body.thinking, { type: "enabled", budget_tokens: 1024 });
  assert.ok(body.max_tokens >= body.thinking.budget_tokens + 1024);
  assert.deepEqual(body.tools, [{ name: "read", description: "read", input_schema: { type: "object", properties: {} } }]);
  // Consecutive user messages (tool result + user text) merge into one user turn.
  assert.deepEqual(body.messages.map((message) => message.role), ["user", "assistant", "user"]);
  assert.deepEqual(body.messages[1].content, [
    { type: "text", text: "sure" },
    { type: "tool_use", id: "toolu_0", name: "ls", input: { path: "." } },
  ]);
  assert.deepEqual(body.messages[2].content, [
    { type: "tool_result", tool_use_id: "toolu_0", content: "a.txt" },
    { type: "text", text: "now" },
  ]);

  assert.deepEqual(types(events), [
    "start",
    "thinking_delta",
    "text_delta",
    "text_delta",
    "tool_call_start",
    "tool_call_delta",
    "tool_call_delta",
    "tool_call_end",
    "usage",
    "finish",
  ]);
  const finish = finishOf(events);
  assert.equal(finish.reason, "tool_calls");
  assert.deepEqual(finish.message.content, [
    { type: "thinking", text: "let me think", signature: "sig" },
    { type: "text", text: "Hello" },
    { type: "tool_call", id: "toolu_1", name: "read", args: { path: "a.txt" } },
  ]);
  assert.equal(finish.message.usage.input, 100);
  assert.equal(finish.message.usage.cacheRead, 40);
  assert.equal(finish.message.usage.cacheWrite, 10);
  assert.equal(finish.message.usage.output, 12);
  assert.equal(finish.message.usage.totalPromptTokens, 150);
  assert.equal(finish.message.usage.total, 162);
});

test("anthropic: thinking respects the explicit output reservation", async () => {
  for (const maxOutputTokens of [512, 2048]) {
    let body;
    await collect(createAnthropicAdapter(), {
      model: ANTHROPIC_MODEL, apiKey: "test",
      request: { messages: [{ role: "user", content: "hi" }], thinkingLevel: "high", maxOutputTokens },
      fetchImpl: async (_, init) => {
        body = JSON.parse(init.body);
        return jsonResponse({ error: { message: "offline" } }, { status: 400 });
      },
    });
    assert.equal(body.max_tokens, maxOutputTokens);
    if (maxOutputTokens < 1024) assert.equal(body.thinking.type, "disabled");
    else assert.equal(body.thinking.budget_tokens, 1024);
  }
});

test("anthropic: thinking disabled for off level, http errors and stream error events", async () => {
  const bodies = [];
  const events = await collect(createAnthropicAdapter(), {
    model: ANTHROPIC_MODEL,
    apiKey: "sk-ant-key",
    request: { modelId: ANTHROPIC_MODEL.id, messages: [{ role: "user", content: "hi" }], thinkingLevel: "off" },
    fetchImpl: async (url, init) => {
      bodies.push(JSON.parse(init.body));
      return sseResponse([
        eventFrame("message_start", { type: "message_start", message: { id: "m", role: "assistant", content: [], usage: { input_tokens: 5 } } }),
        eventFrame("content_block_start", { type: "content_block_start", index: 0, content_block: { type: "text", text: "" } }),
        eventFrame("content_block_delta", { type: "content_block_delta", index: 0, delta: { type: "text_delta", text: "OK" } }),
        eventFrame("message_delta", { type: "message_delta", delta: { stop_reason: "end_turn" }, usage: { output_tokens: 2 } }),
        eventFrame("message_stop", { type: "message_stop" }),
      ].join(""));
    },
  });
  assert.deepEqual(bodies[0].thinking, { type: "disabled" });
  assert.equal(bodies[0].system, undefined);
  const finish = finishOf(events);
  assert.equal(finish.reason, "stop");
  assert.deepEqual(finish.message.content, [{ type: "text", text: "OK" }]);

  // HTTP failure → retryable error, no key leakage.
  const secret = "sk-ant-secret-value";
  const httpEvents = await collect(createAnthropicAdapter(), {
    model: ANTHROPIC_MODEL,
    apiKey: secret,
    request: { modelId: ANTHROPIC_MODEL.id, messages: [{ role: "user", content: "hi" }] },
    fetchImpl: async () => jsonResponse({ error: { message: `overloaded ${secret}` } }, { status: 529 }),
  });
  const httpError = errorOf(httpEvents);
  assert.equal(httpError.retryable, true);
  assert.equal(httpError.code, 529);
  assert.ok(!httpError.message.includes(secret));

  // In-stream error frame → error event with the provider's retryability.
  const streamEvents = await collect(createAnthropicAdapter(), {
    model: ANTHROPIC_MODEL,
    apiKey: "sk-ant-key",
    request: { modelId: ANTHROPIC_MODEL.id, messages: [{ role: "user", content: "hi" }] },
    fetchImpl: async () => sseResponse(eventFrame("error", { type: "error", error: { type: "overloaded_error", message: "Overloaded" } })),
  });
  const streamError = errorOf(streamEvents);
  assert.equal(streamError.retryable, true);
  assert.equal(streamError.code, "overloaded_error");
  assert.match(streamError.message, /Overloaded/);
});

/* --------------------------------------------------------- responses adapter */

test("openai-responses: text stream, usage and completed message", async () => {
  const calls = [];
  const output = { id: "msg_1", type: "message", role: "assistant", status: "completed", content: [{ type: "output_text", text: "OK", annotations: [] }] };
  const response = {
    id: "resp_1",
    object: "response",
    model: RESPONSES_MODEL.id,
    status: "completed",
    output: [output],
    usage: { input_tokens: 20, output_tokens: 5, input_tokens_details: { cached_tokens: 8 } },
  };
  const stream = [
    dataFrame({ type: "response.created", response: { ...response, status: "in_progress", output: [] } }),
    dataFrame({ type: "response.output_item.added", output_index: 0, item: { ...output, content: [] } }),
    dataFrame({ type: "response.content_part.added", item_id: output.id, output_index: 0, content_index: 0, part: { type: "output_text", text: "" } }),
    dataFrame({ type: "response.reasoning_summary_text.delta", delta: "thinking" }),
    dataFrame({ type: "response.output_text.delta", item_id: output.id, output_index: 0, content_index: 0, delta: "O" }),
    dataFrame({ type: "response.output_text.delta", item_id: output.id, output_index: 0, content_index: 0, delta: "K" }),
    dataFrame({ type: "response.output_item.done", output_index: 0, item: output }),
    dataFrame({ type: "response.completed", response }),
  ].join("");

  const events = await collect(createOpenAiResponsesAdapter(), {
    model: RESPONSES_MODEL,
    apiKey: "sk-responses-key",
    request: {
      modelId: RESPONSES_MODEL.id,
      system: "be nice",
      messages: [
        { role: "user", content: [{ type: "text", text: "hi" }] },
        { role: "assistant", content: [{ type: "text", text: "hello" }, { type: "tool_call", id: "call_0", name: "ls", args: { path: "." } }] },
        { role: "tool", toolCallId: "call_0", toolName: "ls", content: [{ type: "text", text: "a.txt" }], isError: false },
      ],
      tools: [{ name: "ls", description: "list", parameters: { type: "object", properties: {} } }],
      maxOutputTokens: 512,
      thinkingLevel: "high",
    },
    fetchImpl: async (url, init) => {
      calls.push([String(url), init]);
      return sseResponse(stream, { sliceSize: 11 });
    },
  });

  assert.equal(calls.length, 1);
  const [url, init] = calls[0];
  assert.equal(url, "https://gateway.example.test/v1/responses");
  assert.equal(init.redirect, "error");
  assert.ok(init.headers instanceof Headers);
  assert.equal(init.headers.get("authorization"), "Bearer sk-responses-key");

  const body = JSON.parse(init.body);
  assert.equal(body.model, RESPONSES_MODEL.id);
  assert.equal(body.stream, true);
  assert.equal(body.instructions, "be nice");
  assert.equal(body.max_output_tokens, 512);
  assert.deepEqual(body.reasoning, { effort: "high", summary: "auto" });
  assert.deepEqual(body.tools, [{ type: "function", name: "ls", description: "list", parameters: { type: "object", properties: {} } }]);
  assert.deepEqual(body.input, [
    { role: "user", content: [{ type: "input_text", text: "hi" }] },
    { role: "assistant", content: [{ type: "output_text", text: "hello" }] },
    { type: "function_call", call_id: "call_0", name: "ls", arguments: '{"path":"."}' },
    { type: "function_call_output", call_id: "call_0", output: "a.txt" },
  ]);

  const finish = finishOf(events);
  assert.equal(finish.reason, "stop");
  assert.deepEqual(finish.message.content, [{ type: "text", text: "OK" }]);
  assert.equal(finish.message.usage.input, 12);
  assert.equal(finish.message.usage.cacheRead, 8);
  assert.equal(finish.message.usage.output, 5);
  assert.equal(finish.message.usage.totalPromptTokens, 20);
  assert.ok(events.some((event) => event.type === "thinking_delta" && event.delta === "thinking"));
});

test("openai-responses: function_call items, argument deltas, incomplete max_output_tokens and response.failed", async () => {
  const fnItem = { type: "function_call", id: "fc_1", call_id: "call_1", name: "read", arguments: "" };
  const events = await collect(createOpenAiResponsesAdapter(), {
    model: RESPONSES_MODEL,
    apiKey: "k",
    request: { modelId: RESPONSES_MODEL.id, messages: [{ role: "user", content: "hi" }], thinkingLevel: "off" },
    fetchImpl: async () => sseResponse([
      dataFrame({ type: "response.output_item.added", output_index: 0, item: fnItem }),
      dataFrame({ type: "response.function_call_arguments.delta", item_id: "fc_1", output_index: 0, delta: '{"path":' }),
      dataFrame({ type: "response.function_call_arguments.delta", item_id: "fc_1", output_index: 0, delta: '"a.txt"}' }),
      dataFrame({ type: "response.output_item.done", output_index: 0, item: { ...fnItem, arguments: '{"path":"a.txt"}' } }),
      dataFrame({
        type: "response.completed",
        response: {
          status: "incomplete",
          incomplete_details: { reason: "max_output_tokens" },
          output: [{ ...fnItem, arguments: '{"path":"a.txt"}' }],
          usage: { input_tokens: 9, output_tokens: 4 },
        },
      }),
    ].join("")),
  });

  const start = events.find((event) => event.type === "tool_call_start");
  assert.deepEqual([start.id, start.name], ["call_1", "read"]);
  assert.deepEqual(events.filter((event) => event.type === "tool_call_delta").map((event) => event.delta), ['{"path":', '"a.txt"}']);
  const end = events.find((event) => event.type === "tool_call_end");
  assert.deepEqual([end.id, end.name, end.args], ["call_1", "read", { path: "a.txt" }]);

  const finish = finishOf(events);
  // An incomplete response with max_output_tokens truncation reports length, not tool_calls.
  assert.equal(finish.reason, "length");
  assert.deepEqual(finish.message.content, [{ type: "tool_call", id: "call_1", name: "read", args: { path: "a.txt" } }]);
  assert.equal(finish.message.usage.input, 9);
  assert.equal(finish.message.usage.output, 4);

  const secret = "sk-responses-secret";
  const failed = await collect(createOpenAiResponsesAdapter(), {
    model: RESPONSES_MODEL,
    apiKey: secret,
    request: { modelId: RESPONSES_MODEL.id, messages: [{ role: "user", content: "hi" }] },
    fetchImpl: async () => sseResponse(dataFrame({
      type: "response.failed",
      response: { status: "failed", error: { code: "server_error", message: `upstream exploded ${secret}` } },
    })),
  });
  const failure = errorOf(failed);
  assert.equal(failure.retryable, true);
  assert.equal(failure.code, "server_error");
  assert.match(failure.message, /upstream exploded/);
  assert.ok(!failure.message.includes(secret));
});

/* ------------------------------------------------------------ engine transport */

test("engine transport adapter: no model yields a non-retryable error, models route by api", async () => {
  const empty = createEngineTransportAdapter({
    resolveModel: () => undefined,
    defaultModel: undefined,
    getApiKey: () => "",
    getFetchImpl: () => async () => {
      throw new Error("must not be called");
    },
  });
  const missing = [];
  for await (const event of empty.stream({ modelId: "ghost-model", messages: [{ role: "user", content: "hi" }] })) missing.push(event);
  assert.deepEqual(missing, [{ type: "error", message: "no model available: ghost-model", retryable: false }]);

  // Adapter selection follows model.api, with chat as the fallback.
  assert.equal(adapterForModel(CHAT_MODEL).api, "openai-completions");
  assert.equal(adapterForModel(RESPONSES_MODEL).api, "openai-responses");
  assert.equal(adapterForModel(ANTHROPIC_MODEL).api, "anthropic-messages");
  assert.equal(adapterForModel({ id: "x", api: "something-else" }).api, "openai-completions");
  assert.equal(adapterForModel(undefined).api, "openai-completions");

  // A routed request uses the endpoint of the resolved model's protocol.
  const urls = [];
  const routed = createEngineTransportAdapter({
    resolveModel: (id) => ({ chat: CHAT_MODEL, responses: RESPONSES_MODEL, anthropic: ANTHROPIC_MODEL })[id],
    defaultModel: () => CHAT_MODEL,
    getApiKey: () => "routed-key",
    getFetchImpl: () => async (url, init) => {
      urls.push([String(url), init.headers.get("authorization"), init.headers.get("x-api-key")]);
      if (String(url).endsWith("/responses")) {
        return sseResponse(dataFrame({ type: "response.completed", response: { status: "completed", output: [{ type: "message", role: "assistant", content: [{ type: "output_text", text: "R" }] }], usage: { input_tokens: 1, output_tokens: 1 } } }));
      }
      if (String(url).endsWith("/messages")) {
        return sseResponse([
          eventFrame("message_start", { type: "message_start", message: { id: "m", role: "assistant", content: [], usage: { input_tokens: 1 } } }),
          eventFrame("content_block_start", { type: "content_block_start", index: 0, content_block: { type: "text", text: "" } }),
          eventFrame("content_block_delta", { type: "content_block_delta", index: 0, delta: { type: "text_delta", text: "A" } }),
          eventFrame("message_delta", { type: "message_delta", delta: { stop_reason: "end_turn" }, usage: { output_tokens: 1 } }),
          eventFrame("message_stop", { type: "message_stop" }),
        ].join(""));
      }
      return sseResponse([
        dataFrame({ choices: [{ index: 0, delta: { role: "assistant", content: "C" } }] }),
        dataFrame({ choices: [{ index: 0, delta: {}, finish_reason: "stop" }] }),
        "data: [DONE]\n\n",
      ].join(""));
    },
  });

  const readAll = async (modelId) => {
    const events = [];
    for await (const event of routed.stream({ modelId, messages: [{ role: "user", content: "hi" }] })) events.push(event);
    return events;
  };
  assert.equal(finishOf(await readAll("chat")).message.content[0].text, "C");
  assert.equal(finishOf(await readAll("responses")).message.content[0].text, "R");
  assert.equal(finishOf(await readAll("anthropic")).message.content[0].text, "A");
  // A request without a modelId falls back to the default model.
  assert.equal(finishOf(await readAll(undefined)).message.content[0].text, "C");

  assert.deepEqual(urls, [
    ["https://gateway.example.test/v1/chat/completions", "Bearer routed-key", null],
    ["https://gateway.example.test/v1/responses", "Bearer routed-key", null],
    ["http://127.0.0.1:3425/v1/messages", null, "routed-key"],
    ["https://gateway.example.test/v1/chat/completions", "Bearer routed-key", null],
  ]);
});

/* ----------------------------------------------- engine.modelRuntime compat */

test("engine.modelRuntime.streamSimple projects kernel events onto pi's vocabulary", async () => {
  const engine = await createEngine({
    provider: "custom",
    gatewayUrl: "http://127.0.0.1:65500/v1",
    apiKey: "local-key",
    fetchImpl: async () => jsonResponse({ data: [{ id: "local-model", reasoning: false }] }),
  });
  const original = globalThis.fetch;
  const context = { systemPrompt: "sys", messages: [{ role: "user", content: "hi" }], tools: [{ name: "read", description: "read", parameters: { type: "object", properties: {} } }] };
  try {
    globalThis.fetch = async () => sseResponse([
      dataFrame({ choices: [{ index: 0, delta: { role: "assistant", content: "Hel" } }] }),
      dataFrame({ choices: [{ index: 0, delta: { content: "lo" } }] }),
      dataFrame({ choices: [{ index: 0, delta: {}, finish_reason: "stop" }] }),
      dataFrame({ choices: [], usage: { prompt_tokens: 12, completion_tokens: 4, total_tokens: 16 } }),
      "data: [DONE]\n\n",
    ].join(""));

    const events = [];
    for await (const event of engine.modelRuntime.streamSimple(engine.defaultModel, context)) events.push(event);
    assert.deepEqual(types(events), ["start", "text_start", "text_delta", "text_delta", "text_end", "done"]);
    const done = events.at(-1);
    assert.equal(done.message.content[0].text, "Hello");
    assert.equal(done.message.stopReason, "stop");
    assert.equal(done.message.usage.input, 12);
    assert.equal(done.message.usage.output, 4);
    assert.equal(done.message.usage.totalTokens, 16);

    globalThis.fetch = async () => sseResponse([
      dataFrame({ choices: [{ index: 0, delta: { tool_calls: [{ index: 0, id: "call_x", type: "function", function: { name: "read", arguments: "{\"path\":\"a.txt\"}" } }] } }] }),
      dataFrame({ choices: [{ index: 0, delta: {}, finish_reason: "tool_calls" }] }),
      "data: [DONE]\n\n",
    ].join(""));
    const toolEvents = [];
    for await (const event of engine.modelRuntime.streamSimple(engine.defaultModel, context)) toolEvents.push(event);
    const end = toolEvents.find((event) => event.type === "toolcall_end");
    assert.deepEqual([end.toolCall.id, end.toolCall.name, end.toolCall.arguments], ["call_x", "read", { path: "a.txt" }]);
    assert.equal(toolEvents.at(-1).type, "done");
    assert.equal(toolEvents.at(-1).message.stopReason, "toolUse");

    // A model outside the active connection throws synchronously.
    assert.throws(
      () => engine.modelRuntime.streamSimple({ ...engine.defaultModel, baseUrl: "http://127.0.0.1:65500/other" }, context),
      /not registered/,
    );

    // A failing request becomes a pi `error` event instead of a throw.
    globalThis.fetch = async () => jsonResponse({ error: { message: "boom" } }, { status: 500 });
    const failed = [];
    for await (const event of engine.modelRuntime.streamSimple(engine.defaultModel, context)) failed.push(event);
    assert.equal(failed.at(-1).type, "error");
    assert.equal(failed.at(-1).reason, "error");
    assert.match(failed.at(-1).error.errorMessage, /500/);
    const reply = await engine.modelRuntime.completeSimple(engine.defaultModel, context);
    assert.equal(reply.stopReason, "error");
    assert.deepEqual(reply.content, []);
    assert.match(reply.errorMessage, /500/);
  } finally {
    globalThis.fetch = original;
  }
});

/* ------------------------------------------------- engine.modelGateway e2e */

test("engine.modelGateway streams a finish through a local mock server (offline)", async () => {
  const secret = "agentfusion-local-test-key";
  const requests = [];
  const server = http.createServer(async (req, res) => {
    for await (const _chunk of req) {
      /* drain */
    }
    requests.push([req.method, req.url, req.headers.authorization]);
    if (req.url === "/v1/models") {
      res.setHeader("content-type", "application/json");
      res.end(JSON.stringify({ data: [{ id: "local-model", reasoning: false }] }));
      return;
    }
    if (req.url === "/v1/chat/completions") {
      res.setHeader("content-type", "text/event-stream");
      const chunk = { id: "chatcmpl-local", object: "chat.completion.chunk", created: 0, model: "local-model" };
      res.write("data: " + JSON.stringify({ ...chunk, choices: [{ index: 0, delta: { role: "assistant", content: "Hello from" }, finish_reason: null }] }) + "\n\n");
      res.write("data: " + JSON.stringify({ ...chunk, choices: [{ index: 0, delta: { content: " the mock" }, finish_reason: null }] }) + "\n\n");
      res.write("data: " + JSON.stringify({ ...chunk, choices: [{ index: 0, delta: {}, finish_reason: "stop" }] }) + "\n\n");
      res.write("data: " + JSON.stringify({ ...chunk, choices: [], usage: { prompt_tokens: 12, completion_tokens: 4, total_tokens: 16 } }) + "\n\n");
      res.end("data: [DONE]\n\n");
      return;
    }
    res.writeHead(404);
    res.end();
  });
  await new Promise((resolve) => server.listen(0, "127.0.0.1", resolve));
  const base = `http://127.0.0.1:${server.address().port}`;

  try {
    const engine = await createEngine({ provider: "custom", gatewayUrl: `${base}/v1`, apiKey: secret });
    assert.deepEqual(engine.models.map((model) => model.id), ["local-model"]);
    assert.equal(engine.defaultModelId, "local-model");
    assert.equal(typeof engine.modelGateway?.stream, "function");
    assert.equal(typeof engine.modelRuntime?.completeSimple, "function");

    const events = [];
    for await (const event of engine.modelGateway.stream({
      system: "stay brief",
      messages: [{ role: "user", content: "say hello" }],
    })) {
      events.push(event);
    }

    const finish = finishOf(events);
    assert.equal(finish.reason, "stop");
    assert.deepEqual(finish.message.content, [{ type: "text", text: "Hello from the mock" }]);
    assert.equal(finish.message.usage.input, 12);
    assert.equal(finish.message.usage.output, 4);
    assert.equal(finish.message.usage.total, 16);
    assert.equal(types(events).at(-1), "finish");

    assert.deepEqual(requests, [
      ["GET", "/v1/models", `Bearer ${secret}`],
      ["POST", "/v1/chat/completions", `Bearer ${secret}`],
    ]);

    // The compatibility runtime answers pi-shaped calls against the same generation.
    assert.equal(engine.modelRuntime.getModel(PROVIDER_ID, "local-model")?.id, "local-model");
    assert.equal(engine.modelRuntime.getModel("someone-else", "local-model"), undefined);
    const reply = await engine.modelRuntime.completeSimple(engine.defaultModel, { messages: [{ role: "user", content: "hello" }] });
    assert.equal(reply.role, "assistant");
    assert.equal(reply.provider, PROVIDER_ID);
    assert.equal(reply.model, "local-model");
    assert.equal(reply.content.find((block) => block.type === "text")?.text, "Hello from the mock");
    assert.equal(reply.stopReason, "stop");
    assert.equal(reply.usage.input, 12);

    // Stale generations are refused without issuing another request.
    const stale = engine.modelRuntime;
    const before = requests.length;
    assert.throws(() => stale.completeSimple({ ...engine.defaultModel, baseUrl: `${base}/other` }, { messages: [] }), /not registered/);
    assert.equal(requests.length, before);
  } finally {
    server.closeAllConnections();
    await new Promise((resolve) => server.close(resolve));
  }
});

test("三种协议均拒绝把中途断开的 SSE 工具流当成已完成的调用", async () => {
  const cases = [
    [CHAT_MODEL, { choices: [{ delta: { tool_calls: [{ index: 0, id: "a", function: { name: "write", arguments: "{}" } }] } }] }],
    [RESPONSES_MODEL, { type: "response.output_item.added", item: { type: "function_call", call_id: "a", name: "write" } }],
    [ANTHROPIC_MODEL, { type: "content_block_start", index: 0, content_block: { type: "tool_use", id: "a", name: "write", input: {} } }],
  ];
  for (const [model, frame] of cases) {
    const events = await collect(adapterForModel(model), {
      model, request: { messages: [{ role: "user", content: "写文件" }] },
      apiKey: "offline-test", fetchImpl: async () => sseResponse(dataFrame(frame)),
    });
    assert.ok(types(events).includes("tool_call_start"), model.api);
    assert.equal(types(events).includes("finish"), false, model.api);
    assert.match(errorOf(events).message, /中断/);
  }
});
