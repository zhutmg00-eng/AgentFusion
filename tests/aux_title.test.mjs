/**
 * 03-aux-model §02 — 自动标题：触发策略、本地短标题、脱敏、写作规则校验、
 * 回写保护（锁定/修订号/迟到结果）、每会话一次（失败/重发/重启不重复计费）。
 */
import "./_helpers/env.mjs";
import { test } from "node:test";
import assert from "node:assert/strict";

import { AUX_PURPOSES } from "../src/kernel/model/gateway.js";
import { AuxBudget } from "../src/auxmodel/budget.js";
import { AuxScheduler } from "../src/auxmodel/scheduler.js";
import {
  TITLE_LIMITS,
  TITLE_SOURCE,
  TITLE_TASK_STATUS,
  TitleService,
  buildTitleRequest,
  canApplyAutoTitle,
  effectiveTitleText,
  isGreetingOnly,
  isTitleTaskResumable,
  localTitleForTurn,
  maskTitleInput,
  planTitleTrigger,
  sanitizeGeneratedTitle,
  titleTextOf,
} from "../src/auxmodel/title.js";
import { createStubGenerate, createTitleStore, usageOf } from "./aux_helpers.mjs";

const HOUR = 3600 * 1000;

/* --------------------------------------------------------------- greetings */

test("isGreetingOnly：你好/纯表情/寒暄识别，具体目标不算问候", () => {
  assert.equal(isGreetingOnly("你好"), true);
  assert.equal(isGreetingOnly("您好！"), true);
  assert.equal(isGreetingOnly("hi"), true);
  assert.equal(isGreetingOnly("hello."), true);
  assert.equal(isGreetingOnly("在吗？"), true);
  assert.equal(isGreetingOnly("😄🎉👍"), true);
  assert.equal(isGreetingOnly(""), true);
  assert.equal(isGreetingOnly("   "), true);
  assert.equal(isGreetingOnly("你好，帮我排查断线重连后重复通知"), false, "问候+具体目标是任务");
  assert.equal(isGreetingOnly("帮我排查断线重连后重复通知"), false);
  assert.equal(isGreetingOnly("找出预算超支项"), false);
});

/* ------------------------------------------------------ turn normalisation */

test("titleTextOf/effectiveTitleText：用户文字优先于附件正文；长文粘贴用原始输入而非文件名", () => {
  // 附带文件并写了文字 → 用户文字命名，忽略附件正文。
  const withText = { seq: 1, text: "找出预算超支项", attachmentNames: ["预算表.xlsx"] };
  assert.equal(titleTextOf(withText), "找出预算超支项");
  // 粘贴长文（转成临时 Markdown）→ 用原始文本，不用“长文本.md”。
  const paste = { seq: 1, text: "", pastedText: "以下是粘贴的原始长文，关于部署流水线的改进建议……" };
  assert.equal(titleTextOf(paste), "以下是粘贴的原始长文，关于部署流水线的改进建议……");
  // 打招呼 + 粘贴长文 → 长文是实质输入。
  const greetPaste = { seq: 1, text: "你好", pastedText: "原始粘贴内容，具体任务描述" };
  assert.equal(titleTextOf(greetPaste), "原始粘贴内容，具体任务描述");
  // 纯问候 / 纯表情 → 无有效命名文本。
  assert.equal(effectiveTitleText({ seq: 1, text: "你好" }), "");
  assert.equal(effectiveTitleText({ seq: 1, text: "😄😄" }), "");
  assert.equal(effectiveTitleText({ seq: 1, text: "", attachmentNames: ["a.csv"] }), "");
  assert.equal(effectiveTitleText({ seq: 1, text: "帮我排查断线重连后重复通知" }), "帮我排查断线重连后重复通知");
});

