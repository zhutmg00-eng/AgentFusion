import "./_helpers/env.mjs";
import test from "node:test";
import assert from "node:assert/strict";

import { onCleanup, testPath } from "./_helpers/env.mjs";
import {
  COMPACTION_SUMMARY_PREFIX,
  COMPACTION_DEFAULTS,
  ENTRY_KINDS,
  emptyUsage,
} from "../src/kernel/contracts.js";
import { SessionStore } from "../src/kernel/session/store.js";
import { KernelSession } from "../src/kernel/session/session.js";
import { TurnRunner } from "../src/kernel/turn/runner.js";
import {
  estimateTokens,
  estimateMessageTokens,
  estimateRequestTokens,
  TokenBudget,
  buildSystemPrompt,
  PromptBuilder,
  COMPACTION_SYSTEM_PROMPT,
  createGatewaySummarizer,
  Compactor,
} from "../src/kernel/context/index.js";

/* --------------------------------------------------------------- fixtures */

const textBlock = (text) => ({ type: "text", text });
const usage = (overrides = {}) => ({ ...emptyUsage(), ...overrides });

/** A real sqlite-backed KernelSession (one throw-away db per call). */
let dbSeq = 0;
function openSession() {
  dbSeq += 1;
  const store = new SessionStore({ dbPath: testPath(`context-${dbSeq}.db`) });
  onCleanup(() => store.close());
  const session = KernelSession.create(store, {
    id: `ctx_${dbSeq}`,
    cwd: "/repo",
    modelId: "test-model",
  });
  return { store, session };
}

/** A fake KernelSession (entry list in memory) for pure decision tests. */
function fakeSession() {
  const entries = [];
  return {
    entries,
    getBranch() {
      return entries;
    },
    append(kind, payload) {
      const entry = {
        seq: entries.length + 1,
        sessionId: "fake",
        entryId: `e${entries.length + 1}`,
        parentId: entries.length ? entries[entries.length - 1].entryId : null,
        kind,
        payload,
        createdAt: new Date().toISOString(),
      };
      entries.push(entry);
      return entry;
    },
    appendMessage(message) {
      return this.append(ENTRY_KINDS.MESSAGE, { message });
    },
    messagesForModel() {
      return entries
        .filter((entry) => entry.kind === ENTRY_KINDS.MESSAGE)
        .map((entry) => entry.payload.message);
    },
  };
}

const userMessage = (content) => ({ role: "user", content });
const assistantTextMessage = (text) => ({
  role: "assistant",
  content: [textBlock(text)],
  stopReason: "stop",
});

/** Padding that makes one seeded message cost ≈ 22 tokens (see seedText). */
const SEED_PAD = "（这条消息用来占用上下文预算）";

/** Content of the i-th seeded message. */
const seedText = (prefix, i) => `${prefix}${i}${SEED_PAD}`;

/** Append n alternating user/assistant messages, returning their entryIds. */
function seedMessages(session, count, prefix = "消息") {
  const ids = [];
  for (let i = 0; i < count; i += 1) {
    const text = seedText(prefix, i);
    const message = i % 2 === 0 ? userMessage(text) : assistantTextMessage(text);
    ids.push(session.appendMessage(message).entryId);
  }
  return ids;
}

/** A summarize() stub recording every call. */
function createSummarizer({ summary = "摘要正文", usage: reported = null, error = null } = {}) {
  const calls = [];
  let counter = 0;
  const fn = async (input) => {
    calls.push(input);
    counter += 1;
    if (error) throw error;
    const value = typeof summary === "function" ? summary(input, counter) : summary;
    return { summary: value, ...(reported ? { usage: reported } : {}) };
  };
  fn.calls = calls;
  return fn;
}

/** A scripted gateway: `scripts[i]` is the event list of the i-th call. */
function createGateway(scripts) {
  const calls = [];
  let index = 0;
  return {
    calls,
    stream(request) {
      const script = scripts[index];
      index += 1;
      calls.push(request);
      if (!script) throw new Error(`没有第 ${index} 次模型调用的脚本`);
      return (async function* stream() {
        for (const event of script) {
          if (typeof event === "function") {
            await event(request);
            continue;
          }
          yield event;
        }
      })();
    },
  };
}

const finishEvent = (message) => ({ type: "finish", reason: message.stopReason, message });

/* ------------------------------------------------- §P2-A.1 token estimates */

test("estimateTokens：CJK 每字 1 token，其余每 4 字符 1 token，向上取整", () => {
  assert.equal(estimateTokens(""), 0);
  assert.equal(estimateTokens(null), 0);
  assert.equal(estimateTokens(undefined), 0);
  assert.equal(estimateTokens(123), 0);

  assert.equal(estimateTokens("你好世界"), 4, "4 个汉字 = 4 token");
  assert.equal(estimateTokens("。，"), 2, "全角标点同样按 CJK 计");
  assert.equal(estimateTokens("abcd"), 1);
  assert.equal(estimateTokens("abcde"), 2, "5 个字符 = ceil(1.25)");
  assert.equal(estimateTokens("你好abcd"), 3, "2 CJK + 4 拉丁 = 2 + 1");
  assert.equal(estimateTokens("Hello, 世界!"), 4, "H e l l o , ' ' ! = 8 拉丁 → 2，+ 2 汉字");
});

test("estimateMessageTokens：user / assistant / tool / 图片 / 非法消息", () => {
  // user: 4 + content
  assert.equal(estimateMessageTokens({ role: "user", content: "你好" }), 6);
  assert.equal(estimateMessageTokens({ role: "user", content: "abcd" }), 5);

  // user 数组内容：text 块 + image 块（固定 800）
  const withImage = estimateMessageTokens({
    role: "user",
    content: [textBlock("abcd"), { type: "image", data: "base64", mimeType: "image/png" }],
  });
  assert.equal(withImage, 4 + 1 + COMPACTION_DEFAULTS.imageTokenEstimate);
  assert.equal(withImage, 805);

  // assistant：text + thinking 都按文本计
  assert.equal(estimateMessageTokens(assistantTextMessage("你好")), 6);
  assert.equal(estimateMessageTokens({ role: "assistant", content: [{ type: "thinking", text: "abcd" }] }), 5);
  assert.equal(
    estimateMessageTokens({
      role: "assistant",
      content: [{ type: "thinking", text: "abcd" }, textBlock("你好")],
    }),
    4 + 1 + 2,
  );

  // assistant：tool_call = name + JSON(args) + 8
  // "read_file" = 9 拉丁 → 3；{"path":"a.txt"} = 16 字符 → 4；+8 → 15；+4 基础 = 19
  const toolCall = estimateMessageTokens({
    role: "assistant",
    content: [{ type: "tool_call", id: "c1", name: "read_file", args: { path: "a.txt" } }],
  });
  assert.equal(toolCall, 19);
  assert.equal(
    estimateMessageTokens({ role: "assistant", content: [{ type: "tool_call", id: "c1", name: "t", args: null }] }),
    4 + estimateTokens("t") + estimateTokens("{}") + 8,
  );

  // tool：每块 text / image，再 +8
  assert.equal(
    estimateMessageTokens({ role: "tool", toolName: "bash", content: [textBlock("abcd")], isError: false }),
    4 + 8 + 1,
  );
  assert.equal(
    estimateMessageTokens({
      role: "tool",
      toolName: "screenshot",
      content: [{ type: "image", data: "x", mimeType: "image/png" }],
      isError: false,
    }),
    4 + 8 + 800,
  );

  // 非法 / 空消息
  assert.equal(estimateMessageTokens(null), 4);
  assert.equal(estimateMessageTokens(undefined), 4);
  assert.equal(estimateMessageTokens("你好"), 4);
  assert.equal(estimateMessageTokens({}), 4);
  assert.equal(estimateMessageTokens({ role: "user" }), 4);
  assert.equal(estimateMessageTokens({ role: "assistant", content: [] }), 4);
  assert.equal(estimateMessageTokens({ role: "tool" }), 12, "tool 消息的最小 4 + 8");
});

