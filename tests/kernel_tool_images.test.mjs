import "./_helpers/env.mjs";
import test from "node:test";
import assert from "node:assert/strict";
import { HarnessRunner } from "../src/harness/runner.js";
import { closeKernelStores } from "../src/harness/kernel_backend.js";
import { createEngineModelGateway } from "../src/kernel/model/engine_transport.js";
import { fetchGatewayModels } from "../src/engine/runtime.js";

const protocols = ["openai-completions", "openai-responses", "anthropic-messages"];
const pixel = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR4nGNg+A8AAQIBAEK+vGgAAAAASUVORK5CYII=";
const image = (data = pixel) => ({ type: "image", mimeType: "image/png", data });
const url = (data) => "data:image/png;base64," + data;

// Only HTTP and the screenshot drivers are fakes. Capture the serialized body
// after model selection, history replay, tool execution and protocol conversion.
function mockEngine(api, input, steps = []) {
  const model = { id: "test-images", api, input, baseUrl: "https://mock.invalid/v1" };
  const engine = { defaultModel: model, getModel: () => model, apiKey: "mock" };
  const bodies = [];
  const fetchImpl = async (_, init) => {
    const calls = steps[bodies.length];
    bodies.push(JSON.parse(init.body));
    if (api === "openai-responses") {
      return Response.json({ status: "completed", output: calls
        ? calls.map(([call_id, name]) => ({ type: "function_call", call_id, name, arguments: "{}" }))
        : [{ type: "message", content: [{ type: "output_text", text: "完成。" }] }] });
    }
    if (api === "anthropic-messages") {
      return Response.json({ stop_reason: calls ? "tool_use" : "end_turn", content: calls
        ? calls.map(([id, name]) => ({ type: "tool_use", id, name, input: {} }))
        : [{ type: "text", text: "完成。" }] });
    }
    const message = calls
      ? { role: "assistant", tool_calls: calls.map(([id, name]) => ({ id, type: "function", function: { name, arguments: "{}" } })) }
      : { role: "assistant", content: "完成。" };
    return Response.json({ choices: [{ message, finish_reason: calls ? "tool_calls" : "stop" }] });
  };
  engine.modelGateway = createEngineModelGateway(engine, { getFetchImpl: () => fetchImpl });
  return { engine, bodies };
}

async function capture(api, input, messages) {
  const { engine, bodies } = mockEngine(api, input);
  for await (const event of engine.modelGateway.stream({ messages })) {
    assert.notEqual(event.type, "error", event.message);
  }
  return bodies[0];
}

for (const api of protocols) {
  test(`${api} — 两轮截图、并行结果顺序、审批与历史隔离`, async (t) => {
    const { engine, bodies } = mockEngine(api, ["text", "image"], [
      [["a", "browser_screenshot"], ["b", "computer_screenshot"]],
      [["a", "browser_screenshot"]],
    ]);
    const desktop = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR4nGOo/w8AAgABf//RyUkAAAAASUVORK5CYII=";
    const next = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR4nGP4/x8AAwAB//wl3FEAAAAASUVORK5CYII=";
    const shots = [pixel, next];
    const approvals = [];
    const runner = new HarnessRunner({
      engine, sessionId: "images-" + api, allowBrowser: true, allowComputer: true, allowSubagents: false,
      approval: { evaluate({ tool }) { approvals.push(tool); return { decision: "allow" }; } },
      automation: {
        browser: { screenshot: async () => ({ base64: shots.shift(), artifactUrl: "/browser.png" }) },
        computer: { screenshot: async () => ({ base64: desktop, artifactUrl: "/desktop.png", origin: { x: -42, y: 0 } }) },
      },
    });
    t.after(() => { runner.dispose(); closeKernelStores(); });
    const result = await runner.run({ prompt: "截图核对" });
    assert.equal(result.error, undefined);
    assert.deepEqual(approvals, ["browser_screenshot", "computer_screenshot", "browser_screenshot"]);
    assert.equal(bodies.length, 3);
    const first = bodies[1];
    const wire = JSON.stringify(first);
    for (const marker of [pixel, desktop]) assert.equal(wire.split(marker).length, 2);
    assert.match(wire, /-42/);
    if (api === "openai-completions") {
      const [a, b, pictures] = first.messages.slice(-3);
      assert.deepEqual([a.role, a.tool_call_id, b.role, b.tool_call_id], ["tool", "a", "tool", "b"]);
      assert.equal(typeof a.content, "string");
      assert.equal(pictures.role, "user");
      assert.match(pictures.content[0].text, /tool_call_id=a/);
      assert.equal(pictures.content[1].image_url.url, url(pixel));
      assert.match(pictures.content[2].text, /tool_call_id=b/);
      assert.equal(pictures.content[3].image_url.url, url(desktop));
    } else if (api === "openai-responses") {
      const outputs = first.input.filter((o) => o.type === "function_call_output");
      assert.deepEqual(outputs.map((o) => o.call_id), ["a", "b"]);
      assert.deepEqual(outputs[0].output.map((p) => p.type), ["input_text", "input_image"]);
      assert.deepEqual(outputs.map((o) => o.output[1].image_url), [url(pixel), url(desktop)]);
    } else {
      const results = first.messages.at(-1).content;
      assert.deepEqual(results.map((r) => [r.type, r.tool_use_id]), [["tool_result", "a"], ["tool_result", "b"]]);
      assert.deepEqual(results[0].content[1], { type: "image", source: { type: "base64", media_type: "image/png", data: pixel } });
      assert.equal(results[1].content[1].source.data, desktop);
    }
    const last = JSON.stringify(bodies[2]);
    assert.ok(last.includes(next) && !last.includes(pixel) && !last.includes(desktop));
    const history = JSON.stringify(runner.session.kernelSession.messagesForModel());
    assert.match(history, /browser\.png/);
    for (const marker of [pixel, desktop, next]) assert.ok(!history.includes(marker));
  });

  test(`${api} — 纯文本模型保留文字，用户和工具图片均有降级说明`, async () => {
    const messages = [
      { role: "user", content: [image()] },
      { role: "assistant", content: [{ type: "tool_call", id: "t", name: "shot", args: {} }] },
      { role: "tool", toolCallId: "t", content: [{ type: "text", text: "/saved.png" }, image()] },
    ];
    const body = await capture(api, ["text"], messages);
    const wire = JSON.stringify(body);
    assert.ok(!wire.includes(pixel));
    assert.match(wire, /saved\.png/);
    assert.equal(wire.match(/未声明视觉输入能力/g)?.length, 2);
    assert.equal(messages[2].content[1].data, pixel);
  });
}