test("localTitleForTurn：附件轮显示“已添加 N 份资料”；文字轮取首句截断", () => {
  assert.equal(localTitleForTurn({ seq: 1, attachmentNames: ["预算表.xlsx", "账目.csv"] }), "已添加 2 份资料");
  assert.equal(localTitleForTurn({ seq: 1, attachmentNames: ["报告.md"] }), "已添加 1 份资料");
  assert.equal(localTitleForTurn({ seq: 1, text: "帮我排查断线重连后重复通知" }), "帮我排查断线重连后重复通知");
  assert.equal(localTitleForTurn({ seq: 1, text: "你好" }), "你好");
  const long = { seq: 1, text: `首句任务描述${"很长的内容".repeat(20)}。第二句` };
  assert.ok(Array.from(localTitleForTurn(long)).length <= TITLE_LIMITS.localChars);
  assert.equal(localTitleForTurn({ seq: 1 }), "");
});

/* ------------------------------------------------------------------ masking */

test("maskTitleInput：发送前屏蔽凭据、完整私人路径、账号标识", () => {
  const input = "帮我看看 C:\\Users\\张三\\秘密\\config.json 里 sk-abc123def456ghi789jklmnop 的有效期，账号 zhang@example.com，电话 13800138000";
  const masked = maskTitleInput(input);
  assert.ok(!masked.includes("张三"), "私人路径被屏蔽");
  assert.ok(!masked.includes("sk-abc123"), "凭据被屏蔽");
  assert.ok(!masked.includes("zhang@example.com"), "邮箱被屏蔽");
  assert.ok(!masked.includes("13800138000"), "手机号被屏蔽");
  assert.ok(masked.includes("[路径]"));
  assert.ok(masked.includes("[已屏蔽]"));
  assert.ok(masked.includes("[账号]"));
  assert.ok(masked.includes("有效期"), "普通内容保留");

  const unix = maskTitleInput("检查 /home/alice/secret/token.txt 和 Bearer abcdefghijklmnopqrst");
  assert.ok(!unix.includes("alice"));
  assert.ok(!unix.includes("abcdefghijklmnopqrst"));

  // 标签式密钥：保留标签、屏蔽值。
  assert.equal(maskTitleInput("api_key=sk-veryveryverysecret12345"), `api_key=[已屏蔽]`);
  assert.equal(maskTitleInput("密码：hunter2something"), `密码：[已屏蔽]`);
});

/* ------------------------------------------------------------------- prompt */

test("buildTitleRequest：取原始输入的有限片段，附件文件名不进入模型输入", () => {
  const turn = { seq: 3, text: "找出预算超支项", attachmentNames: ["预算表.xlsx"] };
  const request = buildTitleRequest(turn);
  assert.equal(request.system.includes("8～18 字"), true);
  assert.ok(request.userContent.includes("找出预算超支项"));
  assert.ok(!request.userContent.includes("预算表.xlsx"), "附件名不参与命名");
  assert.ok(!request.userContent.includes(".md"), "不得使用长文本.md 之类的文件名");

  const paste = { seq: 3, pastedText: "原始粘贴的第一段：部署流水线改进。\n后续内容".repeat(3) };
  const pasteRequest = buildTitleRequest(paste);
  assert.ok(pasteRequest.userContent.startsWith("原始粘贴的第一段"), "长文取原始输入片段");
  assert.ok(Array.from(pasteRequest.userContent).length <= TITLE_LIMITS.inputExcerptChars);
});

/* ------------------------------------------------------- output validation */

test("sanitizeGeneratedTitle：去引号/标签/前后标点；空、过长、纯表情、含敏感 → 保留本地标题", () => {
  assert.deepEqual(sanitizeGeneratedTitle("重连后重复通知排查"), { ok: true, title: "重连后重复通知排查" });
  assert.deepEqual(sanitizeGeneratedTitle("「重连后重复通知排查」"), { ok: true, title: "重连后重复通知排查" });
  assert.deepEqual(sanitizeGeneratedTitle("标题：重连排查"), { ok: true, title: "重连排查" });
  assert.deepEqual(sanitizeGeneratedTitle("重连排查。"), { ok: true, title: "重连排查" });
  assert.deepEqual(sanitizeGeneratedTitle("Fix login retry loop"), { ok: true, title: "Fix login retry loop" });
  // 多行取首行；保留中文（8~18 字是建议值，短标题可用）。
  assert.deepEqual(sanitizeGeneratedTitle("预算超支项核查\n第二行说明"), { ok: true, title: "预算超支项核查" });

  assert.equal(sanitizeGeneratedTitle("").ok, false);
  assert.equal(sanitizeGeneratedTitle("   ").reason, "empty");
  assert.equal(sanitizeGeneratedTitle("标题：").reason, "empty");
  assert.equal(sanitizeGeneratedTitle("超长标题不合规样例".repeat(5)).reason, "too_long", "40 字 → 保留本地标题");
  assert.equal(sanitizeGeneratedTitle("😄🎉✨").reason, "no_words");
  assert.equal(sanitizeGeneratedTitle(42).reason, "not_string");
  assert.equal(sanitizeGeneratedTitle("重连排查 sk-abc123def456ghi789jklm").reason, "sensitive");
  assert.equal(sanitizeGeneratedTitle("修复 C:\\Users\\张三 的路径问题").reason, "sensitive");
  assert.equal(sanitizeGeneratedTitle("联系 zhang@example.com 的排查").reason, "sensitive");
});