test("estimateRequestTokens：system + messages + tools（无 tools 时不计）", () => {
  assert.equal(estimateRequestTokens(), 0);
  assert.equal(estimateRequestTokens({}), 0);
  assert.equal(estimateRequestTokens({ tools: [] }), 0, "空 tools 不计 JSON 也不计 8*len");

  const message = { role: "user", content: "abcd" };
  assert.equal(estimateRequestTokens({ system: "abcd" }), 1);
  assert.equal(estimateRequestTokens({ messages: [message] }), 5);
  assert.equal(estimateRequestTokens({ system: "abcd", messages: [message] }), 6);
  assert.equal(
    estimateRequestTokens({ system: "abcd", messages: [message, message], tools: [] }),
    1 + 5 + 5,
  );

  // [{name:"t"}] = `[{"name":"t"}]` = 14 字符 → 4，再加每工具 8
  const tools = [{ name: "t" }];
  assert.equal(
    estimateRequestTokens({ system: "abcd", messages: [message], tools }),
    1 + 5 + estimateTokens(JSON.stringify(tools)) + 8,
  );
  assert.equal(estimateTokens(JSON.stringify(tools)), 4, "[{\"name\":\"t\"}] 共 14 字符");
  assert.equal(
    estimateRequestTokens({ tools: [tools[0], tools[0]] }),
    estimateTokens(JSON.stringify([tools[0], tools[0]])) + 16,
    "8 的结构开销按工具数量叠加",
  );
});

/* --------------------------------------------------------- §P2-A.1 budget */

test("TokenBudget：availableInputTokens / 估算 / lastUsage 取大 / ratio / shouldCompact", () => {
  const budget = new TokenBudget({ contextWindow: 1000, maxOutputTokens: 200, reserveTokens: 50, threshold: 0.8 });
  assert.equal(budget.contextWindow, 1000);
  assert.equal(budget.availableInputTokens, 750);

  // 负的 output / reserve 不会把可用输入抬到 contextWindow 之上
  const clamped = new TokenBudget({ contextWindow: 100, maxOutputTokens: -5, reserveTokens: -7 });
  assert.equal(clamped.availableInputTokens, 100);

  const messages = [userMessage("abcd")];
  const plain = budget.measure({ system: "abcd", messages });
  assert.equal(plain.estimatedTokens, 6);
  assert.equal(plain.measuredTokens, 0);
  assert.equal(plain.effectiveTokens, 6);
  assert.equal(plain.contextWindow, 1000);
  assert.equal(plain.availableInputTokens, 750);
  assert.equal(plain.ratio, 6 / 1000);
  assert.equal(plain.shouldCompact, false);

  // lastUsage.totalPromptTokens 直接取用
  const withTotal = budget.measure({ messages, lastUsage: usage({ totalPromptTokens: 900, input: 10 }) });
  assert.equal(withTotal.estimatedTokens, 5);
  assert.equal(withTotal.measuredTokens, 900);
  assert.equal(withTotal.effectiveTokens, 900, "取估算与实测的较大值");
  assert.equal(withTotal.ratio, 0.9);
  assert.equal(withTotal.shouldCompact, true);

  // 没有 totalPromptTokens 时用 input + cacheRead + cacheWrite
  const withCache = budget.measure({
    messages,
    lastUsage: usage({ totalPromptTokens: 0, input: 100, cacheRead: 200, cacheWrite: 50 }),
  });
  assert.equal(withCache.measuredTokens, 350);
  assert.equal(withCache.effectiveTokens, 350);

  // 全 0 的 usage 视作 0
  const zero = budget.measure({ messages, lastUsage: usage() });
  assert.equal(zero.measuredTokens, 0);
  assert.equal(zero.effectiveTokens, 5);

  // 估算大于实测时以估算为准
  const estimateWins = budget.measure({
    messages: [userMessage("你好".repeat(100))],
    lastUsage: usage({ totalPromptTokens: 10 }),
  });
  assert.equal(estimateWins.estimatedTokens, 204);
  assert.equal(estimateWins.effectiveTokens, 204);

  // 正好等于阈值即触发
  const edge = new TokenBudget({ contextWindow: 100, threshold: 0.8 });
  const atThreshold = edge.measure({ messages: [userMessage("你好".repeat(38))] }); // 4 + 76 = 80
  assert.equal(atThreshold.estimatedTokens, 80);
  assert.equal(atThreshold.ratio, 0.8);
  assert.equal(atThreshold.shouldCompact, true);

  // 未知窗口：ratio 0，永不触发
  const unknown = new TokenBudget({ contextWindow: 0 });
  const measured = unknown.measure({ messages, lastUsage: usage({ totalPromptTokens: 100000 }) });
  assert.equal(measured.effectiveTokens, 100000);
  assert.equal(measured.ratio, 0);
  assert.equal(measured.shouldCompact, false);

  // 默认 threshold 来自 COMPACTION_DEFAULTS
  assert.equal(new TokenBudget().threshold, COMPACTION_DEFAULTS.threshold);
  assert.equal(new TokenBudget({ contextWindow: 10 }).measure().shouldCompact, false);
});

/* ---------------------------------------------------- §P2-A.2 prompt build */

test("buildSystemPrompt：过滤空值、空行连接、首尾 trim", () => {
  assert.equal(buildSystemPrompt([]), "");
  assert.equal(buildSystemPrompt(null), "");
  assert.equal(buildSystemPrompt([null, undefined, "", "   ", "\n\t"]), "");
  assert.equal(buildSystemPrompt(["A", null, "B", undefined, "  "]), "A\n\nB");
  assert.equal(buildSystemPrompt(["  A  ", "B"]), "A  \n\nB");
  assert.equal(buildSystemPrompt(["A", "B", "C"]), "A\n\nB\n\nC");
  assert.equal(buildSystemPrompt(["单个"]), "单个");
});

