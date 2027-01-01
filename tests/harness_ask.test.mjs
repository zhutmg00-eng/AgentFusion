/**
 * ask_user / plan / goal 交互范式测试（06-interactive-paradigms.md）。
 * 覆盖：挂起-回答-超时-中止的生命周期、快照字段、工具三条返回路径、
 * 审批分类（任何档位放行）、只读会话不剥离、plan/goal 预设契约、answer 端点。
 */
import "./_helpers/env.mjs";
import { test } from "node:test";
import assert from "node:assert/strict";
import path from "node:path";
import { TEST_DATA_ROOT } from "./_helpers/env.mjs";
import { BrowserManager } from "../src/automation/browser.js";
import { Store } from "../src/store.js";
import { EventBus } from "../src/events.js";
import { HarnessManager } from "../src/harness/manager.js";
import { HarnessSession } from "../src/harness/session.js";
import { HarnessRunner } from "../src/harness/runner.js";
import { askUserTools } from "../src/harness/tools.js";
import { getPreset, HARNESS_PRESETS, presetPrompt } from "../src/harness/presets.js";
import { createApproval } from "../src/approval.js";
import { startServer } from "../src/api/server.js";

function tempStore(name) {
  return new Store(path.join(TEST_DATA_ROOT, "data", name + ".db"));
}

test("ask: 挂起 → pending_asks 进 summary → 回答注入回合", async () => {
  const store = tempStore("ask-lifecycle");
  const events = new EventBus(store);
  const manager = new HarnessManager({ store, events, engine: null });
  const session = manager.create({ session_id: "ask-1", preset: "collaborate" });

  const pending = session._handleAsk({ question: "用哪个数据源？", options: ["A", "B"] });
  const view = session.pendingAsksView();
  assert.equal(view.length, 1);
  assert.equal(view[0].question, "用哪个数据源？");
  assert.deepEqual(view[0].options, ["A", "B"]);
  // summary 广播字段：原生端靠它画「等用户回答」卡。
  assert.equal(session.summary().pending_asks.length, 1);
  // 空选项会被清干净；重复回答同一 id 得到 null。
  const answered = session.answerAsk(view[0].id, " 用 A 数据源 ");
  assert.equal(answered.answer, "用 A 数据源");
  assert.deepEqual(await pending, { status: "answered", text: "用 A 数据源" });
  assert.equal(session.answerAsk(view[0].id, "再来一次"), null, "已回答的 ask 不能重复回答");
  assert.equal(session.pendingAsksView().length, 0);
  store.close();
});

test("ask: 回答 Promise 以 answered 状态与原文返回", async () => {
  const store = tempStore("ask-resolve");
  const events = new EventBus(store);
  const manager = new HarnessManager({ store, events, engine: null });
  const session = manager.create({ session_id: "ask-2", preset: "collaborate" });

  const pending = session._handleAsk({ question: "继续吗？" });
  const [{ id }] = session.pendingAsksView();
  session.answerAsk(id, "继续");
  const res = await pending;
  assert.equal(res.status, "answered");
  assert.equal(res.text, "继续");
  store.close();
});

test("ask: 超时返回明确文案，不悬空", async () => {
  const store = tempStore("ask-timeout");
  const events = new EventBus(store);
  const record = store.upsertHarnessSession({ session_id: "ask-3", preset: "collaborate", settings: {} });
  const session = new HarnessSession({ record, store, events, approvalTimeoutMs: 60 });
  const res = await session._handleAsk({ question: "在吗？" });
  assert.equal(res.status, "timeout");
  assert.match(res.text, /未回应/);
  assert.equal(session.pendingAsksView().length, 0, "超时后视图应清空");
  store.close();
});

test("ask: dispose 与 _settleAsks 把挂起问题统一收口", async () => {
  const store = tempStore("ask-settle");
  const events = new EventBus(store);
  const manager = new HarnessManager({ store, events, engine: null });
  const session = manager.create({ session_id: "ask-4", preset: "collaborate" });
  const pending = session._handleAsk({ question: "问题一" });
  const pending2 = session._handleAsk({ question: "问题二" });
  session._settleAsks("用户已停止本轮。");
  assert.equal((await pending).status, "aborted");
  assert.equal((await pending2).status, "aborted");
  assert.equal(session.pendingAsksView().length, 0);

  const session2 = manager.create({ session_id: "ask-5", preset: "collaborate" });
  const pending3 = session2._handleAsk({ question: "问题三" });
  session2.dispose();
  assert.equal((await pending3).status, "aborted");
  store.close();
});