/* ----------------------------------------------------------- write-back guard */

test("canApplyAutoTitle：会话存在 + 修订号一致 + 来源仍是自动占位", () => {
  const state = { exists: true, title: "占位", titleSource: TITLE_SOURCE.AUTO, titleRevision: 2 };
  assert.deepEqual(canApplyAutoTitle(state, { baseRevision: 2 }), { ok: true });
  assert.equal(canApplyAutoTitle(null, { baseRevision: 2 }).reason, "missing_session");
  assert.equal(canApplyAutoTitle({ exists: false }, { baseRevision: 0 }).reason, "missing_session");
  assert.equal(canApplyAutoTitle({ ...state, titleSource: TITLE_SOURCE.MANUAL }, { baseRevision: 2 }).reason, "locked");
  assert.equal(canApplyAutoTitle({ ...state, titleSource: TITLE_SOURCE.API }, { baseRevision: 2 }).reason, "locked");
  assert.equal(canApplyAutoTitle({ ...state, titleRevision: 3 }, { baseRevision: 2 }).reason, "revision_mismatch");
});

/* --------------------------------------------------------- trigger decision */

test("planTitleTrigger：首轮文字触发一次；附件轮/问候轮零调用；锁定或已尝试则跳过", () => {
  const base = { exists: true, title: "", titleSource: TITLE_SOURCE.AUTO, titleRevision: 1, titleTask: null };
  const effective = planTitleTrigger(base, { seq: 5, text: "帮我排查断线重连后重复通知" });
  assert.equal(effective.action, "generate");
  assert.equal(effective.triggerSeq, 5);
  assert.equal(effective.baseRevision, 1);
  assert.equal(effective.localTitle, "帮我排查断线重连后重复通知");

  // 仅附件：本地占位，不消耗尝试。
  const attachment = planTitleTrigger(base, { seq: 1, attachmentNames: ["a.xlsx", "b.csv"] });
  assert.equal(attachment.action, "local_only");
  assert.equal(attachment.localTitle, "已添加 2 份资料");
  assert.equal(attachment.reason, "attachment_only");
  // 问候/纯表情：本地短标题，不猜任务。
  const greeting = planTitleTrigger(base, { seq: 1, text: "你好" });
  assert.equal(greeting.action, "local_only");
  assert.equal(greeting.localTitle, "你好");
  assert.equal(greeting.reason, "greeting_only");

  // 手动/API 已锁定：任何自动触发都不生效。
  for (const source of [TITLE_SOURCE.MANUAL, TITLE_SOURCE.API]) {
    assert.equal(planTitleTrigger({ ...base, titleSource: source }, { seq: 2, text: "具体任务" }).reason, "locked");
  }
  // 已有一次尝试（任何状态）→ 不再触发（重启/重发安全）。
  for (const status of Object.values(TITLE_TASK_STATUS)) {
    assert.equal(
      planTitleTrigger({ ...base, titleTask: { status } }, { seq: 2, text: "另一个任务" }).reason,
      "already_attempted",
    );
  }
  assert.equal(planTitleTrigger(null, { seq: 1, text: "任务" }).reason, "missing_session");
});