test("PromptBuilder：parts 保序、section 覆盖保位、空文本等于移除、render 幂等", () => {
  const builder = new PromptBuilder(["角色说明", null, "  "]);
  builder.add("环境信息");
  builder.add("   ");
  builder.setSection("tools", "工具说明");
  builder.setSection("session", "会话信息");
  assert.deepEqual(builder.parts, ["角色说明", "环境信息"]);
  assert.deepEqual(builder.sectionNames, ["tools", "session"]);

  const first = builder.render();
  assert.equal(first, "角色说明\n\n环境信息\n\n工具说明\n\n会话信息");
  assert.equal(builder.render(), first, "重复 render 稳定");
  assert.equal(first, buildSystemPrompt(["角色说明", "环境信息", "工具说明", "会话信息"]));

  // 同名覆盖保持原位置
  builder.setSection("tools", "工具说明 v2");
  assert.deepEqual(builder.sectionNames, ["tools", "session"]);
  assert.equal(builder.render(), "角色说明\n\n环境信息\n\n工具说明 v2\n\n会话信息");

  // 空 / null 文本等价 remove
  builder.setSection("tools", "  ");
  assert.deepEqual(builder.sectionNames, ["session"]);
  assert.equal(builder.render(), "角色说明\n\n环境信息\n\n会话信息");
  builder.setSection("session", null);
  assert.equal(builder.hasSection("session"), false);
  assert.equal(builder.render(), "角色说明\n\n环境信息");
  builder.removeSection("不存在");
  assert.equal(builder.render(), "角色说明\n\n环境信息");

  // 新增 section 排在后面
  builder.setSection("tools", "工具说明 v3");
  builder.setSection("extra", "附加");
  assert.equal(builder.render(), "角色说明\n\n环境信息\n\n工具说明 v3\n\n附加");

  // setParts 只换 parts，不动 sections
  builder.setParts(["新的角色说明"]);
  assert.equal(builder.render(), "新的角色说明\n\n工具说明 v3\n\n附加");
  builder.setParts(["X", "Y"]);
  assert.equal(builder.render(), "X\n\nY\n\n工具说明 v3\n\n附加");

  // clone 互不影响
  const clone = builder.clone();
  clone.setSection("extra", "克隆覆盖");
  assert.equal(builder.render(), "X\n\nY\n\n工具说明 v3\n\n附加");
  assert.equal(clone.render(), "X\n\nY\n\n工具说明 v3\n\n克隆覆盖");
});

/* ------------------------------------------- §P2-A.3 gateway summarizer */

test("createGatewaySummarizer：text_delta 累积 + finish 的 usage", async () => {
  const reported = usage({ input: 42, output: 7, totalPromptTokens: 42 });
  const gateway = createGateway([
    [
      { type: "text_delta", delta: "摘要" },
      { type: "text_delta", delta: "正文" },
      { type: "usage", usage: reported },
      finishEvent({ role: "assistant", content: [textBlock("摘要正文")], stopReason: "stop" }),
    ],
  ]);
  const summarize = createGatewaySummarizer({ gateway, modelId: "sum-model" });

  const result = await summarize({ messages: [userMessage("你好"), assistantTextMessage("世界")], reason: "auto" });

  assert.equal(result.summary, "摘要正文");
  assert.deepEqual(result.usage, reported);

  assert.equal(gateway.calls.length, 1);
  const request = gateway.calls[0];
  assert.equal(request.modelId, "sum-model");
  assert.equal(request.system, COMPACTION_SYSTEM_PROMPT);
  assert.deepEqual(request.tools, []);
  assert.equal(request.thinkingLevel, "off");
  assert.equal(request.messages.length, 1);
  assert.equal(request.messages[0].role, "user");
  assert.ok(request.messages[0].content.includes("[user] 你好"));
  assert.ok(request.messages[0].content.includes("[assistant] 世界"));
  assert.ok(request.messages[0].content.includes("压缩原因：auto"));
  assert.equal(typeof request.messages[0].timestamp, "number");
});

test("createGatewaySummarizer：signal 可选透传", async () => {
  const script = [{ type: "text_delta", delta: "摘要" }, finishEvent({ role: "assistant", content: [], stopReason: "stop" })];
  const gateway = createGateway([script, script]);
  const summarize = createGatewaySummarizer({ gateway, modelId: "m" });
  const controller = new AbortController();

  await summarize({ messages: [userMessage("hi")], signal: controller.signal });
  assert.equal(gateway.calls[0].signal, controller.signal);

  await summarize({ messages: [userMessage("hi")] });
  assert.equal("signal" in gateway.calls[1], false, "没有 signal 时不塞该字段");
});

test("createGatewaySummarizer：没有 text_delta 时用 finish.message 的文本", async () => {
  const reported = usage({ input: 9, output: 3, totalPromptTokens: 9 });
  const gateway = createGateway([
    [
      { type: "usage", usage: reported },
      finishEvent({ role: "assistant", content: [textBlock("来自 finish")], stopReason: "stop" }),
    ],
  ]);
  const summarize = createGatewaySummarizer({ gateway, modelId: "m" });

  const result = await summarize({ messages: [userMessage("hi")] });
  assert.equal(result.summary, "来自 finish");
  assert.deepEqual(result.usage, reported, "usage 从 finish.message 兜底");
});

test("createGatewaySummarizer：error 事件 → 抛错；空摘要 → 空字符串", async () => {
  const failing = createGateway([[{ type: "error", message: "模型炸了", retryable: false }]]);
  const summarizeError = createGatewaySummarizer({ gateway: failing, modelId: "m" });
  await assert.rejects(
    () => summarizeError({ messages: [userMessage("hi")] }),
    /模型炸了/,
  );

  const silent = createGateway([[finishEvent({ role: "assistant", content: [], stopReason: "stop" })]]);
  const summarizeEmpty = createGatewaySummarizer({ gateway: silent, modelId: "m" });
  const empty = await summarizeEmpty({ messages: [userMessage("hi")] });
  assert.equal(empty.summary, "");
  assert.equal(empty.usage, null);

  assert.throws(() => createGatewaySummarizer({ gateway: {}, modelId: "m" }), /stream\(\)/);
  assert.throws(() => createGatewaySummarizer({ modelId: "m" }), /stream\(\)/);
});

