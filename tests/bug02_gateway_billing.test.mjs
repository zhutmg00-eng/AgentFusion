/**
 * BUG-02 回归测试：真实 ModelGateway 路径的辅助模型计费结算、日预算硬拦截与持久化。
 * 全程使用本地 Fake 协议适配器（零外网、零真实费用），且不绕过 aux.generate。
 */
import "./_helpers/env.mjs";
import assert from "node:assert/strict";
import { test } from "node:test";
import { startServer } from "../src/api/server.js";
import { AUX_PURPOSES, ModelGateway } from "../src/kernel/model/gateway.js";
import { AuxBudget } from "../src/auxmodel/budget.js";
import { closeKernelStores } from "../src/harness/kernel_backend.js";

function httpClient(server) {
  return async (urlPath, method = "GET", body) => {
    const res = await fetch(server.url + urlPath, {
      method,
      ...(body !== undefined ? { headers: { "Content-Type": "application/json" }, body: JSON.stringify(body) } : {}),
    });
    let json = null;
    try { json = await res.json(); } catch { /* ignore */ }
    return { status: res.status, json };
  };
}

async function until(pred, label, timeoutMs = 4000) {
  const deadline = Date.now() + timeoutMs;
  while (Date.now() < deadline) {
    if (pred()) return;
    await new Promise((r) => setTimeout(r, 20));
  }
  throw new Error(`timeout waiting for: ${label}`);
}

/** Build a real ModelGateway engine with a fake protocol adapter that mimics openai_chat/anthropic placeholder cost:0. */
function makeGatewayEngine(onAuxStream) {
  const auxCalls = [];
  const adapter = {
    async *stream(request) {
      if (request.purpose === "main") {
        yield { type: "text_delta", delta: "主模型回复" };
        yield {
          type: "finish",
          message: { role: "assistant", content: [{ type: "text", text: "主模型回复" }], stopReason: "stop", usage: { input: 20, output: 10, total: 30, cost: 0 } },
        };
        return;
      }
      auxCalls.push(request);
      if (onAuxStream) {
        yield* onAuxStream(request, auxCalls.length);
        return;
      }
      // 模拟真实 openai_chat / anthropic 适配器：返回真实 input/output，但 cost 是占位 0。
      const usage = { input: 300, output: 30, total: 330, cost: 0 };
      yield { type: "usage", usage };
      yield { type: "text_delta", delta: "预算结算核对" };
      yield {
        type: "finish",
        message: { role: "assistant", content: [{ type: "text", text: "预算结算核对" }], stopReason: "stop", usage },
      };
    },
  };
  const mainModel = { id: "main-m", provider: "fake", contextWindow: 128000, maxTokens: 4096, reasoning: false };
  const auxModel = { id: "aux-small", provider: "fake", contextWindow: 32000, maxTokens: 1024, reasoning: false };
  const engine = {
    provider: "fake",
    defaultModelId: mainModel.id,
    defaultModel: mainModel,
    models: [mainModel, auxModel],
    modelGateway: new ModelGateway({ adapter, defaultModelId: mainModel.id }),
    getModel: (id) => (id === mainModel.id ? mainModel : id === auxModel.id ? auxModel : null),
    gatewayStatus: { ok: true, error: null },
  };
  return { engine, auxCalls };
}

