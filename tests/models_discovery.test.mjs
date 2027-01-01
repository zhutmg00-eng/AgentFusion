import "./_helpers/env.mjs";
import test from "node:test";
import assert from "node:assert/strict";

import {
  inferModelMeta,
  fetchGatewayModels,
  normalizeModel,
} from "../src/engine/runtime.js";
import { HarnessRunner } from "../src/harness/runner.js";

test("backend inferModelMeta recognizes diverse gateway model families and capabilities", () => {
  const cases = [
    ["claude-3.7-sonnet", "claude", "Anthropic Claude", true, true],
    ["openai/gpt-4o", "openai", "OpenAI", false, true],
    ["o3-mini", "openai", "OpenAI", true, true],
    ["gemini-2.5-pro", "gemini", "Google Gemini", true, true],
    ["deepseek-v4.1-flash", "deepseek", "DeepSeek", true, false],
    ["deepseek-r1", "deepseek", "DeepSeek", true, false],
    ["qwen2.5-coder-32b", "qwen", "Qwen 通义", false, false],
    ["kimi-k2", "kimi", "Kimi / Moonshot", true, true],
    ["glm-4.5", "glm", "Zhipu GLM", true, false],
    ["llama-3.3-70b", "llama", "Meta Llama", false, false],
    ["codestral-latest", "mistral", "Mistral", false, false],
    ["grok-3", "grok", "xAI Grok", true, true],
    ["my-internal-llm-v2", "other", "网关模型", false, false],
  ];

  for (const [id, family, familyLabel, reasoning, vision] of cases) {
    const meta = inferModelMeta(id);
    assert.equal(meta.family, family, `family mismatch for ${id}`);
    assert.equal(meta.family_label, familyLabel, `label mismatch for ${id}`);
    assert.equal(meta.reasoning, reasoning, `reasoning mismatch for ${id}`);
    assert.equal(meta.input.includes("image"), vision, `vision mismatch for ${id}`);
    assert.ok(meta.display_name.length > 0, `display_name missing for ${id}`);
  }
});

test("backend fetchGatewayModels parses OpenAI data[], Ollama models[], bare arrays, and string IDs", async () => {
  const openAiPayload = {
    data: [
      { id: "claude-sonnet-4", owned_by: "anthropic", context_length: 200000 },
      { id: "gpt-4o", owned_by: "openai", context_length: 128000 },
      { id: "gemini-2.5-pro", owned_by: "google", context_length: 1000000 },
      { id: "deepseek-v4.1-flash", owned_by: "deepseek", context_length: 128000 },
      { id: "gpt-4o", owned_by: "openai" }, // duplicate should be deduped
    ],
  };

  const r1 = await fetchGatewayModels({
    url: "https://mock-gw.local/v1",
    apiKey: "mock-key",
    fetchImpl: async () => ({
      ok: true,
      status: 200,
      json: async () => openAiPayload,
    }),
  });
  assert.equal(r1.ok, true);
  assert.equal(r1.models.length, 4);
  assert.deepEqual(
    r1.models.map((m) => [m.id, m.family]),
    [
      ["claude-sonnet-4", "claude"],
      ["gpt-4o", "openai"],
      ["gemini-2.5-pro", "gemini"],
      ["deepseek-v4.1-flash", "deepseek"],
    ],
  );

  // Ollama / LiteLLM style { models: [...] } + bare string entries
  const r2 = await fetchGatewayModels({
    url: "https://mock-ollama.local/v1",
    apiKey: "mock-key",
    fetchImpl: async () => ({
      ok: true,
      status: 200,
      json: async () => ({
        models: [
          { name: "qwen2.5-coder:32b" },
          "kimi-k2-0711-preview",
        ],
      }),
    }),
  });
  assert.equal(r2.ok, true);
  assert.equal(r2.models.length, 2);
  assert.equal(r2.models[0].family, "qwen");
  assert.equal(r2.models[1].family, "kimi");

  // normalizeModel preserves dynamic gatewayUrl (mapped onto baseUrl for pi)
  const norm = normalizeModel({ id: "claude-sonnet-4" }, 0, "http://custom-gw:8080/v1");
  assert.equal(norm.baseUrl, "http://custom-gw:8080/v1");
  assert.equal(norm.family, "claude");
  const normOpenAi = normalizeModel({ id: "gpt-4o" }, 0, "http://custom-gw:8080/v1");
  assert.equal(normOpenAi.baseUrl, "http://custom-gw:8080/v1");
  assert.equal(normOpenAi.family, "openai");
});

test("HarnessRunner.setModel hot-swaps the live session model and degrades cleanly without one", async () => {
  const models = { m1: { id: "m1" }, "claude-sonnet-4": { id: "claude-sonnet-4" } };
  const swaps = [];
  const runner = new HarnessRunner({ sessionId: "model-1", engine: { getModel: (id) => models[id] || null } });

  // No live session yet: records the preference and reports that nothing was swapped.
  assert.equal(await runner.setModel("claude-sonnet-4"), false);
  assert.equal(runner.modelId, "claude-sonnet-4");
  assert.equal(await runner.setModel("unknown-model"), false);

  runner.session = { async setModel(model) { swaps.push(model.id); } };
  assert.equal(await runner.setModel("claude-sonnet-4"), true);
  assert.deepEqual(swaps, ["claude-sonnet-4"]);
  assert.equal(await runner.setModel("unknown-model"), false);
  assert.deepEqual(swaps, ["claude-sonnet-4"]);
  runner.dispose();
});