test("createGatewaySummarizer：摘要按 maxSummaryChars 截断并加 …", async () => {
  const long = "一二三四五六七八九十".repeat(3); // 30 字
  const gateway = createGateway([
    [{ type: "text_delta", delta: long }, finishEvent({ role: "assistant", content: [], stopReason: "stop" })],
  ]);
  const summarize = createGatewaySummarizer({ gateway, modelId: "m", maxSummaryChars: 12 });

  const result = await summarize({ messages: [userMessage("hi")] });
  assert.ok(result.summary.endsWith("…"), "被截断的摘要带省略号");
  assert.equal(result.summary, `${long.slice(0, 12)}…`);
  assert.ok(result.summary.length <= 13);
});

test("createGatewaySummarizer：transcript 渲染（thinking 丢弃 / tool_call / tool / 图片）", async () => {
  const gateway = createGateway([
    [{ type: "text_delta", delta: "摘要" }, finishEvent({ role: "assistant", content: [], stopReason: "stop" })],
  ]);
  const summarize = createGatewaySummarizer({ gateway, modelId: "m" });
  const longArgs = { command: "x".repeat(400) };
  const longResult = "y".repeat(900);

  await summarize({
    messages: [
      { role: "user", content: [textBlock("看看截图"), { type: "image", data: "aaa", mimeType: "image/png" }] },
      {
        role: "assistant",
        content: [
          { type: "thinking", text: "内心独白不该出现" },
          textBlock("我来跑一下"),
          { type: "tool_call", id: "c1", name: "bash", args: longArgs },
        ],
      },
      { role: "tool", toolCallId: "c1", toolName: "bash", content: [textBlock(longResult)], isError: false },
    ],
    reason: "manual",
  });

  const prompt = gateway.calls[0].messages[0].content;
  assert.ok(prompt.includes("[user] 看看截图"));
  assert.ok(prompt.includes("[image]"));
  assert.ok(!prompt.includes("内心独白不该出现"), "thinking 块不进 transcript");
  assert.ok(prompt.includes("[assistant] 我来跑一下"));
  assert.ok(prompt.includes("bash({"), "tool_call 列成 name(args)");
  assert.ok(prompt.includes("…"), "tool_call 参数被截断");
  assert.ok(!prompt.includes(`"command":"${"x".repeat(201)}`), "参数截断到 200 字");
  assert.ok(prompt.includes("[tool:bash] "));
  assert.ok(prompt.includes(`${"y".repeat(399)}…`), "工具结果截断到 400 字");
  assert.ok(!prompt.includes("y".repeat(500)), "超长工具结果不进 transcript");
  assert.ok(prompt.includes("压缩原因：manual"));
});

test("createGatewaySummarizer：超长 transcript 被截断并写明截断提示", async () => {
  const gateway = createGateway([
    [{ type: "text_delta", delta: "摘要" }, finishEvent({ role: "assistant", content: [], stopReason: "stop" })],
  ]);
  const summarize = createGatewaySummarizer({ gateway, modelId: "m", maxTranscriptChars: 240 });
  const messages = [];
  for (let i = 0; i < 40; i += 1) messages.push(userMessage(`第 ${i} 条：${"内容".repeat(20)}`));

  await summarize({ messages });

  const prompt = gateway.calls[0].messages[0].content;
  assert.ok(prompt.includes("记录已截断"), "必须有截断提示");
  assert.ok(prompt.includes("超过上限 240 字"));
  // 开头与结尾都保留，中间被丢掉
  assert.ok(prompt.includes("第 0 条："));
  assert.ok(prompt.includes("第 39 条："));
  assert.ok(!prompt.includes("第 20 条："), "中间的消息被截掉");
  const transcript = prompt.slice(prompt.indexOf("<<<对话记录开始>>>"), prompt.indexOf("<<<对话记录结束>>>"));
  assert.ok(transcript.length <= 240 + 64, `transcript 应受 maxTranscriptChars 约束，实际 ${transcript.length}`);
});

/* ------------------------------------------------- §P2-A.3 compaction */

test("Compactor 构造校验", () => {
  const { session } = openSession();
  const summarize = createSummarizer();
  assert.throws(() => new Compactor({ summarize, contextWindow: 1000 }), /session/);
  assert.throws(() => new Compactor({ session: {}, summarize, contextWindow: 1000 }), /session/);
  assert.throws(() => new Compactor({ session, contextWindow: 1000 }), /summarize/);
  assert.throws(() => new Compactor({ session, summarize }), /contextWindow/);
  assert.throws(() => new Compactor({ session, summarize, contextWindow: 0 }), /contextWindow/);
  assert.throws(() => new Compactor({ session, summarize, contextWindow: -1 }), /contextWindow/);
  assert.throws(
    () => new Compactor({ session, summarize, contextWindow: 1000, keepRecentMessages: 0 }),
    /keepRecentMessages/,
  );

  const compactor = new Compactor({ session, summarize, contextWindow: 1000 });
  assert.equal(compactor.keepRecentMessages, COMPACTION_DEFAULTS.keepRecentMessages);
  assert.equal(compactor.threshold, COMPACTION_DEFAULTS.threshold);
  assert.equal(compactor.minStepsBetweenCompactions, COMPACTION_DEFAULTS.minStepsBetweenCompactions);
});

test("Compactor：too_short —— 消息数不超过 keepRecentMessages", async () => {
  const { session } = openSession();
  const summarize = createSummarizer();
  const compactor = new Compactor({ session, summarize, contextWindow: 1, keepRecentMessages: 2 });

  const empty = await compactor.maybeCompact({ force: true });
  assert.equal(empty.compacted, false);
  assert.equal(empty.reason, "too_short");

  seedMessages(session, 2);
  const short = await compactor.maybeCompact({ force: true });
  assert.equal(short.compacted, false);
  assert.equal(short.reason, "too_short");
  assert.equal(summarize.calls.length, 0, "too_short 时不调用摘要模型");
  assert.equal(session.getBranch().filter((entry) => entry.kind === ENTRY_KINDS.COMPACTION).length, 0);

  // 非 message 条目不计入消息数
  session.append(ENTRY_KINDS.LABEL, { label: "checkpoint" });
  session.append(ENTRY_KINDS.MODEL_CHANGE, { modelId: "other" });
  const stillShort = await compactor.maybeCompact({ force: true });
  assert.equal(stillShort.reason, "too_short");
});

test("Compactor：below_threshold —— 预算未到阈值，不摘要不写条目", async () => {
  const { session } = openSession();
  const summarize = createSummarizer();
  const compactor = new Compactor({ session, summarize, contextWindow: 1_000_000, keepRecentMessages: 2 });
  seedMessages(session, 4);

  const outcome = await compactor.maybeCompact({ system: "sys", messages: session.messagesForModel() });
  assert.equal(outcome.compacted, false);
  assert.equal(outcome.reason, "below_threshold");
  assert.equal(outcome.measured.shouldCompact, false);
  assert.ok(outcome.measured.estimatedTokens > 0);
  assert.equal(outcome.measured.contextWindow, 1_000_000);
  assert.equal(summarize.calls.length, 0);
  assert.equal(session.getBranch().filter((entry) => entry.kind === ENTRY_KINDS.COMPACTION).length, 0);
});