test("Chat — 图片单独返回、重复图片、旧会话与追加用户指令", async () => {
  const call = (id) => ({ type: "tool_call", id, name: "shot", args: {} });
  const shot = (toolCallId, data) => ({ role: "tool", toolCallId, content: [image(data)] });
  const old = Buffer.from("previous image").toString("base64");
  const messages = [
    { role: "assistant", content: [call("old")] }, shot("old", old),
    { role: "assistant", content: [call("first"), call("second")] },
    shot("first", pixel), shot("second", pixel), { role: "user", content: "stop" },
  ];
  const body = await capture("openai-completions", ["image"], messages);
  assert.deepEqual(body.messages.map((m) => m.role), ["assistant", "tool", "assistant", "tool", "tool", "user", "user"]);
  assert.equal(body.messages.at(-1).content, "stop");
  assert.match(body.messages[4].content, /first/);
  assert.equal(JSON.stringify(body).split(pixel).length, 2);
  assert.ok(!JSON.stringify(body).includes(old));
  const unknown = await capture("openai-completions", undefined, messages);
  assert.ok(!JSON.stringify(unknown).includes(pixel));
  assert.match(unknown.messages[3].content, /未声明视觉输入能力/);
});

test("Responses — 超限和无效图片不挤占可用画面，保留图文次序", async () => {
  const content = [
    image("!".repeat(16)), image("A".repeat(6 * 1024 * 1024)), image(),
    { type: "text", text: "next" },
    ...["one", "two", "three", "four"].map((s) => image(Buffer.from(s).toString("base64"))),
  ];
  const body = await capture("openai-responses", ["image"], [{ role: "tool", toolCallId: "x", content }]);
  const parts = body.input[0].output;
  assert.equal(parts.filter((p) => p.type === "input_image").length, 4);
  assert.match(parts[0].text, /无效/);
  assert.match(parts[1].text, /超过/);
  assert.equal(parts[2].image_url, url(pixel));
  assert.equal(parts[3].text, "next");
  assert.match(parts.at(-1).text, /预算/);
});

test("Anthropic — 系统消息、字符串回复、签名和工具错误标记保留", async () => {
  const body = await capture("anthropic-messages", ["image"], [
    { role: "system", content: "system note" },
    { role: "user", content: "start" }, { role: "assistant", content: "ready" },
    { role: "user", content: "go" },
    { role: "assistant", model: "test-images", content: [
      { type: "thinking", text: "plan", signature: "signed" },
      { type: "tool_call", id: "x", name: "shot", args: {} },
    ] },
    { role: "tool", toolCallId: "x", content: [image()], isError: true },
  ]);
  assert.equal(body.system, "system note");
  assert.equal(body.messages[1].content[0].text, "ready");
  assert.deepEqual(body.messages[3].content[0], { type: "thinking", thinking: "plan", signature: "signed" });
  assert.equal(body.messages[4].content[0].is_error, true);
});

test("模型目录 — 显式输入能力优先于模型名称推断", async () => {
  const { models } = await fetchGatewayModels({
    provider: "openai", apiKey: "mock-key",
    fetchImpl: async () => Response.json({ data: [
      { id: "unknown-model", input: ["text", "image/png"] },
      { id: "gpt-4o", input_modalities: ["text"] },
    ] }),
  });
  assert.deepEqual(models.map((m) => m.input), [["text", "image"], ["text"]]);
});