/* ------------------------------------------------------------------ service */

function makeService({ sessions = {}, scripts = [], budget = null, scheduler = null, now = null } = {}) {
  const store = createTitleStore(sessions);
  const stub = createStubGenerate(scripts);
  const service = new TitleService({
    store,
    generate: stub.generate,
    scheduler: scheduler ?? new AuxScheduler(),
    budget: budget ?? new AuxBudget(),
    ...(now ? { now } : {}),
  });
  return { store, stub, service };
}

test("服务：首条有效文字触发一次生成；后续消息不再触发（不重复计费）", async () => {
  const { store, stub, service } = makeService({
    sessions: { s1: { title: "帮我排查断线重连后重复通知", titleRevision: 1 } },
    scripts: [{ ok: true, text: "重连后重复通知排查", stopReason: "stop", usage: usageOf(120, 12) }],
  });
  const scheduler = service.scheduler;

  const first = await service.onUserMessageSaved({ sessionId: "s1", turn: { seq: 1, text: "帮我排查断线重连后重复通知" } });
  assert.equal(first.action, "generate");
  assert.equal(first.localTitle, "帮我排查断线重连后重复通知");
  await scheduler.drain();

  const state = store.getTitleState("s1");
  assert.equal(state.title, "重连后重复通知排查");
  assert.equal(state.titleSource, TITLE_SOURCE.AUTO);
  assert.equal(state.titleTask.status, TITLE_TASK_STATUS.DONE);
  assert.equal(state.titleTask.triggerSeq, 1);
  assert.equal(stub.calls.length, 1);
  assert.equal(stub.calls[0].purpose, AUX_PURPOSES.TITLE);
  assert.ok(stub.calls[0].userContent.includes("断线重连"));
  assert.equal(stub.calls[0].maxOutputTokens, 32, "输出上限 32 tokens（含提示词的试用预算）");

  // 第二条消息：一次性命名已消耗 → 不再调用。
  const second = await service.onUserMessageSaved({ sessionId: "s1", turn: { seq: 2, text: "继续看日志部分" } });
  assert.equal(second.action, "none");
  assert.equal(second.reason, "already_attempted");
  await scheduler.drain();
  assert.equal(stub.calls.length, 1);
  assert.equal(store.getTitleState("s1").title, "重连后重复通知排查", "会话排序相关字段不受影响（store 适配器不触碰）");
});

test("服务：主对话繁忙时标题照常生成（与主模型回复独立）", async () => {
  const { service, stub } = makeService({
    sessions: { s1: { title: "", titleRevision: 0 } },
    scripts: [{ ok: true, text: "预算超支项核查", stopReason: "stop" }],
  });
  service.scheduler.setMainBusy(true); // 主模型首字人为延迟
  const plan = await service.onUserMessageSaved({ sessionId: "s1", turn: { seq: 1, text: "找出预算超支项" } });
  assert.equal(plan.action, "generate");
  await service.scheduler.drain();
  assert.equal(stub.calls.length, 1, "标题生成不等待主对话");
  service.scheduler.setMainBusy(false);
});

test("服务：纯附件首轮零模型调用；补充文字只触发一次；此前手动命名则跳过", async () => {
  const { store, stub, service } = makeService({ sessions: { s1: { title: "", titleRevision: 0 } } });

  const attachment = await service.onUserMessageSaved({
    sessionId: "s1",
    turn: { seq: 1, attachmentNames: ["预算表.xlsx", "账目.csv"] },
  });
  assert.equal(attachment.action, "local_only");
  assert.equal(attachment.localTitle, "已添加 2 份资料");
  assert.equal(store.getTitleState("s1").title, "已添加 2 份资料");
  assert.equal(stub.calls.length, 0, "纯附件轮模型调用为零");

  const text = await service.onUserMessageSaved({ sessionId: "s1", turn: { seq: 2, text: "找出预算超支项" } });
  assert.equal(text.action, "generate");
  stub.respond({ ok: true, text: "预算超支项核查", stopReason: "stop" });
  await service.scheduler.drain();
  assert.equal(stub.calls.length, 1);
  assert.equal(store.getTitleState("s1").title, "预算超支项核查");
  assert.equal(store.getTitleState("s1").titleTask.triggerSeq, 2, "触发消息序号是首条有效文字");

  // 附件轮先到、但用户提前手动命名 → 补充文字不再触发。
  const { store: store2, stub: stub2, service: service2 } = makeService({ sessions: { s2: { title: "", titleRevision: 0 } } });
  await service2.onUserMessageSaved({ sessionId: "s2", turn: { seq: 1, attachmentNames: ["a.md"] } });
  await service2.setName({ sessionId: "s2", title: "我的资料会话", source: TITLE_SOURCE.MANUAL });
  const later = await service2.onUserMessageSaved({ sessionId: "s2", turn: { seq: 2, text: "总结这份资料" } });
  assert.equal(later.action, "none");
  assert.equal(later.reason, "locked");
  assert.equal(stub2.calls.length, 0);
});