test("Compactor：正常自动压缩 —— entry / reason / keepFromEntryId / usage / messagesForModel 联动", async () => {
  const { session } = openSession();
  const reported = usage({ input: 120, output: 30, totalPromptTokens: 120 });
  const summarize = createSummarizer({ summary: "压缩后的工作摘要", usage: reported });
  const compactor = new Compactor({ session, summarize, contextWindow: 100, keepRecentMessages: 3, threshold: 0.5 });
  const ids = seedMessages(session, 5); // user0 assistant1 user2 assistant3 user4

  const outcome = await compactor.maybeCompact({ system: "sys", step: 3 });

  assert.equal(outcome.compacted, true);
  assert.equal(outcome.reason, "auto");
  assert.equal(outcome.summary, "压缩后的工作摘要");
  assert.deepEqual(outcome.usage, reported);
  assert.equal(outcome.keepFromEntryId, ids[2], "keepFromEntryId = 末尾 keepRecentMessages 个消息条目的第一个");
  assert.equal(outcome.measured.shouldCompact, true);
  assert.equal(outcome.entry.kind, ENTRY_KINDS.COMPACTION);
  assert.equal(outcome.entry.payload.summary, "压缩后的工作摘要");
  assert.equal(outcome.entry.payload.keepFromEntryId, ids[2]);
  assert.equal(outcome.entry.payload.reason, "auto");
  assert.deepEqual(outcome.entry.payload.usage, reported);

  assert.equal(summarize.calls.length, 1);
  assert.equal(summarize.calls[0].reason, "auto");
  assert.equal(summarize.calls[0].messages.length, 5, "摘要拿到压缩前的完整消息");

  // messagesForModel 联动：摘要（synthetic user） + 尾部保留的 3 条
  const forModel = session.messagesForModel();
  assert.equal(forModel.length, 4);
  assert.equal(forModel[0].role, "user");
  assert.equal(forModel[0].synthetic, true);
  assert.ok(forModel[0].content[0].text.startsWith(COMPACTION_SUMMARY_PREFIX));
  assert.ok(forModel[0].content[0].text.includes("压缩后的工作摘要"));
  assert.deepEqual(forModel.slice(1), [
    userMessage(seedText("消息", 2)),
    assistantTextMessage(seedText("消息", 3)),
    userMessage(seedText("消息", 4)),
  ]);
});

test("Compactor：自定义 reason 透传（条目与返回都记录 manual，返回 reason 不为 force）", async () => {
  const { session } = openSession();
  const summarize = createSummarizer();
  const compactor = new Compactor({ session, summarize, contextWindow: 100, keepRecentMessages: 2, threshold: 0.5 });
  seedMessages(session, 4);

  const outcome = await compactor.maybeCompact({ reason: "manual" });
  assert.equal(outcome.compacted, true);
  assert.equal(outcome.reason, "manual");
  assert.equal(outcome.entry.payload.reason, "manual");
  assert.equal(summarize.calls[0].reason, "manual");
  assert.equal("usage" in outcome, false, "没有 usage 时不塞 usage 字段");
  assert.equal("usage" in outcome.entry.payload, false);
});

test("Compactor：force 跳过节流与阈值，reason 返回 force，条目记 manual", async () => {
  const { session } = openSession();
  const summarize = createSummarizer();
  const compactor = new Compactor({ session, summarize, contextWindow: 1_000_000, keepRecentMessages: 2 });
  seedMessages(session, 4);

  const outcome = await compactor.maybeCompact({ force: true });
  assert.equal(outcome.compacted, true);
  assert.equal(outcome.reason, "force");
  assert.equal(outcome.entry.payload.reason, "manual");
  assert.equal(summarize.calls[0].reason, "manual");
  assert.equal(outcome.measured.shouldCompact, false, "force 时预算仍被测量并回报");

  // force 也忽略节流：立刻再压一次仍然成功
  session.appendMessage(userMessage("新消息"));
  const second = await compactor.maybeCompact({ force: true });
  assert.equal(second.compacted, true);
  assert.equal(second.reason, "force");
});

test("Compactor：summary_failed / empty_summary 不写条目", async () => {
  // 摘要抛 Error
  {
    const { session } = openSession();
    seedMessages(session, 4);
    const compactor = new Compactor({
      session,
      summarize: createSummarizer({ error: new Error("摘要模型超时") }),
      contextWindow: 100,
      keepRecentMessages: 2,
      threshold: 0.5,
    });
    const outcome = await compactor.maybeCompact();
    assert.equal(outcome.compacted, false);
    assert.equal(outcome.reason, "summary_failed");
    assert.equal(outcome.error, "摘要模型超时");
    assert.equal(outcome.measured.shouldCompact, true);
    assert.equal(
      session.getBranch().filter((entry) => entry.kind === ENTRY_KINDS.COMPACTION).length,
      0,
      "失败不写压缩条目",
    );
    assert.equal(session.messagesForModel().length, 4, "历史保持原样");
  }

  // 非 Error 的抛出同样收敛成字符串
  {
    const { session } = openSession();
    seedMessages(session, 4);
    const compactor = new Compactor({
      session,
      summarize: async () => {
        throw "字符串错误";
      },
      contextWindow: 100,
      keepRecentMessages: 2,
      threshold: 0.5,
    });
    const outcome = await compactor.maybeCompact();
    assert.equal(outcome.compacted, false);
    assert.equal(outcome.reason, "summary_failed");
    assert.equal(outcome.error, "字符串错误");
  }

  // 空白摘要
  {
    const { session } = openSession();
    seedMessages(session, 4);
    const compactor = new Compactor({
      session,
      summarize: createSummarizer({ summary: "   \n  " }),
      contextWindow: 100,
      keepRecentMessages: 2,
      threshold: 0.5,
    });
    const outcome = await compactor.maybeCompact();
    assert.equal(outcome.compacted, false);
    assert.equal(outcome.reason, "empty_summary");
    assert.equal(outcome.measured.shouldCompact, true);
    assert.equal(session.getBranch().filter((entry) => entry.kind === ENTRY_KINDS.COMPACTION).length, 0);
    assert.equal(session.messagesForModel().length, 4);
  }
});