test("BUG-02: 真实 ModelGateway 路径结算占位 cost=0 用量、触发日金额硬拦截，且重启后保留已消耗额度", async (t) => {
  const { engine, auxCalls } = makeGatewayEngine();
  let server = await startServer({ host: "127.0.0.1", port: 0, engine, skipGateway: true });
  t.after(async () => { if (server) { await server.close(); server = null; } closeKernelStores(); });
  const http = httpClient(server);

  // 配置辅助模型、单价 (1 / 4 per 1M) 与严格日限额 0.0005：
  // 单次标题上限 320/32 → 最坏费用 0.00032 + 0.000128 = 0.000448 ≤ 0.0005；
  // 首次实际消耗 300/30 → 实际费用 0.0003 + 0.00012 = 0.00042；
  // 第二次最坏预估 0.00042 + 0.000448 = 0.000868 > 0.0005 → 必须在调用适配器前被拦截！
  const put = await http("/api/settings", "PUT", {
    aux: {
      modelId: "aux-small",
      budgets: { title: { input: 320, output: 32 } },
      prices: { inputPerMillion: 1, outputPerMillion: 4 },
      moneyLimit: 0.0005,
    },
  });
  assert.equal(put.status, 200);

  // 第 1 次辅助调用
  const s1 = await http("/api/sessions", "POST", { prompt: "请帮我核对本季度预算超支项目" });
  assert.equal(s1.status, 201);
  const sid1 = s1.json.session_id;
  await server.app.harness.get(sid1).waitForIdle();
  await until(() => server.app.store.getTitleState(sid1)?.titleTask?.status === "done", "首次标题完成");

  assert.equal(auxCalls.length, 1, "首次应真实经过 ModelGateway 调一次适配器");
  const settingsAfter1 = await http("/api/settings", "GET");
  const spent1 = settingsAfter1.json.aux.usage.spent;
  assert.equal(spent1.calls, 1, "实际调用 1 次，不得因 settled 提前加入导致 0 记账，也不得双计");
  assert.equal(spent1.input, 300, "应记录真实 input tokens");
  assert.equal(spent1.output, 30, "应记录真实 output tokens");
  assert.ok(Math.abs(spent1.cost - 0.00042) < 1e-9, `应按单价折算实际费用 0.00042，实际 ${spent1.cost}`);

  // 第 2 次辅助调用：必须被预算在调用适配器前硬拦截
  const s2 = await http("/api/sessions", "POST", { prompt: "请帮我梳理另一份供应商对账单" });
  assert.equal(s2.status, 201);
  const sid2 = s2.json.session_id;
  await server.app.harness.get(sid2).waitForIdle();
  await until(() => server.app.store.getTitleState(sid2)?.titleTask?.status === "failed", "第二次标题因预算超限被拦截");
  assert.equal(server.app.store.getTitleState(sid2).titleTask.reason, "budget");
  assert.equal(auxCalls.length, 1, "超限后不得再触发适配器调用");

  // 真实重启服务，验证当日已消耗额度持久化，不会重启归零
  await server.close();
  server = null;
  closeKernelStores();

  const { engine: engine2, auxCalls: auxCalls2 } = makeGatewayEngine();
  const server2 = await startServer({ host: "127.0.0.1", port: 0, engine: engine2, skipGateway: true });
  t.after(async () => { await server2.close(); closeKernelStores(); });
  const http2 = httpClient(server2);

  const settingsAfterReboot = await http2("/api/settings", "GET");
  const spentReboot = settingsAfterReboot.json.aux.usage.spent;
  assert.equal(spentReboot.calls, 1, "重启后当日 calls 不得归零");
  assert.equal(spentReboot.input, 300, "重启后当日 input 不得归零");
  assert.equal(spentReboot.output, 30, "重启后当日 output 不得归零");
  assert.ok(Math.abs(spentReboot.cost - 0.00042) < 1e-9, `重启后当日费用应仍为 0.00042，实际 ${spentReboot.cost}`);

  const s3 = await http2("/api/sessions", "POST", { prompt: "重启后再发一条看是否仍受日限额约束" });
  assert.equal(s3.status, 201);
  const sid3 = s3.json.session_id;
  await server2.app.harness.get(sid3).waitForIdle();
  await until(() => server2.app.store.getTitleState(sid3)?.titleTask?.status === "failed", "重启后仍受日预算硬拦截");
  assert.equal(auxCalls2.length, 0, "重启后余额不足不得再次打到适配器");
});