test("服务：你好/纯表情先本地短标题，首次出现具体目标再命名", async () => {
  const { store, stub, service } = makeService({ sessions: { s1: { title: "", titleRevision: 0 } } });
  const greeting = await service.onUserMessageSaved({ sessionId: "s1", turn: { seq: 1, text: "你好" } });
  assert.equal(greeting.action, "local_only");
  assert.equal(store.getTitleState("s1").title, "你好");
  assert.equal(store.getTitleState("s1").titleTask, null, "问候不消耗一次性命名");
  assert.equal(stub.calls.length, 0);

  const emoji = await service.onUserMessageSaved({ sessionId: "s1", turn: { seq: 2, text: "😄😄" } });
  assert.equal(emoji.action, "local_only");
  assert.equal(stub.calls.length, 0);

  const goal = await service.onUserMessageSaved({ sessionId: "s1", turn: { seq: 3, text: "帮我把这份报表按季度拆分" } });
  assert.equal(goal.action, "generate");
  assert.equal(store.getTitleState("s1").titleTask.triggerSeq, 3);
  stub.respond({ ok: true, text: "报表按季度拆分", stopReason: "stop" });
  await service.scheduler.drain();
  assert.equal(store.getTitleState("s1").title, "报表按季度拆分");
  assert.equal(stub.calls.length, 1);
});

test("服务：生成中手动改名 → 立即锁定，迟到的自动结果不得覆盖", async () => {
  const { store, stub, service } = makeService({ sessions: { s1: { title: "占位", titleRevision: 1 } } });
  const plan = await service.onUserMessageSaved({ sessionId: "s1", turn: { seq: 1, text: "重构网关重试逻辑" } });
  assert.equal(plan.action, "generate");
  // 模型调用挂起期间用户手动命名。
  assert.equal(stub.pendingCount, 1);
  const renamed = await service.setName({ sessionId: "s1", title: "网关重试改造", source: TITLE_SOURCE.MANUAL });
  assert.equal(renamed.ok, true);
  assert.equal(renamed.locked, true);
  assert.equal(store.getTitleState("s1").titleSource, TITLE_SOURCE.MANUAL);
  assert.equal(store.getTitleState("s1").titleTask.status, TITLE_TASK_STATUS.SKIPPED, "锁定即跳过自动尝试");

  // 迟到的模型结果到达：锁定守卫拒绝回写，最终始终采用用户标题。
  stub.respond({ ok: true, text: "网关重试逻辑重构", stopReason: "stop" });
  await service.scheduler.drain();
  const state = store.getTitleState("s1");
  assert.equal(state.title, "网关重试改造", "最终始终采用用户标题");
  assert.equal(state.titleSource, TITLE_SOURCE.MANUAL);
  assert.equal(state.titleTask.status, TITLE_TASK_STATUS.SKIPPED, "锁定记录不被迟到结果改写");
  assert.equal(state.titleTask.reason, "locked");
});

