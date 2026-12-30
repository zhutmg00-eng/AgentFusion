import "./_helpers/env.mjs";
import test from "node:test";
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";

import { onCleanup, testPath } from "./_helpers/env.mjs";
import { ENTRY_KINDS } from "../src/kernel/contracts.js";
import { SessionStore } from "../src/kernel/session/store.js";
import { KernelSession } from "../src/kernel/session/session.js";
import { createReadTool } from "../src/kernel/tools/builtins/read.js";
import { appendDeferredReminderToPrompt } from "../src/engine/cache_optimizer.js";
import {
  ACTIVE_WORK_FILE,
  COMPACTION_ARCHIVE_DIR,
  COMPACTION_ARCHIVE_POINTER,
  COMPACTION_METADATA_KEY,
  COMPACTION_RESUME_REMINDER_KIND,
  Compactor,
  applyResumeReminder,
  buildResumeReminder,
  createTurnCompactor,
  finalizeSummary,
  writeCompactionArchive,
} from "../src/kernel/context/compactor.js";
import { TokenBudget, estimateTokens, reArmThresholdTokens } from "../src/kernel/context/budget.js";

/* --------------------------------------------------------------- fixtures */

let dbSeq = 0;
/** A real sqlite-backed session whose workspace is a throw-away directory. */
function openSession({ workspace = true } = {}) {
  dbSeq += 1;
  const store = new SessionStore({ dbPath: testPath(`ctx-archive-${dbSeq}.db`) });
  onCleanup(() => store.close());
  const cwd = workspace ? testPath(`ws-${dbSeq}`) : testPath(`missing-ws-${dbSeq}`);
  if (workspace) fs.mkdirSync(cwd, { recursive: true });
  const session = KernelSession.create(store, { id: `ctx:archive_${dbSeq}`, cwd, modelId: "test-model" });
  return { store, session, cwd };
}

const textBlock = (text) => ({ type: "text", text });
const userMessage = (content) => ({ role: "user", content });
const assistantText = (text) => ({ role: "assistant", content: [textBlock(text)], stopReason: "stop" });
const pad = "（这条消息用来占用上下文预算）";

/** History that is clearly over a 1 200-token window: bulky prose that local pruning cannot relieve. */
function seedHistory(session) {
  session.appendMessage(userMessage("把登录页改成深色主题，必须保留无障碍标签" + pad.repeat(60)));
  session.appendMessage({
    role: "assistant",
    content: [{ type: "tool_call", id: "c1", name: "bash", args: { command: "npm test" } }],
  });
  session.appendMessage({
    role: "tool",
    toolCallId: "c1",
    toolName: "bash",
    content: [textBlock("line-1\n" + "x".repeat(3000) + "\nERROR E4242: snapshot mismatch\n" + "y".repeat(3000) + "\nexit code 7")],
  });
  session.appendMessage(assistantText("测试失败了，先看 E4242。" + pad.repeat(60)));
}

const summarizeAs = (text) => async () => ({ summary: text });

const compactionEntries = (session) => session.getBranch().filter((entry) => entry.kind === ENTRY_KINDS.COMPACTION);
const archiveDir = (cwd) => path.join(cwd, ...COMPACTION_ARCHIVE_DIR.split("/"));
/** Archive files (`*.md` other than H-5's rewritten-in-place active-work.md) under a workspace, sorted; [] when the directory does not exist. */
const archiveFiles = (cwd) => (fs.existsSync(archiveDir(cwd))
  ? fs.readdirSync(archiveDir(cwd)).filter((name) => name.endsWith(".md") && name !== path.basename(ACTIVE_WORK_FILE)).sort()
  : []);

/* ------------------------------------------------------------------- H-4 */