test("BUG-02: 并发预留防超支、重复 usage 不双计、出错/中止带 usage 仍入账、缺 usage 走保守估价、0 价格 vs 未知价格", async (t) => {
  // 1) 并发预留：额度只够 1 次时，并发第 2 次必须立即被 reserve() 拒绝
  const budget = new AuxBudget({
    prices: { inputPerMillion: 1, outputPerMillion: 4 },
    moneyLimit: 0.0005, // 仅够 1 次 title (最坏 0.000448)
  });
  const r1 = budget.reserve(AUX_PURPOSES.TITLE);
  assert.equal(r1.ok, true);
  const r2 = budget.reserve(AUX_PURPOSES.TITLE);
  assert.equal(r2.ok, false, "在途预留占满额度时，并发第二次预留必须拒绝");
  assert.equal(r2.reason, "money_limit");
  // 结算 r1（provider 传 placeholder cost:0 → 按 prices 折算）
  r1.settle({ input: 300, output: 30, cost: 0 });
  // 重复 settle 必须幂等
  r1.settle({ input: 300, output: 30, cost: 0 });
  assert.equal(budget.spent().calls, 1);
  assert.equal(budget.spent().input, 300);
  assert.ok(Math.abs(budget.spent().cost - 0.00042) < 1e-9);

  // 2) Provider 未返回 usage（null）时不得白嫖记 0：走保守预留值结算
  const noUsageBudget = new AuxBudget({
    prices: { inputPerMillion: 1, outputPerMillion: 4 },
    moneyLimit: 0.0005,
  });
  const rNull = noUsageBudget.reserve(AUX_PURPOSES.TITLE);
  assert.equal(rNull.ok, true);
  rNull.settle(null);
  assert.equal(noUsageBudget.spent().calls, 1);
  assert.ok(noUsageBudget.spent().input > 0, "缺失 usage 时不得按 0 结算绕过限额");
  assert.ok(noUsageBudget.spent().cost > 0, "缺失 usage 时应按保守预估扣减金额");
  assert.equal(noUsageBudget.canAfford(AUX_PURPOSES.TITLE).ok, false, "保守扣减后超限必须拦截下一次");

  // 3) 真实免费模型（prices = {0, 0}）与价格未知（prices = null）区分
  const freeBudget = new AuxBudget({
    prices: { inputPerMillion: 0, outputPerMillion: 0 },
    moneyLimit: 0,
  });
  assert.equal(freeBudget.snapshot().costKnown, true);
  assert.equal(freeBudget.canAfford(AUX_PURPOSES.TITLE).ok, true, "单价明确为 0 的免费模型即使限额为 0 也应放行");

  const unknownPriceBudget = new AuxBudget({ prices: null, moneyLimit: 0.05 });
  assert.equal(unknownPriceBudget.snapshot().costKnown, false);
  assert.equal(unknownPriceBudget.canAfford(AUX_PURPOSES.TITLE).reason, "price_unknown");

  // 4) ModelGateway 在收到 usage 后发生错误/中止，onUsage 仍必须报告真实已消耗用量且只报告一次
  const reported = [];
  const errGw = new ModelGateway({
    adapter: {
      async *stream() {
        yield { type: "usage", usage: { input: 150, output: 10, cost: 0 } };
        yield { type: "error", message: "upstream reset", retryable: true };
      },
    },
    onUsage: (rec) => reported.push(rec),
  });
  const out = await errGw.generateOnce({ messages: [{ role: "user", content: "hi" }], purpose: AUX_PURPOSES.TITLE });
  assert.equal(out.ok, false);
  assert.equal(reported.length, 1, "失败前若已产生 usage，onUsage 必须上报一次防止逃账");
  assert.equal(reported[0].usage.input, 150);
  assert.equal(reported[0].usage.output, 10);

  // 5) 跨日（UTC）清零与持久化存储联动
  let fakeNow = Date.UTC(2026, 11, 30, 23, 59, 0);
  let persisted = null;
  const storage = { load: () => persisted, save: (snap) => { persisted = snap; } };
  const daily = new AuxBudget({
    now: () => fakeNow,
    prices: { inputPerMillion: 1, outputPerMillion: 4 },
    moneyLimit: 0.0005,
    storage,
  });
  const resDay1 = daily.reserve(AUX_PURPOSES.TITLE);
  resDay1.settle({ input: 300, output: 30, cost: 0 });
  assert.ok(persisted && persisted.day === "2026-12-30");
  // 同日重新实例恢复
  const dailyReopen = new AuxBudget({
    now: () => fakeNow,
    prices: { inputPerMillion: 1, outputPerMillion: 4 },
    moneyLimit: 0.0005,
    storage,
  });
  assert.equal(dailyReopen.spent().input, 300);
  // 跨过 UTC 午夜
  fakeNow = Date.UTC(2026, 11, 31, 0, 1, 0);
  assert.equal(dailyReopen.spent().input, 0, "跨 UTC 日界后应清零");
  assert.equal(dailyReopen.canAfford(AUX_PURPOSES.TITLE).ok, true);
});
