/**
 * H-17 wiring — compactor 的 summarizer 请求带 `purpose: "summary"`.
 *
 * The gateway side (`ModelGateway` stamping `request.purpose` onto every usage
 * record) was already in place; the compactor's summarizer never set it, so
 * summary traffic was billed as "main". This drives one real compaction through
 * a real `ModelGateway` and asserts the purpose reaches the adapter AND the
 * usage records.
 */
import "./_helpers/env.mjs";
import { test } from "node:test";
import assert from "node:assert/strict";

import { ModelGateway } from "../src/kernel/model/gateway.js";
import { createGatewaySummarizer } from "../src/kernel/context/compactor.js";

/* ------------------------------------------------------------------ fakes */

/** Adapter that records every request and streams a fixed summary. */
function scriptedAdapter(text = "目标与约束：\n- 完成 X\n未完成事项与下一步：\n- 继续 Y") {
  const calls = [];
  return {
    calls,
    adapter: {
      async *stream(request) {
        calls.push(request);
        yield { type: "usage", usage: { input: 12, output: 3, totalPromptTokens: 12, total: 15, cost: 0, cacheHitRatePct: 0 } };
        yield {
          type: "finish",
          reason: "stop",
          message: { role: "assistant", content: [{ type: "text", text }], stopReason: "stop" },
        };
      },
    },
  };
}

const transcript = [
  { role: "user", content: "把登录页改成深色主题，必须保留无障碍标签" },
  { role: "assistant", content: [{ type: "tool_call", id: "c1", name: "bash", args: { command: "npm test" } }], stopReason: "tool_calls" },
  { role: "tool", toolCallId: "c1", toolName: "bash", content: [{ type: "text", text: "exit code 7" }] },
  { role: "assistant", content: [{ type: "text", text: "测试失败了。" }], stopReason: "stop" },
];

/* ------------------------------------------------------------------- tests */

test("H-17 wire：压缩的 summarizer 请求带 purpose:'summary'，usage 事件与 onUsage 记录都带 purpose", async () => {
  const { adapter, calls } = scriptedAdapter();
  const usageRecords = [];
  const gateway = new ModelGateway({
    adapter,
    defaultModelId: "test-model",
    onUsage: (record) => usageRecords.push(record),
  });
  const summarize = createGatewaySummarizer({ gateway, modelId: "test-model" });

  const result = await summarize({ messages: transcript, reason: "over budget" });

  assert.ok(result.summary.length > 0, "摘要非空");
  assert.equal(calls.length, 1, "一次压缩 = 一次摘要模型调用");
  assert.equal(calls[0].purpose, "summary", "adapter 收到的请求带 purpose:'summary'");
  assert.equal(usageRecords.length, 1);
  assert.equal(usageRecords[0].purpose, "summary", "usage 记录标为 summary");
  assert.equal(usageRecords[0].request.purpose, "summary");
  assert.ok(!result.usage || result.usage.purpose === "summary", "返回给 compactor 的 usage 也带 purpose");
});

test("H-17 wire：多页压缩时每一页请求都带 purpose:'summary'", async () => {
  const { adapter, calls } = scriptedAdapter("摘要");
  const gateway = new ModelGateway({ adapter, defaultModelId: "test-model" });
  // Small page budget → the transcript is split across several summary calls.
  const summarize = createGatewaySummarizer({
    gateway, modelId: "test-model", contextWindow: 400, maxOutputTokens: 64, maxSummaryChars: 64,
  });
  const long = Array.from({ length: 4 }, (_, i) => ({
    role: "user",
    content: `第 ${i} 条很长的用户消息，` + "内容".repeat(40),
  }));
  await summarize({ messages: long });
  assert.ok(calls.length >= 2, `分段成多页（实际 ${calls.length}）`);
  for (const call of calls) assert.equal(call.purpose, "summary");
});