test("Compactor：节流按「最后一条 compaction 之后新增的 message 条目数」计算，重启后仍然正确", async () => {
  const { session } = openSession();
  const summarize = createSummarizer({ summary: (input, n) => `第 ${n} 次摘要` });
  const options = {
    session,
    summarize,
    contextWindow: 100,
    keepRecentMessages: 2,
    threshold: 0.5,
    minStepsBetweenCompactions: 2,
  };
  const first = new Compactor(options);
  seedMessages(session, 4);

  const compacted = await first.maybeCompact();
  assert.equal(compacted.compacted, true);
  assert.equal(compacted.reason, "auto");

  // 新增 1 条 message（< 2）→ throttled
  session.appendMessage(userMessage(seedText("新增", 1)));
  const throttled = await first.maybeCompact();
  assert.equal(throttled.compacted, false);
  assert.equal(throttled.reason, "throttled");
  assert.equal(summarize.calls.length, 1, "被节流时不调用摘要");

  // 新增 2 条 message（>= 2）→ 再次压缩
  session.appendMessage(assistantTextMessage(seedText("新增", 2)));
  const again = await first.maybeCompact();
  assert.equal(again.compacted, true);
  assert.equal(again.reason, "auto");
  assert.equal(summarize.calls.length, 2);

  // 模拟重启：全新的 Compactor 实例，同一 session，节流判断必须一致
  const restarted = new Compactor(options);
  session.appendMessage(userMessage(seedText("重启后新增", 1)));
  const restartedThrottled = await restarted.maybeCompact();
  assert.equal(restartedThrottled.compacted, false);
  assert.equal(restartedThrottled.reason, "throttled");
  session.appendMessage(assistantTextMessage(seedText("重启后新增", 2)));
  const restartedCompacted = await restarted.maybeCompact();
  assert.equal(restartedCompacted.compacted, true);
  assert.equal(restartedCompacted.summary, "第 3 次摘要");
  assert.equal(summarize.calls.length, 3);

  // 非 message 条目（label 等）不计入「新增条目数」
  session.append(ENTRY_KINDS.LABEL, { label: "x" });
  session.append(ENTRY_KINDS.LABEL, { label: "y" });
  const labelOnly = await restarted.maybeCompact();
  assert.equal(labelOnly.reason, "throttled");
});

test("Compactor：lastUsage 把预算推过阈值（实测优先于估算）", async () => {
  const { session } = openSession();
  const summarize = createSummarizer();
  const compactor = new Compactor({ session, summarize, contextWindow: 10_000, keepRecentMessages: 2, threshold: 0.8 });
  seedMessages(session, 4);

  const estimateOnly = await compactor.maybeCompact({ lastUsage: null });
  assert.equal(estimateOnly.reason, "below_threshold");

  const withUsage = await compactor.maybeCompact({ lastUsage: usage({ totalPromptTokens: 9000 }) });
  assert.equal(withUsage.compacted, true);
  assert.equal(withUsage.measured.measuredTokens, 9000);
  assert.equal(withUsage.measured.effectiveTokens, 9000);
  assert.equal(withUsage.measured.ratio, 0.9);
});

test("Compactor：messages 覆盖决定摘要内容与预算测量", async () => {
  const { session } = openSession();
  const summarize = createSummarizer();
  const compactor = new Compactor({ session, summarize, contextWindow: 1000, keepRecentMessages: 2, threshold: 0.5 });
  seedMessages(session, 4);

  // session 里的消息很小，但调用方传入的超大 messages 触发压缩
  const huge = [userMessage("很长".repeat(500))];
  const outcome = await compactor.maybeCompact({ messages: huge });
  assert.equal(outcome.compacted, true);
  assert.equal(summarize.calls[0].messages, huge, "摘要使用调用方传入的 messages");
  assert.ok(outcome.measured.estimatedTokens > 1000);
});

test("Compactor：摘要调用抛错时不吞掉 session 状态，且 follow-up 仍可压缩", async () => {
  const { session } = openSession();
  let attempt = 0;
  const summarize = async ({ reason }) => {
    attempt += 1;
    if (attempt === 1) throw new Error("第一次失败");
    return { summary: `重试成功（${reason}）` };
  };
  const compactor = new Compactor({
    session,
    summarize,
    contextWindow: 100,
    keepRecentMessages: 2,
    threshold: 0.5,
    minStepsBetweenCompactions: 0,
  });
  seedMessages(session, 4);

  const failed = await compactor.maybeCompact();
  assert.equal(failed.reason, "summary_failed");
  const retried = await compactor.maybeCompact();
  assert.equal(retried.compacted, true);
  assert.equal(retried.summary, "重试成功（auto）");
  assert.equal(session.messagesForModel()[0].synthetic, true);
});

test("Compactor：并发调用时后到者被节流（不做重复摘要）", async () => {
  const { session } = openSession();
  seedMessages(session, 6);
  let release;
  const gate = new Promise((resolve) => {
    release = resolve;
  });
  let calls = 0;
  const summarize = async () => {
    calls += 1;
    await gate;
    return { summary: "并发摘要" };
  };
  const compactor = new Compactor({ session, summarize, contextWindow: 100, keepRecentMessages: 2, threshold: 0.5 });

  const first = compactor.maybeCompact();
  const second = compactor.maybeCompact();
  release();
  const [a, b] = await Promise.all([first, second]);
  assert.equal(a.compacted, true);
  assert.equal(b.compacted, false);
  assert.equal(b.reason, "throttled");
  assert.equal(calls, 1);
  assert.equal(session.getBranch().filter((entry) => entry.kind === ENTRY_KINDS.COMPACTION).length, 1);
});

test("Compactor：纯内存 fake session 上的 keepFromEntryId 与节流", async () => {
  const session = fakeSession();
  const summarize = createSummarizer({ summary: "fake 摘要" });
  const compactor = new Compactor({ session, summarize, contextWindow: 50, keepRecentMessages: 2, threshold: 0.5 });
  const ids = seedMessages(session, 5);

  const outcome = await compactor.maybeCompact();
  assert.equal(outcome.compacted, true);
  assert.equal(outcome.keepFromEntryId, ids[3]);

  const throttled = await compactor.maybeCompact();
  assert.equal(throttled.reason, "throttled");
});

/* ---------------------------------------- TurnRunner + Compactor 集成 */

/** ToolExecutor stand-in: one text result per call. */
function createTools(handlers = {}) {
  const batches = [];
  return {
    batches,
    async executeBatch(calls, options = {}) {
      batches.push({ calls, options });
      return calls.map((call) => {
        const handler = handlers[call.name];
        const text = typeof handler === "function" ? handler(call.args) : `未知工具：${call.name}`;
        return {
          toolCallId: call.id,
          toolName: call.name,
          content: [textBlock(String(text))],
          isError: typeof handler !== "function",
          durationMs: 5,
        };
      });
    },
  };
}

const STEP_1 = (callId, name, args, text) => [
  { type: "text_delta", delta: text },
  { type: "tool_call_start", id: callId, name },
  { type: "tool_call_end", id: callId, name, args },
  finishEvent({
    role: "assistant",
    content: [textBlock(text), { type: "tool_call", id: callId, name, args }],
    stopReason: "tool_calls",
    usage: usage({ input: 30, output: 10, totalPromptTokens: 30 }),
  }),
];