test("ask: askUserTools 的三条返回路径", async () => {
  const answered = askUserTools({ onAsk: async () => ({ status: "answered", text: "就这么办" }) });
  assert.equal(answered.length, 1);
  assert.equal(answered[0].name, "ask_user");
  const r1 = await answered[0].execute("c1", { question: "怎么做？" });
  assert.match(r1.content[0].text, /就这么办/);

  const timed = askUserTools({ onAsk: async () => ({ status: "timeout", text: "用户未回应（等待超时）。" }) });
  const r2 = await timed[0].execute("c2", { question: "在吗？", options: ["在", "不在"] });
  assert.match(r2.content[0].text, /未回应/);

  await assert.rejects(
    askUserTools({ onAsk: async () => ({}) })[0].execute("c3", { question: "   " }),
    /问题不能为空/,
  );
});

test("ask: 审批任何档位放行 ask_user（效果就是等人）", () => {
  const store = tempStore("ask-approval");
  const appr = createApproval({ store });
  for (const mode of ["yolo", "smart", "ask"]) {
    appr.setMode(mode);
    assert.equal(
      appr.evaluate({ tool: "ask_user", input: { question: "选哪个？" }, ctx: { roomId: "r", botId: "main" } }).decision,
      "allow",
      mode + " 应放行 ask_user",
    );
  }
  store.close();
});

test("plan/goal: 预设契约与话术要点", () => {
  const plan = getPreset("plan");
  assert.ok(plan, "plan 预设存在");
  assert.equal(HARNESS_PRESETS.plan.key, "plan");
  assert.equal(plan.readOnly, false, "plan 不锁定会话只读（首轮只读靠 read_only:turn）");
  assert.equal(plan.allowTaskFileWrite, true, "规划要能保存《计划.md》");
  const planText = presetPrompt(plan);
  assert.match(planText, /第一阶段：规划/);
  assert.match(planText, /ask_user/);
  assert.match(planText, /计划\.md/);
  assert.match(planText, /等待批准/);

  const goal = getPreset("goal");
  assert.ok(goal, "goal 预设存在");
  assert.equal(goal.readOnly, false);
  const goalText = presetPrompt(goal);
  assert.match(goalText, /验收标准/);
  assert.match(goalText, /达标进度/);
  assert.match(goalText, /ask_user/);
  assert.match(goalText, /结果\.md/);
});

test("ask: HTTP answer 端点（200/409/400）与快照字段", async (t) => {
  const store = tempStore("ask-http");
  const server = await startServer({ port: 0, host: "127.0.0.1" });
  t.after(async () => { await server.close(); store.close(); });
  const req = (url, method = "GET", body) => fetch(server.url + url, {
    method, headers: { "Content-Type": "application/json" }, body: body ? JSON.stringify(body) : undefined,
  });

  const created = await req("/api/sessions", "POST", { session_id: "ask-http-1", preset: "collaborate", prompt: "", allow_empty: true });
  assert.equal(created.status, 201);
  const session = server.app.harness.get("ask-http-1");
  assert.ok(session, "会话应存在");

  session._handleAsk({ question: "接口测试：选哪个？", options: ["x", "y"] });
  const [{ id }] = session.pendingAsksView();
  const snap = await (await req("/api/sessions/ask-http-1")).json();
  assert.equal(snap.pending_asks.length, 1);
  assert.equal(snap.pending_asks[0].question, "接口测试：选哪个？");

  // 空回答 400；正确回答 200；重复回答 409。
  assert.equal((await req(`/api/sessions/ask-http-1/asks/${id}/answer`, "POST", { text: "  " })).status, 400);
  const okRes = await req(`/api/sessions/ask-http-1/asks/${id}/answer`, "POST", { text: "选 x" });
  assert.equal(okRes.status, 200);
  assert.equal((await okRes.json()).ask.answer, "选 x");
  assert.equal((await req(`/api/sessions/ask-http-1/asks/${id}/answer`, "POST", { text: "再答" })).status, 409);
  assert.equal((await req("/api/sessions/ask-http-1/asks/ask-nope/answer", "POST", { text: "答" })).status, 409);
});