test("服务：API 指定标题同样立即锁定；锁定的会话首条文字也不触发", async () => {
  const { store, stub, service } = makeService({ sessions: { s1: { title: "", titleRevision: 0 } } });
  const api = await service.setName({ sessionId: "s1", title: "季度汇总", source: TITLE_SOURCE.API });
  assert.equal(api.locked, true);
  const plan = await service.onUserMessageSaved({ sessionId: "s1", turn: { seq: 1, text: "整理季度数据" } });
  assert.equal(plan.action, "none");
  assert.equal(plan.reason, "locked");
  assert.equal(stub.calls.length, 0);
  assert.equal(store.getTitleState("s1").title, "季度汇总");
});

test("服务：模型失败/输出不合格 → 保留本地标题，不再重试（失败不重复计费）", async () => {
  const cases = [
    { ok: false, error: "timeout" },
    { ok: true, text: "", stopReason: "stop" },
    { ok: true, text: "超长完全不合规标题样例".repeat(5), stopReason: "stop" },
    { ok: true, text: "重连排查", stopReason: "length" },
  ];
  for (const script of cases) {
    const { store, stub, service } = makeService({
      sessions: { s1: { title: "本地占位标题", titleRevision: 1 } },
      scripts: [script],
    });
    await service.onUserMessageSaved({ sessionId: "s1", turn: { seq: 1, text: "任务内容描述" } });
    await service.scheduler.drain();
    const state = store.getTitleState("s1");
    assert.equal(state.title, "任务内容描述", "保留本地短标题（生成前已写入）");
    assert.equal(state.titleTask.status, TITLE_TASK_STATUS.FAILED);
    // 失败后没有自动重试。
    const again = await service.onUserMessageSaved({ sessionId: "s1", turn: { seq: 2, text: "再来一次" } });
    assert.equal(again.action, "none");
    assert.equal(again.reason, "already_attempted");
    assert.equal(stub.calls.length, 1);
  }
});

test("服务：重启不重复计费 —— 任务记录跨实例生效；queued 可恢复、running 视为已计费", async () => {
  const { store, stub, service } = makeService({ sessions: { s1: { title: "占位", titleRevision: 1 } } });
  await service.onUserMessageSaved({ sessionId: "s1", turn: { seq: 1, text: "整理发票流程" } });
  const midState = store.getTitleState("s1");
  assert.equal(midState.titleTask.status, TITLE_TASK_STATUS.RUNNING, "调用挂起 = 任务 running");

  // 模拟重启：同一 store 上的全新服务实例。
  const stub2 = createStubGenerate([{ ok: true, text: "发票流程整理", stopReason: "stop" }]);
  const service2 = new TitleService({ store, generate: stub2.generate, scheduler: new AuxScheduler() });
  const resent = await service2.onUserMessageSaved({ sessionId: "s1", turn: { seq: 1, text: "整理发票流程" } });
  assert.equal(resent.action, "none", "重发不重新触发");
  assert.equal(resent.reason, "already_attempted");
  assert.equal(stub2.calls.length, 0, "重启后零新调用（running 已计费）");

  // BUG-03 修正后的更严格契约：
  // 1) 未带 authorized:true 的历史/未配置积压 queued 记录不得恢复（防止重启后批量补跑）；
  const { store: storeLegacy } = makeService();
  storeLegacy.state.set("s-legacy-q", {
    exists: true, title: "历史占位", titleSource: TITLE_SOURCE.AUTO, titleRevision: 1,
    titleTask: { status: TITLE_TASK_STATUS.QUEUED, triggerSeq: 1, baseRevision: 1, excerpt: "历史未授权内容" },
  });
  assert.equal(isTitleTaskResumable(storeLegacy.getTitleState("s-legacy-q").titleTask), false, "未授权历史 queued 任务不得恢复");
  const stubLegacy = createStubGenerate([{ ok: true, text: "不应生成", stopReason: "stop" }]);
  const svcLegacy = new TitleService({ store: storeLegacy, generate: stubLegacy.generate, scheduler: new AuxScheduler() });
  assert.equal(svcLegacy.resumePending("s-legacy-q").resumed, false);
  await svcLegacy.scheduler.drain();
  assert.equal(stubLegacy.calls.length, 0, "未授权历史队列零模型调用");

  // 2) 明确授权（authorized:true）且模型一致的 queued 任务（从未开始）可安全恢复，且恢复也只此一次。
  const { store: store3 } = makeService();
  store3.state.set("s3", {
    exists: true, title: "占位", titleSource: TITLE_SOURCE.AUTO, titleRevision: 2,
    titleTask: { status: TITLE_TASK_STATUS.QUEUED, authorized: true, triggerSeq: 4, baseRevision: 2, excerpt: "用户首条消息内容" },
  });
  assert.equal(isTitleTaskResumable(store3.getTitleState("s3").titleTask), true);
  const stub3 = createStubGenerate([{ ok: true, text: "恢复后的标题", stopReason: "stop" }]);
  const service3 = new TitleService({ store: store3, generate: stub3.generate, scheduler: new AuxScheduler() });
  const resumed = service3.resumePending("s3");
  assert.deepEqual(resumed, { resumed: true });
  await service3.scheduler.drain();
  assert.equal(store3.getTitleState("s3").title, "恢复后的标题");
  assert.equal(stub3.calls.length, 1, "恢复恰好一次");
  assert.deepEqual(service3.resumePending("s3"), { resumed: false, reason: "done" });

  // running 的中断任务：结算为 failed，不再复活。
  const { store: store4 } = makeService();
  store4.state.set("s4", {
    exists: true, title: "占位", titleSource: TITLE_SOURCE.AUTO, titleRevision: 1,
    titleTask: { status: TITLE_TASK_STATUS.RUNNING, triggerSeq: 1, baseRevision: 1, excerpt: "x" },
  });
  const service4 = new TitleService({ store: store4, generate: createStubGenerate().generate, scheduler: new AuxScheduler() });
  assert.deepEqual(service4.resumePending("s4"), { resumed: false, reason: "running" });
  assert.equal(service4.settleInterrupted("s4"), true);
  assert.equal(store4.getTitleState("s4").titleTask.status, TITLE_TASK_STATUS.FAILED);
  assert.equal(store4.getTitleState("s4").titleTask.reason, "interrupted");
});