const TEXT_STEP = (text) => [
  { type: "text_delta", delta: text },
  finishEvent({
    role: "assistant",
    content: [textBlock(text)],
    stopReason: "stop",
    usage: usage({ input: 20, output: 5, totalPromptTokens: 20 }),
  }),
];

test("集成：TurnRunner 的 onBeforeModel 触发压缩，第二步请求变成摘要 + 尾部保留", async () => {
  const { session } = openSession();
  const scripts = [
    STEP_1("call_1", "read_file", { path: "a.txt" }, "先读文件。"),
    TEXT_STEP("读完了。"),
  ];
  const calls = [];
  const summaryText = "摘要：用户要读 a.txt，已调用 read_file 读取。";
  const gateway = {
    calls,
    stream(request) {
      calls.push(request);
      // 摘要调用（工具关闭 + 压缩系统提示）不走脚本
      if (request.system === COMPACTION_SYSTEM_PROMPT) {
        return (async function* summarizeStream() {
          yield { type: "text_delta", delta: summaryText };
          yield { type: "usage", usage: usage({ input: 40, output: 12, totalPromptTokens: 40 }) };
          yield finishEvent({
            role: "assistant",
            content: [textBlock(summaryText)],
            stopReason: "stop",
            usage: usage({ input: 40, output: 12, totalPromptTokens: 40 }),
          });
        })();
      }
      const script = scripts.shift();
      if (!script) throw new Error("没有更多脚本");
      return (async function* scriptedStream() {
        for (const event of script) yield event;
      })();
    },
  };

  const compactor = new Compactor({
    session,
    summarize: createGatewaySummarizer({ gateway, modelId: "test-model" }),
    keepRecentMessages: 2,
    threshold: 0.5,
    contextWindow: 80,
    minStepsBetweenCompactions: 1,
  });

  let lastUsage = null;
  const runEvents = [];
  const runner = new TurnRunner({
    session,
    gateway,
    tools: createTools({ read_file: () => "文件内容" }),
    sleep: async () => {},
    now: () => 1000,
    hooks: {
      onBeforeModel: async (payload) => {
        const outcome = await compactor.maybeCompact({
          messages: payload.messages,
          system: payload.system,
          tools: payload.tools,
          lastUsage,
          step: payload.step,
        });
        if (outcome.compacted) lastUsage = null;
      },
    },
  });

  const result = await runner.run({ input: "读一下 a.txt", onEvent: (event) => runEvents.push(event) });

  assert.equal(result.error, null);
  assert.equal(result.aborted, false);
  assert.equal(result.steps, 2);
  assert.equal(result.text, "先读文件。\n\n读完了。");

  const modelCalls = calls.filter((request) => request.system !== COMPACTION_SYSTEM_PROMPT);
  const summaryCalls = calls.filter((request) => request.system === COMPACTION_SYSTEM_PROMPT);
  assert.equal(modelCalls.length, 2);
  assert.equal(summaryCalls.length, 1);
  assert.deepEqual(summaryCalls[0].tools, [], "摘要调用的工具面为空");

  // 第一步：只有刚追加的 user 消息（1 条 message 条目 ≤ keepRecentMessages → too_short）
  assert.equal(modelCalls[0].messages.length, 1);
  assert.equal(modelCalls[0].messages[0].role, "user");
  assert.equal(modelCalls[0].messages[0].content, "读一下 a.txt");

  // 第二步：摘要（synthetic user）+ 尾部保留的 assistant(tool_call) 与 tool 结果
  const second = modelCalls[1].messages;
  assert.equal(second.length, 3, `第二步请求应为 摘要 + 2 条尾部，实际 ${second.length}`);
  assert.equal(second[0].role, "user");
  assert.equal(second[0].synthetic, true);
  assert.ok(second[0].content[0].text.startsWith(COMPACTION_SUMMARY_PREFIX));
  assert.ok(second[0].content[0].text.includes(summaryText));
  assert.equal(second[1].role, "assistant");
  assert.equal(second[1].content.some((block) => block.type === "tool_call"), true);
  assert.equal(second[2].role, "tool");
  assert.equal(second[2].toolName, "read_file");
  assert.equal(second[2].content[0].text, "文件内容");

  // 摘要请求收到的是压缩前的历史
  assert.ok(summaryCalls[0].messages[0].content.includes("[user] 读一下 a.txt"));
  assert.ok(summaryCalls[0].messages[0].content.includes("[tool:read_file] 文件内容"));

  // 分支上留下一条 compaction 条目，原始消息仍在（可回溯）
  const branch = session.getBranch();
  const compactionEntries = branch.filter((entry) => entry.kind === ENTRY_KINDS.COMPACTION);
  assert.equal(compactionEntries.length, 1);
  assert.equal(compactionEntries[0].payload.summary, summaryText);
  assert.equal(compactionEntries[0].payload.reason, "auto");
  assert.equal(branch.filter((entry) => entry.kind === ENTRY_KINDS.MESSAGE).length, 4, "user/assistant/tool/assistant");

  // 摘要调用不影响回合事件
  assert.deepEqual(
    runEvents.filter((event) => event.type === "usage_sample").length,
    2,
  );
});

test("集成：未达阈值时请求保持原始历史（不写压缩条目）", async () => {
  const { session } = openSession();
  const scripts = [
    STEP_1("call_1", "read_file", { path: "a.txt" }, "先读文件。"),
    TEXT_STEP("读完了。"),
  ];
  const calls = [];
  const gateway = {
    calls,
    stream(request) {
      calls.push(request);
      const script = scripts.shift();
      return (async function* scriptedStream() {
        for (const event of script) yield event;
      })();
    },
  };
  const summarize = createSummarizer({ summary: "不该发生" });
  const compactor = new Compactor({
    session,
    summarize,
    keepRecentMessages: 2,
    threshold: 0.99,
    contextWindow: 1_000_000,
  });
  const runner = new TurnRunner({
    session,
    gateway,
    tools: createTools({ read_file: () => "文件内容" }),
    sleep: async () => {},
    now: () => 1000,
    hooks: {
      onBeforeModel: async (payload) => {
        await compactor.maybeCompact({
          messages: payload.messages,
          system: payload.system,
          tools: payload.tools,
          step: payload.step,
        });
      },
    },
  });

  const result = await runner.run({ input: "读一下 a.txt" });
  assert.equal(result.error, null);
  assert.equal(calls.length, 2);
  assert.equal(summarize.calls.length, 0);
  assert.equal(calls[1].messages.length, 3, "第二步仍是原始 user/assistant/tool");
  assert.equal(calls[1].messages[0].content, "读一下 a.txt");
  assert.equal(session.getBranch().filter((entry) => entry.kind === ENTRY_KINDS.COMPACTION).length, 0);
});