// 保留真实的工具注册、文件空间、正式交付与状态流，只替换模型调用。
function scriptedRunner(steps) {
  return (options) => {
    const runner = new HarnessRunner(options);
    runner.run = async (turn) => {
      const custom = runner.resolveCustomTools();
      const active = runner.activeToolNames(custom);
      const tools = Object.fromEntries(custom.filter(t => active.includes(t.name)).map(t => [t.name, t]));
      runner._activeTurnContext = { turnId: turn.turnId, onDelivered: turn.onArtifactDelivered };
      const save = (name, content, deliver = true) => tools.task_file_save.execute("save", { name, content, deliver });
      await steps.shift()({ runner, tools, turn, save });
      return { text: "已完成" };
    };
    return runner;
  };
}

test("追问可叠加模式，普通会话和删除不会启动浏览器", async (t) => {
  const store = tempStore("slash-followup");
  const calls = [];
  const browser = new BrowserManager({ binary: "fake", execImpl: async (_, args) => {
    calls.push(args);
    return { stdout: "ok", stderr: "" };
  } });
  const steps = [false, false, true].map(planning => async ({ runner, tools }) => {
    assert.equal(runner.readOnly, planning);
    assert.equal(!!tools.browser_open, !planning);
    assert.ok(tools.ask_user);
  });
  const manager = new HarnessManager({ store, events: new EventBus(store), automation: { browser }, runnerFactory: scriptedRunner(steps) });
  t.after(() => { manager.dispose(); store.close(); });
  const session = manager.create({ session_id: "slash-followup" });
  await assert.rejects(session.say({ content: "/plan" }), /任务内容/);
  for (const [content, expected, goal, plan] of [
    ["/plan/report.md", "/plan/report.md", false, false],
    ["/goal 核对数据", "核对数据", true, false],
    ["/plan 拟定方案", "拟定方案", true, true],
  ]) {
    await session.say({ content });
    await session.waitForIdle();
    assert.equal(session.error || "", "");
    assert.equal(session.messages.filter(m => m.speaker === "user").at(-1).content, expected);
    assert.equal(session.summary().goal_mode, goal);
    assert.equal(session.summary().plan_mode, plan);
    assert.equal(session.summary().plan_pending, false, "尚未交付计划，不显示批准入口");
  }
  assert.equal(steps.length, 0);
  manager.delete("slash-followup");
  await new Promise(resolve => setImmediate(resolve));
  assert.deepEqual(calls, []);
});

test("Plan + Goal: 规划只读，修改后只批准最新版本，执行阶段恢复浏览器并按目标验收", async (t) => {
  const server = await startServer({ port: 0, host: "127.0.0.1" });
  t.after(() => server.close());
  const post = (url, data) => fetch(server.url + "/api/sessions" + url, {
    method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify(data),
  });
  const harness = server.app.harness;
  const planning = async ({ runner, tools, save }, revision) => {
    assert.equal(runner.readOnly, true);
    assert.ok(!tools.browser_open);
    assert.ok(tools.ask_user);
    assert.match(runner.buildSystemPrompt(), /当前仅在计划中明确目标/);
    await save("计划.md", "# 计划\n版本 " + revision + "，第一步整理，第二步核对标准。");
  };
  const steps = [
    ctx => planning(ctx, 1),
    ctx => planning(ctx, 2),
    async ({ runner, tools, save }) => {
      assert.equal(runner.readOnly, false);
      assert.ok(tools.browser_open);
      const prompt = runner.buildSystemPrompt();
      assert.match(prompt, /已批准《计划.md》v2/);
      assert.match(prompt, /达标进度/);
      assert.doesNotMatch(prompt, /第一阶段：规划/);
      await save("结果.md", "# 结果\n已验证通过，证据见附件。");
    },
  ];
  harness._runnerFactory = scriptedRunner(steps);
  assert.equal((await post("", { prompt: "/goal /plan" })).status, 400);
  const settings = { workbench: { approved_plan: true } };
  assert.equal((await post("", { settings: { plan_mode: "false" }, allow_empty: true })).status, 400);
  const created = await post("", { session_id: "dual", settings, prompt: "/plan /goal 整理资料" });
  assert.equal(created.status, 201);
  const session = harness.get("dual");
  await session.waitForIdle();
  assert.equal(session.state, "ready", session.error);
  assert.equal(session.messages[0].content, "整理资料");
  const first = session.summary();
  assert.ok(first.plan_pending && first.plan_mode && first.goal_mode);
  assert.equal((await post("/dual/accept", {})).status, 409);
  assert.equal((await post("/dual/messages", { content: "先修改方案", read_only: false })).status, 202);
  await session.waitForIdle();
  assert.equal(session.state, "ready", session.error);
  assert.equal(session.summary().pending_review.version, 2);
  const approve = binding => post("/dual/messages", { content: "执行", approve_plan: binding });
  assert.equal((await approve(first.pending_review)).status, 409);
  assert.equal((await approve(session.summary().pending_review)).status, 202);
  await session.waitForIdle();
  assert.equal(session.state, "ready", session.error);
  const final = session.summary();
  assert.equal(final.plan_pending, false);
  assert.notEqual(final.pending_review.artifact_id, first.pending_review.artifact_id);
  assert.equal((await approve(first.pending_review)).status, 409);
  assert.equal((await post("/dual/accept", final.pending_review)).status, 200);
  assert.equal(session.state, "accepted");
  assert.equal(steps.length, 0);
});