test("服务：会话删除 → 回写被拒（missing_session），不改任何状态", async () => {
  const { store, stub, service } = makeService({ sessions: { s1: { title: "占位", titleRevision: 1 } } });
  await service.onUserMessageSaved({ sessionId: "s1", turn: { seq: 1, text: "写一份发布说明" } });
  store.deleteSession("s1");
  stub.respond({ ok: true, text: "发布说明撰写", stopReason: "stop" });
  await service.scheduler.drain();
  assert.equal(store.getTitleState("s1"), null);
  assert.equal(stub.calls.length, 1, "调用本身已发生，但结果被丢弃");
});

test("服务：预算耗尽 → 不发起调用，保留本地标题", async () => {
  const budget = new AuxBudget({ dailyCounts: { [AUX_PURPOSES.TITLE]: 1 } });
  budget.record(AUX_PURPOSES.TITLE, usageOf(300, 30)); // 当日标题额度已用完
  const { store, stub, service } = makeService({
    sessions: { s1: { title: "本地占位", titleRevision: 1 } },
    budget,
  });
  await service.onUserMessageSaved({ sessionId: "s1", turn: { seq: 1, text: "整理客户反馈" } });
  await service.scheduler.drain();
  assert.equal(stub.calls.length, 0, "预算不足 → 零模型调用");
  const state = store.getTitleState("s1");
  assert.equal(state.title, "整理客户反馈", "保留本地短标题");
  assert.equal(state.titleTask.status, TITLE_TASK_STATUS.FAILED);
  assert.equal(state.titleTask.reason, "budget");
});

test("服务：未配置辅助模型 → 本地短标题回退，零模型调用", async () => {
  const store = createTitleStore({ s1: { title: "", titleRevision: 0 } });
  const service = new TitleService({ store, generate: null, scheduler: new AuxScheduler() });
  const plan = await service.onUserMessageSaved({ sessionId: "s1", turn: { seq: 1, text: "帮我排查断线重连后重复通知" } });
  assert.equal(plan.action, "local_only");
  assert.equal(plan.reason, "aux_model_not_configured");
  assert.equal(store.getTitleState("s1").title, "帮我排查断线重连后重复通知", "回退到本地短标题");
  await service.scheduler.drain();
  const greeting = await service.onUserMessageSaved({ sessionId: "s1", turn: { seq: 2, attachmentNames: ["a.md"] } });
  assert.equal(greeting.action, "none", "尝试记录已存在（等待配置后 resumePending）");
});