test("kernel_backend：compaction 条目 → compaction_end 事件，dispose 取消订阅", async () => {
  const { createEngine } = await import("../src/engine/runtime.js");
  const { createKernelBackend, closeKernelStores } = await import("../src/harness/kernel_backend.js");
  onCleanup(() => closeKernelStores());

  const engine = await createEngine({
    provider: "deepseek",
    apiKey: "test-key-not-real",
    defaultModel: "deepseek-flash",
    fetchImpl: async () => ({ ok: true, status: 200, json: async () => ({ data: [{ id: "deepseek-flash" }] }) }),
  });
  const runner = {
    engine,
    modelId: "deepseek-flash",
    sessionId: "ctx-session",
    runnerKey: "main",
    role: "main",
    cwd: testPath("ws"),
    thinkingLevel: "off",
    hooks: {},
    activeToolNames: () => [],
    _publish: () => {},
  };
  const backend = await createKernelBackend(runner);
  onCleanup(() => backend.dispose());

  // 构造时就订阅了 kernelSession
  assert.equal(backend.kernelSession._listeners.size, 1);

  const events = [];
  backend.subscribe((event) => events.push(event));
  backend.kernelSession.append(ENTRY_KINDS.COMPACTION, {
    summary: "摘要",
    keepFromEntryId: null,
    reason: "auto",
  });
  backend.kernelSession.append(ENTRY_KINDS.MESSAGE, { message: userMessage("普通消息") });
  assert.deepEqual(events, [{ type: "compaction_end", result: true, reason: "auto" }]);

  events.length = 0;
  backend.kernelSession.append(ENTRY_KINDS.COMPACTION, { summary: "手动", keepFromEntryId: null, reason: "manual" });
  assert.deepEqual(events, [{ type: "compaction_end", result: true, reason: "manual" }]);

  backend.dispose();
  assert.equal(backend.kernelSession._listeners.size, 0, "dispose 取消会话订阅");
  events.length = 0;
  backend.kernelSession.append(ENTRY_KINDS.COMPACTION, { summary: "释放后", keepFromEntryId: null, reason: "auto" });
  assert.deepEqual(events, [], "释放后不再上报 compaction_end");
});

test("集成：摘要失败不影响回合继续", async () => {
  const { session } = openSession();
  const scripts = [
    STEP_1("call_1", "read_file", { path: "a.txt" }, "先读文件。"),
    TEXT_STEP("读完了。"),
  ];
  const calls = [];
  const gateway = {
    calls,
    stream(request) {
      calls.push(request);
      const script = scripts.shift();
      return (async function* scriptedStream() {
        for (const event of script) yield event;
      })();
    },
  };
  const compactor = new Compactor({
    session,
    summarize: async () => {
      throw new Error("摘要模型挂了");
    },
    keepRecentMessages: 2,
    threshold: 0.5,
    contextWindow: 80,
  });
  const outcomes = [];
  const runner = new TurnRunner({
    session,
    gateway,
    tools: createTools({ read_file: () => "文件内容" }),
    sleep: async () => {},
    now: () => 1000,
    hooks: {
      onBeforeModel: async (payload) => {
        outcomes.push(
          await compactor.maybeCompact({
            messages: payload.messages,
            system: payload.system,
            tools: payload.tools,
            step: payload.step,
          }),
        );
      },
    },
  });

  const result = await runner.run({ input: "读一下 a.txt" });
  assert.equal(result.error, null);
  assert.equal(result.text, "先读文件。\n\n读完了。");
  assert.equal(calls.length, 2, "摘要失败不产生额外模型调用");
  assert.equal(outcomes.some((outcome) => outcome.reason === "summary_failed"), true);
  assert.equal(session.getBranch().filter((entry) => entry.kind === ENTRY_KINDS.COMPACTION).length, 0);
  assert.equal(calls[1].messages.length, 3, "历史保持原样");
});

test("压缩边界不拆开多工具调用，下一步只读取保留后缀", async () => {
  const { session, store } = openSession();
  seedMessages(session, 60);
  const batch = session.appendMessage({
    role: "assistant",
    content: ["a", "b"].map((id) => ({ type: "tool_call", id, name: "read", args: {} })),
  });
  for (const id of ["a", "b"]) {
    session.appendMessage({ role: "tool", toolCallId: id, toolName: "read", content: [textBlock("ok")] });
  }
  const compactor = new Compactor({ session, summarize: createSummarizer(), contextWindow: 10, keepRecentMessages: 1 });
  const result = await compactor.maybeCompact();
  assert.equal(result.keepFromEntryId, batch.entryId);
  const getEntry = store.getEntry.bind(store);
  let reads = 0;
  store.getEntry = (...args) => { reads++; return getEntry(...args); };
  assert.deepEqual(session.messagesForModel().map((message) => message.role), ["user", "assistant", "tool", "tool"]);
  assert.equal(reads, 4);
  assert.equal(session.getBranch().length, 64);
});

test("摘要生成期间被取消或分支改变，拒绝写入过期摘要", async () => {
  for (const cancel of [false, true]) {
    const { session } = openSession();
    seedMessages(session, 8);
    const controller = new AbortController();
    const compactor = new Compactor({
      session, contextWindow: 10,
      summarize: async ({ signal }) => {
        assert.equal(signal, controller.signal);
        if (cancel) controller.abort();
        else session.appendMessage(userMessage("新消息"));
        return { summary: "过期" };
      },
    });
    const result = await compactor.maybeCompact({ signal: controller.signal });
    assert.equal(result.reason, cancel ? "aborted" : "stale");
    assert.equal(session.getBranch().some((e) => e.kind === ENTRY_KINDS.COMPACTION), false);
  }
});

test("自动压缩只参考最近一次请求，跨步累计用量不触发压缩", async () => {
  const { session } = openSession();
  seedMessages(session, 8);
  let count = 0;
  const gateway = {
    async *stream(request) {
      count++;
      const content = count < 3 ? [{ type: "tool_call", id: String(count), name: "read", args: {} }] : [textBlock("完成。")];
      yield { type: "finish", message: { role: "assistant", content, usage: usage({ totalPromptTokens: 5000 }) } };
    },
  };
  const runner = new TurnRunner({
    session, gateway, tools: createTools({ read: () => "ok" }),
    contextModel: { id: "test-model", contextWindow: 10000 },
  });
  const result = await runner.run({ input: "读文件" });
  assert.equal(count, 3);
  assert.equal(result.usage.totalPromptTokens, 15000);
  assert.equal(session.getBranch().some((e) => e.kind === ENTRY_KINDS.COMPACTION), false);
});