test("Goal 单独开启直接执行，普通问答不强制验收，ask_user 独立挂载", async (t) => {
  const store = tempStore("goal-independent");
  const steps = [false, true].map(goal => async ({ runner, tools, save }) => {
    assert.equal(runner.readOnly, false);
    assert.equal(runner.buildSystemPrompt().includes("达标进度"), goal);
    assert.ok(tools.ask_user);
    await save("结果.md", "# 报告\n已经逐项核对验收要求，结果通过。");
  });
  const manager = new HarnessManager({ store, events: new EventBus(store), runnerFactory: scriptedRunner(steps) });
  t.after(() => { manager.dispose(); store.close(); });
  for (const goal of [false, true]) {
    const session = manager.create({ settings: { goal_mode: goal } });
    await session.say({ content: "整理资料" });
    await session.waitForIdle();
    assert.equal(session.state, goal ? "ready" : "idle", session.error);
    assert.equal(session.summary().plan_pending, false);
  }
});

test("Plan 独立开启，重启保留待批准状态，未交付的更改不能冒充已审阅版本", async (t) => {
  const store = tempStore("plan-restore");
  const options = { store, events: new EventBus(store), runnerFactory: scriptedRunner([
    async ({ runner, save }) => {
      assert.equal(runner.readOnly, true);
      assert.doesNotMatch(runner.buildSystemPrompt(), /达标进度/);
      await save("计划.md", "# 计划\n一、整理资料，二、检查结果。");
    },
  ]) };
  const manager = new HarnessManager(options);
  const s = manager.create({ preset: "plan" });
  await s.say({ content: "整理资料" });
  await s.waitForIdle();
  assert.equal(s.state, "ready", s.error);
  manager.dispose();
  const restored = await new HarnessManager(options).restore();
  t.after(() => { restored.dispose(); store.close(); });
  const session = restored.get(s.session_id);
  assert.ok(session.summary().plan_pending);
  await session.fileSpace.save({ name: "计划.md", content: "未审阅的新内容", actor: "main" });
  await assert.rejects(session.say({ content: "执行", approvePlan: session.summary().pending_review }), { status: 409 });
});

test("ask_user 等待时暂停空闲计时，回答后继续，手动停止立即清空问题", { timeout: 8000 }, async (t) => {
  const store = tempStore("ask-watchdog");
  const questions = [Promise.withResolvers(), Promise.withResolvers()];
  const results = [];
  const manager = new HarnessManager({ store, events: new EventBus(store), approvalTimeoutMs: 5000,
    runnerFactory: scriptedRunner(questions.map(q => async ({ tools, turn }) => {
      const res = tools.ask_user.execute("ask", { question: "继续吗？" }, turn.signal);
      q.resolve();
      results.push(await res);
    })),
  });
  t.after(() => { manager.dispose(); store.close(); });
  const session = manager.create({ settings: { watchdog_timeout_ms: 1000 } });
  await session.say({ content: "确认一下" });
  await questions[0].promise;
  await new Promise(resolve => setTimeout(resolve, 1200));
  const [ask] = session.summary().pending_asks;
  assert.ok(ask);
  session.answerAsk(ask.id, "继续");
  await session.waitForIdle();
  assert.equal(session.state, "idle", session.error);
  assert.equal(results[0].details.answered, "继续");
  await session.say({ content: "再次确认" });
  await questions[1].promise;
  assert.equal(session.abort(), true);
  await session.waitForIdle();
  assert.equal(results[1].details.status, "aborted");
  assert.deepEqual(session.summary().pending_asks, []);
});