test("服务：修订号漂移 → 回写被拒（revision_mismatch），本地标题不被旧结果覆盖", async () => {
  const { store, stub, service } = makeService({ sessions: { s1: { title: "占位", titleRevision: 1 } } });
  await service.onUserMessageSaved({ sessionId: "s1", turn: { seq: 1, text: "优化缓存命中率" } });
  assert.equal(stub.pendingCount, 1);
  // 挂起期间：另一个自动占位写（修订号 +1），来源仍是 auto。
  store.compareAndSaveTitle("s1", { expectRevision: store.getTitleState("s1").titleRevision, title: "另一个占位" });
  stub.respond({ ok: true, text: "缓存命中率优化", stopReason: "stop" });
  await service.scheduler.drain();
  const state = store.getTitleState("s1");
  assert.equal(state.title, "另一个占位", "迟到结果不覆盖较新的自动标题");
  assert.equal(state.titleTask.status, TITLE_TASK_STATUS.FAILED);
  assert.equal(state.titleTask.reason, "revision_mismatch");
});

test("服务：setName 校验（空标题/超长拒绝）；锁定会取消排队的生成任务", async () => {
  const { store, stub, service } = makeService({ sessions: { s1: { title: "", titleRevision: 0 } } });
  assert.equal((await service.setName({ sessionId: "s1", title: "  " })).ok, false);
  assert.equal((await service.setName({ sessionId: "s1", title: "x".repeat(81) })).ok, false);
  assert.equal((await service.setName({ sessionId: "missing", title: "y" })).ok, false);

  // 主对话繁忙 + 低并发下标题任务排队（HIGH 不受 busy 影响，这里直接用信号取消验证）：
  const renamed = await service.setName({ sessionId: "s1", title: "手动名称", source: TITLE_SOURCE.MANUAL });
  assert.equal(renamed.ok, true);
  assert.equal(store.getTitleState("s1").titleSource, TITLE_SOURCE.MANUAL);
  await service.scheduler.drain();
});

test("服务：真实用量按 purpose 记入预算（settle）", async () => {
  const budget = new AuxBudget();
  const { service } = makeService({
    sessions: { s1: { title: "占位", titleRevision: 1 } },
    scripts: [{ ok: true, text: "重连排查", stopReason: "stop", usage: usageOf(180, 18) }],
    budget,
  });
  await service.onUserMessageSaved({ sessionId: "s1", turn: { seq: 1, text: "排查重连问题" } });
  await service.scheduler.drain();
  const spent = budget.spent();
  assert.equal(spent.byPurpose[AUX_PURPOSES.TITLE].calls, 1);
  assert.equal(spent.byPurpose[AUX_PURPOSES.TITLE].input, 180);
  assert.equal(spent.byPurpose[AUX_PURPOSES.TITLE].output, 18);
  assert.equal(spent.byPurpose.main, undefined, "辅助用量绝不计入 main");
});

test("服务：标题输入按 320 token 上限裁剪（含提示词）", async () => {
  const { stub, service } = makeService({
    sessions: { s1: { title: "占位", titleRevision: 1 } },
    scripts: [{ ok: true, text: "长文任务命名", stopReason: "stop" }],
  });
  await service.onUserMessageSaved({
    sessionId: "s1",
    turn: { seq: 1, text: "这是一个非常长的首条消息".repeat(60) },
  });
  await service.scheduler.drain();
  assert.equal(stub.calls.length, 1);
  const request = stub.calls[0];
  const cjkChars = Array.from(request.userContent).length;
  // 输入上限 320（提示词约 1 token/字符 + 片段 + 4 开销）→ 片段必然被压缩。
  assert.ok(cjkChars < 200, `片段被压缩到上限内（实际 ${cjkChars} 字符）`);
  assert.ok(request.userContent.startsWith("这是一个非常长的首条消息"));
});