test("H-4：压缩前归档被折叠原文，摘要尾部由代码追加归档路径，read 工具可分段回查", async () => {
  const { session, cwd } = openSession();
  seedHistory(session);
  const compactor = new Compactor({
    session, summarize: summarizeAs("目标与约束：\n- 登录页改深色\n未完成事项与下一步：\n- 修复 E4242"),
    contextWindow: 1200, keepRecentMessages: 1, threshold: 0.8,
  });

  const outcome = await compactor.maybeCompact({ system: "sys", tools: [] });
  assert.equal(outcome.compacted, true, outcome.error || outcome.reason);
  const summary = outcome.entry.payload.summary;
  assert.ok(summary.startsWith("目标与约束："), "模型摘要仍是正文开头");

  // entry 文本含归档路径（workspace 相对路径，正斜杠）
  const pointer = summary.split("\n").find((line) => line.startsWith(COMPACTION_ARCHIVE_POINTER));
  assert.ok(pointer, `摘要尾部应有归档指针行，实际：\n${summary}`);
  assert.match(pointer, /可用 read 工具按 offset 分段回查/);
  const relative = outcome.archivePath;
  assert.ok(relative, "outcome 回报 archivePath");
  assert.ok(pointer.includes(relative));
  assert.ok(relative.startsWith(`${COMPACTION_ARCHIVE_DIR}/`));
  assert.match(relative, /ctx_archive_\d+-\d{8}-\d{6}-\d{3}\.md$/, "文件名含 session 标识与时间戳");
  assert.equal(outcome.entry.payload.archivePath, relative);
  assert.equal(summary.split(COMPACTION_ARCHIVE_POINTER).length, 2, "指针只出现一次");

  // 文件存在，且内容包含被折叠原文（工具输出不截断）
  const file = path.join(cwd, ...relative.split("/"));
  assert.ok(fs.existsSync(file), "归档文件应落在 workspace 下");
  const archived = fs.readFileSync(file, "utf8");
  assert.match(archived, /# Compaction archive/);
  assert.match(archived, /必须保留无障碍标签/, "用户原话逐字归档");
  assert.match(archived, /npm test/);
  assert.ok(archived.includes("x".repeat(3000)), "工具输出不截断（前半段）");
  assert.ok(archived.includes("y".repeat(3000)), "工具输出不截断（后半段）");
  assert.match(archived, /ERROR E4242: snapshot mismatch/);
  assert.doesNotMatch(archived, /测试失败了，先看 E4242/, "尾部保留的消息不进归档");

  // read 工具：相对 workspace 的路径直接可读，分段 offset 可回查
  const read = createReadTool(cwd);
  const whole = await read.execute({ path: relative });
  assert.ok(!whole.isError, whole.content?.[0]?.text);
  assert.match(whole.content[0].text, /ERROR E4242/);
  const tail = await read.execute({ path: relative, offset: 8, limit: 3 });
  assert.ok(!tail.isError);
  assert.match(tail.content[0].text.split("\n")[0], /^\s*(8|9|10)\|/, `offset 从第 8 行附近开始：${tail.content[0].text.slice(0, 40)}`);
  assert.ok(tail.content[0].text.split("\n").length <= 5, "limit 生效");

  // 模型看到的也是带指针的摘要
  const forModel = session.messagesForModel();
  assert.ok(forModel[0].content[0].text.includes(relative));
});

test("H-4：每次压缩写一个新归档文件，不覆盖旧归档；没有 workspace 时不写归档也不加指针", async () => {
  const { session, cwd } = openSession();
  seedHistory(session);
  let tick = 0;
  const compactor = new Compactor({
    session, summarize: (n => summarizeAs(`第 ${n} 次摘要`))(0),
    contextWindow: 1200, keepRecentMessages: 1, threshold: 0.8, minStepsBetweenCompactions: 0,
    now: () => new Date(Date.UTC(2030, 0, 2, 3, 4, 5, 6 + (tick += 1))),
  });
  let count = 0;
  compactor.summarize = async () => ({ summary: `第 ${++count} 次摘要` });

  const first = await compactor.maybeCompact();
  assert.equal(first.compacted, true);
  session.appendMessage(userMessage("继续" + pad.repeat(60)));
  const second = await compactor.maybeCompact({ force: true });
  assert.equal(second.compacted, true);
  assert.notEqual(second.archivePath, first.archivePath, "第二次压缩是另一个文件");
  const files = archiveFiles(cwd);
  assert.equal(files.length, 2);
  assert.ok(files.includes(path.basename(first.archivePath)) && files.includes(path.basename(second.archivePath)), "两次压缩的归档文件各自留存");
  assert.ok(fs.existsSync(path.join(archiveDir(cwd), path.basename(first.archivePath))), "旧归档仍在");
  const secondArchive = fs.readFileSync(path.join(cwd, ...second.archivePath.split("/")), "utf8");
  assert.match(secondArchive, /测试失败了/, "第二次归档折叠的是上一次保留的尾部");
  assert.ok(secondArchive.length > 200, "第二次归档非空");
  assert.ok(!secondArchive.includes("第 2 次摘要"), "摘要本身不是原文，不进归档");

  // 同一毫秒内的两次压缩也不会撞名
  const same = writeCompactionArchive({ workspaceRoot: cwd, sessionId: "s", content: "a", now: new Date(0) });
  const same2 = writeCompactionArchive({ workspaceRoot: cwd, sessionId: "s", content: "b", now: new Date(0) });
  assert.notEqual(same, same2);
  assert.equal(fs.readFileSync(path.join(cwd, ...same.split("/")), "utf8"), "a", "excluded create 保证不覆盖");

  // 没有 workspace（目录不存在）或 archive:false → 不写文件、不追加指针、压缩照常成功
  const { session: noWs } = openSession({ workspace: false });
  seedHistory(noWs);
  const bare = new Compactor({ session: noWs, summarize: summarizeAs("只有摘要"), contextWindow: 1200, keepRecentMessages: 1 });
  const outcome = await bare.maybeCompact();
  assert.equal(outcome.compacted, true);
  assert.equal(outcome.archivePath, undefined);
  assert.equal(outcome.entry.payload.summary, "只有摘要");
  assert.ok(!fs.existsSync(path.join(noWs.cwd, ".agentfusion")), "压缩器绝不自行创建 workspace");
  const { session: off } = openSession();
  seedHistory(off);
  const disabled = new Compactor({ session: off, summarize: summarizeAs("关闭归档"), contextWindow: 1200, keepRecentMessages: 1, archive: false });
  const offOutcome = await disabled.maybeCompact();
  assert.equal(offOutcome.compacted, true);
  assert.equal(offOutcome.archivePath, undefined, "archive:false → 不写归档");
  assert.equal(offOutcome.entry.payload.summary, "关闭归档");
  assert.doesNotMatch(offOutcome.entry.payload.summary, new RegExp(COMPACTION_ARCHIVE_POINTER), "archive:false → 摘要无指针");
  // archive:false 只关归档；H-5 的 active-work.md 由 workspaceRoot 控制、照常重写，
  // 所以这里断言的是「除 active-work.md 外没有任何归档文件」，而不是目录不存在。
  assert.deepEqual(archiveFiles(off.cwd), [], "archive:false 时归档目录下没有归档文件");
  const offDir = fs.existsSync(archiveDir(off.cwd)) ? fs.readdirSync(archiveDir(off.cwd)) : [];
  assert.ok(offDir.every((name) => name === path.basename(ACTIVE_WORK_FILE)), `只允许存在 active-work.md，实际：${offDir.join(", ")}`);
});

test("H-4：图片二进制不落盘，摘要模型回显的旧指针会被剥掉，指针只由代码写一次", async () => {
  const { session, cwd } = openSession();
  // messagesForModel() 只重放「最后一次压缩之后」的条目，所以带图片的消息必须放在
  // 旧压缩条目之后，否则它根本不在可折叠的历史里（原先的种子就是这样，导致归档里没有图片）。
  session.append(ENTRY_KINDS.COMPACTION, {
    summary: `旧摘要\n${COMPACTION_ARCHIVE_POINTER}${COMPACTION_ARCHIVE_DIR}/old.md（可用 read 工具按 offset 分段回查）`,
  });
  session.appendMessage(userMessage([textBlock("看截图"), { type: "image", mimeType: "image/png", data: "QUJD".repeat(50) }]));
  session.appendMessage(userMessage("铺垫" + pad.repeat(30)));
  session.appendMessage(assistantText("旧回复"));
  session.appendMessage(userMessage("新要求" + pad.repeat(30)));
  const echoed = `目标与约束：继续\n${COMPACTION_ARCHIVE_POINTER}${COMPACTION_ARCHIVE_DIR}/old.md（可用 read 工具按 offset 分段回查）`;
  const compactor = new Compactor({ session, summarize: summarizeAs(echoed), contextWindow: 1200, keepRecentMessages: 1 });
  const outcome = await compactor.maybeCompact({ force: true });
  assert.equal(outcome.compacted, true, outcome.reason);
  const pointers = outcome.summary.split("\n").filter((line) => line.startsWith(COMPACTION_ARCHIVE_POINTER));
  assert.equal(pointers.length, 1, "模型回显的旧指针被剥掉，只剩代码追加的那一行");
  assert.ok(!pointers[0].includes("old.md"));
  assert.ok(pointers[0].includes(outcome.archivePath), "剩下的那一行指向本次新写的归档");
  const archived = fs.readFileSync(path.join(cwd, ...outcome.archivePath.split("/")), "utf8");
  assert.match(archived, /看截图/, "带图片的用户消息确实在折叠集合里（不是碰巧没归档到）");
  assert.match(archived, /image omitted from archive: \d+ chars/, archived.slice(0, 400));
  assert.ok(!archived.includes("QUJD"), "base64 不进归档");
  assert.doesNotMatch(archived, /新要求/, "尾部保留的消息不进归档");
});

/* ------------------------------------------------------------------- H-5 */

test("H-5：未完成项写入 active-work.md，resume 提醒只发一次、不落库、只挂在临时请求视图上", async () => {
  const { session, cwd, store } = openSession();
  seedHistory(session);
  const gatewayCalls = [];
  const gateway = {
    stream(request) {
      gatewayCalls.push(request);
      return (async function* stream() {
        yield { type: "text_delta", delta: "目标与约束：改深色\n已完成的工作：定位到 E4242\n未完成事项与下一步：\n- 修复 snapshot 断言\n- 重跑 npm test" };
        yield { type: "finish", message: { role: "assistant", stopReason: "stop", content: [textBlock("目标与约束：改深色\n已完成的工作：定位到 E4242\n未完成事项与下一步：\n- 修复 snapshot 断言\n- 重跑 npm test")] } };
      })();
    },
  };
  const model = { id: "test-model", contextWindow: 1400, maxTokens: 200, reserveTokens: 32 };
  const compact = createTurnCompactor({ session, gateway, model });
  const outcome = await compact({ snapshot: session.modelSnapshot(), system: "sys", tools: [] });
  assert.equal(outcome.compacted, true, outcome.error || outcome.reason);

  // active-work.md 只含未完成项
  const activeFile = path.join(cwd, ...ACTIVE_WORK_FILE.split("/"));
  assert.ok(fs.existsSync(activeFile));
  const active = fs.readFileSync(activeFile, "utf8");
  assert.match(active, /# Active work/);
  assert.match(active, /- 修复 snapshot 断言/);
  assert.match(active, /- 重跑 npm test/);
  assert.doesNotMatch(active, /定位到 E4242/, "已完成的工作不进 active-work");

  // 提醒挂在这一次请求视图的合成摘要上（第二个 text part），下一次请求不再有
  const reminder = outcome.resumeReminder;
  assert.ok(reminder, "outcome 带 resumeReminder");
  assert.equal(reminder.kind, COMPACTION_RESUME_REMINDER_KIND);
  assert.match(reminder.content, /不要重新开始/);
  assert.match(reminder.content, /修复 snapshot 断言/);
  const summaryMessage = outcome.messages[0];
  assert.equal(summaryMessage.synthetic, true);
  assert.equal(summaryMessage.content.length, 2, "提醒是合成摘要的额外 text part");
  assert.match(summaryMessage.content[1].text, /<system-reminder>/);
  assert.match(summaryMessage.content[1].text, /\[继续未完成项\]/);
  assert.doesNotMatch(summaryMessage.content[0].text, /system-reminder/, "提醒不混进摘要正文");

  const next = await compact({ snapshot: session.modelSnapshot(), system: "sys", tools: [] });
  assert.equal(next.compacted, false);
  assert.equal(next.resumeReminder, undefined);
  assert.equal(next.messages[0].content.length, 1, "下一轮请求视图不再带提醒");

  // 不落库：分支里没有任何条目的文本含提醒
  const branch = session.getBranch();
  assert.ok(!branch.some((entry) => JSON.stringify(entry.payload).includes("system-reminder")));
  assert.ok(!JSON.stringify(store.getSession(session.id).metadata).includes("system-reminder"));
  assert.ok(gatewayCalls.every((request) => !request.messages.some((m) => JSON.stringify(m).includes("不要重新开始"))),
    "摘要模型调用本身也不带提醒");
});

test("H-5：takeResumeReminder 取一次后清空；applyResumeReminder 不改存储消息，没有合成摘要时原样返回", async () => {
  const { session } = openSession();
  seedHistory(session);
  const compactor = new Compactor({
    session, summarize: summarizeAs("未完成事项与下一步：\n- 补测试"), contextWindow: 1200, keepRecentMessages: 1,
  });
  assert.equal(compactor.takeResumeReminder(), null, "压缩前没有提醒");
  await compactor.maybeCompact();
  const first = compactor.takeResumeReminder();
  assert.ok(first && first.kind === COMPACTION_RESUME_REMINDER_KIND);
  assert.equal(compactor.takeResumeReminder(), null, "只发一次");

  const stored = session.messagesForModel();
  const withReminder = applyResumeReminder(stored, first);
  assert.notEqual(withReminder, stored);
  assert.equal(withReminder.length, stored.length);
  assert.equal(stored[0].content.length, 1, "原视图对象不被改动");
  assert.equal(withReminder[0].content.length, 2);
  assert.deepEqual(withReminder.slice(1), stored.slice(1));
  assert.equal(applyResumeReminder(stored.slice(1), first).length, stored.length - 1, "无合成摘要时原样返回");
  assert.equal(applyResumeReminder(stored, null), stored);

  // 与 harness 的 appendDeferredReminderToPrompt 兼容：entries 形状 { kind, content }
  const prompt = appendDeferredReminderToPrompt("继续", [first]);
  assert.match(prompt, /^继续\n\n<system-reminder>\n\[继续未完成项\] /);
  assert.equal(buildResumeReminder("  "), null);
});

/* ------------------------------------------------------------------- H-6 */

test("H-6：新摘要丢掉 Constraints 段时，补回上一份的 3 条逐字约束行且不超限", () => {
  const previous = "Summary:\n做了一些事。\nConstraints:\n- Never call shell\n- Always ask before delete\n- Use git worktree\n";
  const summary = "目标与约束：改深色\n已完成的工作：定位问题\n未完成事项与下一步：\n- 修复 E4242";
  const out = finalizeSummary({ summary, previous });
  assert.match(out, /^- Never call shell\n- Always ask before delete\n- Use git worktree$/m);
  for (const line of ["- Never call shell", "- Always ask before delete", "- Use git worktree"]) {
    assert.ok(out.split("\n").includes(line), `逐字保留：${line}`);
  }
  assert.ok(out.split("\n").filter(Boolean).length <= 12, `不超限，实际 ${out.split("\n").length} 行`);
  assert.ok(out.indexOf("目标与约束") < out.indexOf("已完成的工作"), "原段落顺序不变");
  assert.match(out, /修复 E4242/);
});

test("H-6：有 Constraints 段时补到段内；同 label 更新过的行不补；缺段用上一份补齐；带上限与预算", () => {
  // 补进已有的 Constraints 段
  const previous = "Constraints:\n- Never call shell\n- 主题色: #3478B8\n- Use git worktree";
  const intoSection = finalizeSummary({
    summary: "目标与约束：\n- 主题色: #112233\n已完成的工作：x",
    previous,
  });
  assert.match(intoSection, /目标与约束：\n- 主题色: #112233\n- Never call shell\n- Use git worktree\n\n已完成的工作：\nx/,
    "同 label 的 `主题色` 已更新不补，其余逐字补回段内");

  // 缺段（已完成的工作 / 关键工具结果）用上一份补齐，顺序在原摘要之后
  const restored = finalizeSummary({
    summary: "未完成事项与下一步：\n- 继续修",
    previous: "目标与约束：\n- 不动 api.js\n已完成的工作：\n- 已改 colors.js\n关键工具结果：\n- npm test 698 通过",
  });
  assert.match(restored, /^目标与约束：\n- 不动 api.js\n\n未完成事项与下一步：\n- 继续修\n\n已完成的工作：\n- 已改 colors.js\n\n关键工具结果：\n- npm test 698 通过$/,
    "上一份 Constraints 段整段消失 → 在最前面重开一段；其余缺段按原摘要之后补齐");
  const noConstraints = finalizeSummary({
    summary: "未完成事项与下一步：\n- 继续修",
    previous: "已完成的工作：\n- 已改 colors.js",
  });
  assert.match(noConstraints, /^未完成事项与下一步：\n- 继续修\n\n已完成的工作：\n- 已改 colors.js$/);

  // 标题行内联的第一项不会被当成标题吞掉
  assert.equal(finalizeSummary({ summary: "已完成的工作：x\nConstraints: - 保持克制" }), "已完成的工作：\nx\n\n目标与约束：\n- 保持克制");
  // 「标题：内联首项」会被刻意规范化成「标题：\n首项」——与上面几处输出格式一致，
  // 这样 extractSummarySection 才能按行稳定解析；正文内容一字不改。
  assert.equal(finalizeSummary({ summary: "目标与约束：用户想改深色，约束：不动 api.js" }), "目标与约束：\n用户想改深色，约束：不动 api.js");

  // 上限：最多 12 行 / 1500 字符；预算：放不下的行不补
  const many = Array.from({ length: 40 }, (_, i) => `- rule ${i}`);
  const capped = finalizeSummary({ summary: "已完成的工作：x", previous: `Constraints:\n${many.join("\n")}` });
  const restoredLines = capped.split("\n").filter((line) => line.startsWith("- rule"));
  assert.equal(restoredLines.length, 12);
  assert.equal(restoredLines[0], "- rule 0", "按顺序保留最早的行");
  const tiny = finalizeSummary({ summary: "已完成的工作：x", previous: "Constraints:\n- Never call shell\n- Use git worktree", maxTokens: 12 });
  assert.ok(!tiny.includes("Never call shell"), "预算不足时宁可不补，也不超预算");
  assert.ok(tiny.length < 80);
  assert.ok(estimateTokens(capped) <= estimateTokens("已完成的工作：x") + 12 * 8 + 20, "补回的行受上限约束");

  // 上一份摘要里的代码家具（摘录块、指针）不会被当成约束补回；新摘要里的回显也被剥掉
  const withFurniture = `目标与约束：\n- 保持克制\n历史用户要求摘录（后续变更优先）\n- 必须跑测试\n${COMPACTION_ARCHIVE_POINTER}${COMPACTION_ARCHIVE_DIR}/a.md（可用 read 工具按 offset 分段回查）`;
  const cleaned = finalizeSummary({ summary: "已完成的工作：x", previous: withFurniture });
  assert.match(cleaned, /目标与约束：\n- 保持克制/);
  assert.doesNotMatch(cleaned, /必须跑测试|历史用户要求摘录|被折叠的原文已归档/);

  // 没有上一份摘要 → 原样（仅剥家具）
  assert.equal(finalizeSummary({ summary: "只有一段" }), "只有一段");
  assert.equal(finalizeSummary({ summary: withFurniture }), "目标与约束：\n- 保持克制");
});

/* ------------------------------------------------------------------- H-7 */

test("H-7 budget：没有 suspension 时决策与原来一致；有 suspension 时 shouldCompact 被压住，直到重新武装", () => {
  const budget = new TokenBudget({ contextWindow: 1000, threshold: 0.8 });
  const messages = [{ role: "user", content: "x".repeat(1000) }];
  const pinned = (tokens) => budget.measure({ messages, lastUsage: { totalPromptTokens: tokens } });
  const plain = pinned(900);
  assert.equal(plain.shouldCompact, true);
  assert.equal(plain.thresholdReached, true);
  assert.equal(plain.suspended, false);
  assert.equal(plain.reArmed, false);

  const suspension = { baselineTokens: 900, contextWindow: 1000 };
  const held = budget.measure({ messages, lastUsage: { totalPromptTokens: 920 }, suspension });
  assert.equal(held.thresholdReached, true, "阈值仍然达到了");
  assert.equal(held.suspended, true);
  assert.equal(held.shouldCompact, false, "suspended 时 shouldCompact 为假");
  assert.equal(held.overBudget, false);

  // 增长 ≥ max(min(50k, 10% 窗口), 25% 基线) → 重新武装
  assert.equal(reArmThresholdTokens({ baselineTokens: 900, contextWindow: 1000 }), Math.min(950, 900 + 225));
  const grown = budget.measure({ messages, lastUsage: { totalPromptTokens: 1125 }, suspension });
  assert.equal(grown.reArmed, true);
  assert.equal(grown.shouldCompact, true);
  // 换窗口（换模型）→ 重新武装；结构性下降（低于阈值 - 10%）→ 解除
  assert.equal(budget.measure({ messages, suspension: { ...suspension, contextWindow: 2000 }, lastUsage: { totalPromptTokens: 920 } }).reArmed, true);
  const dropped = budget.measure({ messages, lastUsage: { totalPromptTokens: 690 }, suspension });
  assert.equal(dropped.thresholdReached, false);
  assert.equal(dropped.reArmed, true);
  // 上限 95% 窗口：基线很高时也不至于永远压住
  assert.equal(reArmThresholdTokens({ baselineTokens: 990, contextWindow: 1000 }), 950);
});

test("H-7 Compactor：压缩后仍超阈值 → suspended，第二次不压；新增超阈值才重新武装；重启后一致", async () => {
  const { session, store } = openSession({ workspace: false });
  for (let i = 0; i < 4; i += 1) session.appendMessage(userMessage(`${i}${pad.repeat(3)}`));
  // 100-token window: the summary itself keeps the post-compaction view above the 50% threshold.
  const compactor = new Compactor({
    session, summarize: summarizeAs("很长的摘要".repeat(5)), contextWindow: 100, keepRecentMessages: 2,
    threshold: 0.5, minStepsBetweenCompactions: 0,
  });
  const first = await compactor.maybeCompact();
  assert.equal(first.compacted, true, first.reason);
  assert.ok(first.measured.shouldCompact);
  const state = store.getSession(session.id).metadata[COMPACTION_METADATA_KEY].suspended;
  assert.ok(state && state.baselineTokens > 0, "suspended + 基线写进 session metadata");
  assert.equal(state.contextWindow, 100);
  assert.equal(state.entryId, first.entry.entryId);

  session.appendMessage(userMessage("短"));
  const second = await compactor.maybeCompact();
  assert.equal(second.measured.thresholdReached, true, "shouldCompact 的原始条件仍为真");
  assert.equal(second.compacted, false, "第二次不压");
  assert.equal(second.reason, "suspended");
  assert.equal(second.measured.suspended, true);
  assert.equal(second.measured.shouldCompact, false);
  assert.equal(compactionEntries(session).length, 1);
  // 防抖边界：「短」带来的增长没有达到重新武装阈值，所以被压住
  const reArmAt = reArmThresholdTokens({ baselineTokens: state.baselineTokens, contextWindow: state.contextWindow });
  assert.ok(second.measured.effectiveTokens < reArmAt,
    `suspended 期间的请求必须低于重新武装阈值 ${reArmAt}，实际 ${second.measured.effectiveTokens}`);

  // 全新 Compactor（重启）读同一 session → 同样 suspended
  const restarted = new Compactor({
    session, summarize: summarizeAs("重启后的摘要"), contextWindow: 100, keepRecentMessages: 2, threshold: 0.5,
    minStepsBetweenCompactions: 0,
  });
  const afterRestart = await restarted.maybeCompact();
  assert.equal(afterRestart.reason, "suspended");
  assert.ok(store.getSession(session.id).metadata[COMPACTION_METADATA_KEY].suspended, "metadata 仍在");

  // 新增超阈值（≥ max(10% 窗口, 25% 基线)）→ 重新武装并压缩，suspended 清除
  session.appendMessage(userMessage("新增大段".repeat(8)));
  const reArmed = await restarted.maybeCompact();
  assert.equal(reArmed.compacted, true, reArmed.reason);
  assert.equal(reArmed.measured.reArmed, true);
  assert.ok(reArmed.measured.effectiveTokens >= reArmAt,
    `重新武装的那一次请求必须达到阈值 ${reArmAt}，实际 ${reArmed.measured.effectiveTokens}`);
  // 这次调用的决策输入是「无 suspended」状态（旧的在压缩前已被解除）……
  assert.equal(reArmed.measured.suspended, false, "重新武装的那一次调用按无 suspended 决策");
  // ……但压缩后的视图若仍超阈值，会按设计写入一份新的 suspended 并绑定到新条目
  // （outcome.suspension 回报的是压缩后的状态，所以不能断言它为空）。
  const renewed = store.getSession(session.id).metadata[COMPACTION_METADATA_KEY].suspended;
  assert.ok(renewed, "压缩后仍超阈值 → 新的 suspended 写入 metadata");
  assert.equal(renewed.entryId, reArmed.entry.entryId, "新 suspended 绑定到新条目");
  assert.notEqual(renewed.entryId, state.entryId, "不再指向旧条目");
  assert.ok(Number.isFinite(renewed.baselineTokens) && renewed.baselineTokens > 0, "新基线来自压缩后的视图");
});

test("H-7 Compactor：压缩后回到阈值以下不设置 suspended；force 不受 suspended 影响；分支回退后 suspended 失效", async () => {
  const { session, store } = openSession({ workspace: false });
  // 每条约 95 token：4 条 ≈ 380，在 400 窗口下过 80% 阈值（320）但未超窗；
  // 压缩后「短摘要 + 2 条尾部」≈ 200，远低于阈值。原先的 pad.repeat(30) 让单条就 ≈ 455，
  // 保留的尾部本身就超窗，压缩器只能报 no_room，根本走不到 suspended 的逻辑。
  for (let i = 0; i < 4; i += 1) session.appendMessage(userMessage(`${i}${pad.repeat(6)}`));
  const compactor = new Compactor({
    session, summarize: summarizeAs("短摘要"), contextWindow: 400, keepRecentMessages: 2, threshold: 0.8,
    minStepsBetweenCompactions: 0,
  });
  const first = await compactor.maybeCompact();
  assert.equal(first.compacted, true, first.reason || first.error);
  assert.ok(first.measured.thresholdReached && !first.measured.overBudget, "压缩前：过阈值但未超窗");
  assert.equal(first.suspension, undefined, "压缩后已低于阈值 → outcome 不带 suspension");
  assert.equal(store.getSession(session.id).metadata[COMPACTION_METADATA_KEY], undefined, "压缩后已低于阈值，不设置 suspended");
  // 用压缩后的真实视图核对「回到阈值以下」这个前提：摘要 + 2 条尾部 ≈ 200 < 320（80% × 400）
  const budget = new TokenBudget({ contextWindow: 400, threshold: 0.8 });
  const post = budget.measure({ messages: session.messagesForModel() });
  assert.equal(post.thresholdReached, false, `压缩后视图应低于阈值，实际 ${post.effectiveTokens} tokens`);
  assert.ok(post.effectiveTokens < 400 * 0.8, `压缩后必须低于阈值 ${400 * 0.8}，实际 ${post.effectiveTokens}`);
  assert.ok(post.effectiveTokens < first.measured.effectiveTokens, "压缩确实缩小了请求");

  // 人为写入 suspended（基线 300：重新武装需要增长到 375），force 仍然压缩
  compactor._writeSuspension({ baselineTokens: 300, entryId: first.entry.entryId });
  session.appendMessage(userMessage("再加一条"));
  session.appendMessage(assistantText("再回复一条"));
  const suspendedView = await compactor.maybeCompact({ lastUsage: { totalPromptTokens: 340 } });
  assert.equal(suspendedView.compacted, false, "非 force 时不重复压缩");
  assert.equal(suspendedView.reason, "suspended");
  assert.equal(suspendedView.measured.suspended, true);
  assert.equal(suspendedView.measured.thresholdReached, true, "阈值本身仍达到，只是被 suspended 压住");
  assert.equal(reArmThresholdTokens({ baselineTokens: 300, contextWindow: 400 }), 375);
  assert.ok(suspendedView.measured.effectiveTokens < 375, "340 未达到重新武装阈值 → 维持 suspended");
  const forced = await compactor.maybeCompact({ force: true });
  assert.equal(forced.compacted, true, forced.reason);
  assert.equal(forced.reason, "force");
  assert.ok(compactionEntries(session).length >= 2, "force 又写入了一条压缩条目");

  // suspended 绑定在「最新的压缩条目」上：分叉 / 回退后最新压缩换了人，旧 suspended 不再生效
  const branch = session.getBranch();
  const latest = branch.findLast((entry) => entry.kind === ENTRY_KINDS.COMPACTION);
  compactor._writeSuspension({ baselineTokens: 50, entryId: "not-on-this-branch" });
  assert.equal(compactor._readSuspension(branch), null, "entryId 不属于当前最新压缩 → 忽略");
  compactor._writeSuspension({ baselineTokens: 50, entryId: latest.entryId });
  assert.equal(compactor._readSuspension(branch)?.baselineTokens, 50, "匹配最新压缩 → 生效");
  // 没有 store 的 session 门面：无法持久化，但绝不抛错
  const fake = { getBranch: () => branch, append: () => ({}), messagesForModel: () => [], record: { metadata: {} } };
  const bare = new Compactor({ session: fake, summarize: summarizeAs("x"), contextWindow: 100 });
  bare._writeSuspension({ baselineTokens: 10 });
  bare._clearSuspension();
});
