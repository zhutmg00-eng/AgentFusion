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
  createTurnCompactor,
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
  assert.equal(result.summary, `${long.slice(0, 11)}…`);
  assert.ok(result.summary.length <= 12);
});

test("createGatewaySummarizer：transcript 渲染（thinking 丢弃 / tool_call / tool / 图片）", async () => {
  const gateway = createGateway([
    [{ type: "text_delta", delta: "摘要" }, finishEvent({ role: "assistant", content: [], stopReason: "stop" })],
  ]);
  const summarize = createGatewaySummarizer({ gateway, modelId: "m" });
  const longArgs = { command: "x".repeat(400) };
  const longResult = "y".repeat(900) + "\nexit code 27";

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
  assert.match(prompt, /y+\n…\[已省略部分输出\]…\n[\s\S]*exit code 27/);
  assert.ok(!prompt.includes("y".repeat(500)), "超长工具结果不进 transcript");
  assert.ok(prompt.includes("压缩原因：manual"));
});

test("createGatewaySummarizer：分段覆盖中段用户要求，前一段摘要传给下一段并累计费用", async () => {
  const gateway = createGateway(Array.from({ length: 8 }, (_, i) => [
    finishEvent({ ...assistantTextMessage("工作摘要" + i), usage: usage({ input: 50, output: 10 }) }),
  ]));
  const summarize = createGatewaySummarizer({ gateway, maxTranscriptChars: 500 });
  const messages = Array.from({ length: 40 }, (_, i) =>
    userMessage(`第 ${i} 条：${i === 20 ? "必须保留 config.yml" : "内容".repeat(20)}`));
  const result = await summarize({ messages });
  const prompts = gateway.calls.map((q) => q.messages[0].content);
  assert.ok(prompts.length > 1 && prompts.length <= 8);
  for (let i = 0; i < 40; i++) assert.ok(prompts.join("").includes(`第 ${i} 条：`));
  assert.match(prompts.join(""), /必须保留 config.yml/);
  prompts.forEach((prompt, i) => {
    if (i) assert.ok(prompt.includes("工作摘要" + (i - 1)));
    assert.ok(prompt.split("<<<对话记录开始>>>")[1].split("<<<对话记录结束>>>")[0].length <= 530);
  });
  assert.equal(result.usage.input, 50 * prompts.length);
  assert.equal(result.summary, "工作摘要" + (prompts.length - 1));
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
  const compactor = new Compactor({ session, summarize, contextWindow: 150, keepRecentMessages: 3, threshold: 0.5 });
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
  assert.equal(summarize.calls[0].messages.length, 2, "只摘要被替换的历史，避免重复计费");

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
  const compactor = new Compactor({ session, summarize, contextWindow: 150, keepRecentMessages: 2, threshold: 0.5 });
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
  const summaryText = "摘要：用户要读 a.txt。";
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
    threshold: 0.1,
    contextWindow: 1100,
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

  const input = "读一下 a.txt" + "背景".repeat(55);
  const result = await runner.run({ input, onEvent: (event) => runEvents.push(event) });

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
  assert.equal(modelCalls[0].messages[0].content, input);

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

  // 摘要只覆盖被替换的前缀
  assert.ok(summaryCalls[0].messages[0].content.includes("[user] 读一下 a.txt"));
  assert.ok(!summaryCalls[0].messages[0].content.includes("[tool:read_file]"));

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
    contextWindow: 200,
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

  const result = await runner.run({ input: "读一下 a.txt" + "背景".repeat(40) });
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
  const compactor = new Compactor({ session, summarize: createSummarizer(), contextWindow: 120, keepRecentMessages: 1 });
  const result = await compactor.maybeCompact();
  assert.equal(result.keepFromEntryId, batch.entryId);
  const getEntry = store.getEntry.bind(store);
  let reads = 0;
  store.getEntry = (...args) => { reads++; return getEntry(...args); };
  assert.deepEqual(session.messagesForModel().map((message) => message.role), ["user", "assistant", "tool", "tool"]);
  // 批量化 getBranch 后不再逐跳 getEntry（旧实现沿保留后缀走查 4 次）；
  // 有界 contextOnly 路径下压缩锚点 payload 由锚点查询直接读取，getEntry 为 0 次。
  assert.equal(reads, 0);
  assert.equal(session.getBranch().length, 64);
});

test("摘要生成期间被取消或分支改变，拒绝写入过期摘要", async () => {
  for (const cancel of [false, true]) {
    const { session } = openSession();
    seedMessages(session, 8);
    const controller = new AbortController();
    const compactor = new Compactor({
      session, contextWindow: 120,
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

/* ------------------------------------ Hard budget and long-turn continuity */

const smallModel = { id: "test-model", contextWindow: 2048, maxTokens: 512, reserveTokens: 64 };

function assertWithinBudget(gateway, model = smallModel) {
  for (const request of gateway.calls) {
    assert.ok(request.maxOutputTokens > 0 && request.maxOutputTokens <= model.maxTokens);
    assert.ok(estimateRequestTokens(request) + request.maxOutputTokens + model.reserveTokens <= model.contextWindow);
  }
}

test("硬预算包括输出、缓存输入、增量、系统消息、签名与图片尺寸", () => {
  const budget = new TokenBudget({ contextWindow: 8192, maxOutputTokens: 2048, reserveTokens: 512 });
  const soft = budget.measure({ lastUsage: { input: 700, cacheRead: 4000 } });
  assert.equal(soft.shouldCompact, true);
  assert.equal(soft.overBudget, false);
  assert.equal(soft.inputRatio, 4700 / 5632);
  const hard = budget.measure({ lastUsage: { totalPromptTokens: 5400, promptEstimate: 4500 }, messagesTokens: 4800 });
  assert.equal(hard.effectiveTokens, 5700);
  assert.equal(hard.overBudget, true);
  assert.ok(new TokenBudget({ contextWindow: 128, maxOutputTokens: 128 }).measure().overBudget);
  assert.ok(estimateMessageTokens({ role: "system", content: "约束".repeat(50) }) >= 100);
  assert.ok(estimateMessageTokens({ role: "assistant", content: [{ type: "thinking", signature: "a".repeat(800) }] }) >= 200);
  assert.ok(estimateMessageTokens(userMessage([{ type: "image", width: 1920, height: 1080 }])) > 2000);
  const header = Buffer.from("89504e470d0a1a0a0000000d49484452", "hex");
  const dimensions = Buffer.alloc(8);
  dimensions.writeUInt32BE(1920, 0);
  dimensions.writeUInt32BE(1080, 4);
  const data = Buffer.concat([header, dimensions]).toString("base64");
  assert.ok(estimateMessageTokens(userMessage([{ type: "image", data }])) > 2000);
});

test("超长首条消息不发请求也不污染下一轮，系统提示和工具定义同受限制", async () => {
  const { session } = openSession();
  const gateway = createGateway([TEXT_STEP("完成。")]);
  const runner = new TurnRunner({ session, gateway, contextModel: smallModel, tools: createTools() });
  const huge = await runner.run({ input: "超长".repeat(50000) });
  assert.match(huge.error, /预算/);
  assert.equal(gateway.calls.length, 0);
  assert.equal(session.messagesForModel().length, 0);
  assert.equal((await runner.run({ input: "继续" })).error, null);
  runner.systemPrompt = "系统".repeat(600);
  runner.toolSpecs = [{ name: "large", description: "参数".repeat(200) }];
  assert.match((await runner.run({ input: "继续" })).error, /预算/);
  assert.equal(gateway.calls.length, 1);
  assertWithinBudget(gateway);
});

test("少量超大消息紧急压缩，连续压缩保留原话和上次摘要，不重复摘要尾部", async () => {
  const { session } = openSession();
  const gateway = createGateway([TEXT_STEP("第一轮摘要"), TEXT_STEP("第二轮摘要")]);
  const compact = () => createTurnCompactor({ session, gateway, model: smallModel })({ snapshot: session.modelSnapshot() });
  session.appendMessage(userMessage("背景".repeat(200) + "\n禁止修改 api.js"));
  session.appendMessage(assistantTextMessage("旧结论".repeat(300)));
  const retained = session.appendMessage(userMessage("尾部".repeat(200)));
  const first = await compact();
  assert.equal(first.keepFromEntryId, retained.entryId);
  assert.equal(first.finalMeasurement.overBudget, false);
  assert.doesNotMatch(gateway.calls[0].messages[0].content, /尾部/);
  assert.match(first.messages[0].content[0].text, /禁止修改 api.js/);
  assert.equal((await compact()).reason, "throttled");
  const last = session.appendMessage(userMessage("新要求" + "新".repeat(1100)));
  const second = await compact();
  assert.equal(second.keepFromEntryId, last.entryId, "紧急压缩绕过新增条数节流");
  assert.match(gateway.calls[1].messages[0].content, /第一轮摘要/);
  assert.doesNotMatch(gateway.calls[1].messages[0].content, /新要求/);
  assert.equal(second.finalMeasurement.overBudget, false);
  const replay = session.messagesForModel();
  assert.equal(replay.length, 2);
  assert.match(replay[0].content[0].text, /第二轮摘要[\s\S]*禁止修改 api.js/);
  assert.equal(replay[1].content, last.payload.message.content);
  assert.equal(gateway.calls.length, 2);
  assertWithinBudget(gateway);
});

test("切换小模型时可以单独压缩已有摘要，保留唯一的用户消息", async () => {
  const { session } = openSession();
  const input = session.appendMessage(userMessage("继续检查"));
  session.append(ENTRY_KINDS.COMPACTION, { summary: "旧摘要".repeat(520), keepFromEntryId: input.entryId });
  session.setModelId("tiny");
  const gateway = createGateway([TEXT_STEP("新摘要"), TEXT_STEP("合并摘要")]);
  const result = await createTurnCompactor({ session, gateway, model: { ...smallModel, id: "tiny" } })({});
  assert.equal(result.compacted, true);
  assert.equal(result.keepFromEntryId, input.entryId);
  assert.equal(result.finalMeasurement.overBudget, false);
  assert.deepEqual(result.messages.at(-1), input.payload.message);
  assert.ok(gateway.calls.every((request) => !request.messages[0].content.includes("继续检查")));
  assertWithinBudget(gateway);
});

test("摘要失败、空白、截断及流中断均不能提交摘要或放行超限主请求", async () => {
  for (const script of [
    [{ type: "error", message: "摘要失败" }], TEXT_STEP("   "),
    [finishEvent({ ...assistantTextMessage("半截"), stopReason: "length" })],
    [{ type: "text_delta", delta: "未结束" }],
  ]) {
    const { session } = openSession();
    session.appendMessage(userMessage("历史".repeat(700)));
    const gateway = createGateway([script]);
    const events = [];
    const runner = new TurnRunner({ session, gateway, tools: createTools(), contextModel: smallModel });
    const result = await runner.run({ input: "当前".repeat(100), onEvent: (e) => events.push(e) });
    assert.match(result.error, /预算/);
    assert.equal(result.steps, 0);
    assert.equal(gateway.calls.length, 1);
    assert.equal(gateway.calls[0].system, COMPACTION_SYSTEM_PROMPT);
    assert.ok(events.some((e) => e.type === "compaction_failed"));
    assert.equal(session.getBranch().some((e) => e.kind === "compaction"), false);
    assertWithinBudget(gateway);
  }
});

test("软阈值摘要失败仍可在预算内工作，下一批工具不会立即重复请求摘要", async () => {
  const { session } = openSession();
  session.appendMessage(userMessage("重要背景".repeat(300)));
  const gateway = createGateway([
    [{ type: "error", message: "摘要模型繁忙" }],
    STEP_1("read1", "read", {}, ""), TEXT_STEP("完成。"),
  ]);
  const runner = new TurnRunner({ session, gateway, contextModel: smallModel, tools: createTools({ read: () => "ok" }) });
  const result = await runner.run({ input: "请继续" });
  assert.equal(result.error, null);
  assert.equal(gateway.calls.length, 3);
  assert.equal(gateway.calls[0].system, COMPACTION_SYSTEM_PROMPT);
  assert.deepEqual(gateway.calls[2].messages.slice(0, 2), gateway.calls[1].messages);
  assertWithinBudget(gateway);
});

test("旧工具日志足以释放空间时，保持用户原话和近期结果，免去摘要调用", async () => {
  const { session } = openSession();
  const user = userMessage("目标".repeat(240));
  session.appendMessage(user);
  for (const id of ["old", "recent"]) {
    session.appendMessage({ role: "assistant", content: [{ type: "tool_call", id, name: "read", args: {} }] });
    session.appendMessage({ role: "tool", toolCallId: id, content: [textBlock("文".repeat(340))] });
  }
  const gateway = createGateway([]);
  const outcome = await createTurnCompactor({ session, gateway, model: smallModel })({});
  assert.equal(outcome.reason, "pruned");
  assert.deepEqual(outcome.messages[0], user);
  assert.match(outcome.messages[2].content[0].text, /已省略/);
  assert.equal(outcome.messages[4].content[0].text, "文".repeat(340));
  assert.equal(gateway.calls.length, 0);
});

test("超长工具结果只缩减模型视图，保留错误证据和并行工具配对", async () => {
  const { session } = openSession();
  const log = "header\n" + "x".repeat(50000) + "\nERROR E123\n" + "y".repeat(50000) + "\nexit code 7";
  const gateway = createGateway([[
    finishEvent({ role: "assistant", stopReason: "tool_calls",
      content: ["a", "b"].map((id) => ({ type: "tool_call", id, name: "read", args: {} })) }),
  ], TEXT_STEP("完成。")]);
  const runner = new TurnRunner({ session, gateway, tools: createTools({ read: () => log }), contextModel: smallModel });
  const result = await runner.run({ input: "查日志" });
  assert.equal(result.error, null);
  assert.equal(gateway.calls.length, 2);
  const [, assistant, ...results] = gateway.calls[1].messages;
  assert.deepEqual(assistant.content.map((c) => c.id), results.map((m) => m.toolCallId));
  for (const message of results) assert.match(message.content[0].text, /header[\s\S]*ERROR E123[\s\S]*exit code 7/);
  assert.equal(session.messagesForModel()[2].content[0].text, log);
  assertWithinBudget(gateway);
});

test("小窗口按实际视觉能力计费，图片降级有提示，用户附件不被暗中删除", async () => {
  const image = { type: "image", mimeType: "image/png", data: "YWJj" };
  for (const vision of [true, false]) {
    const { session } = openSession();
    const model = { ...smallModel, contextWindow: 768, maxTokens: 128, input: vision ? ["image", "text"] : ["text"] };
    const gateway = createGateway([STEP_1("a", "shot", {}, ""), TEXT_STEP("完成。")]);
    const tools = { executeBatch: async () => [{ content: [textBlock("/shot.png"), image] }] };
    const runner = new TurnRunner({ session, gateway, tools, contextModel: model });
    const result = await runner.run({ input: userMessage([textBlock("检查"), image]) });
    if (vision) {
      assert.match(result.error, /预算/);
      assert.equal(gateway.calls.length, 0);
      assert.equal((await runner.run({ input: "截图" })).error, null);
    } else {
      assert.equal(result.error, null);
      assert.match(gateway.calls[0].messages[0].content[1].text, /未声明视觉/);
    }
    assert.equal(gateway.calls.length, 2);
    const tool = gateway.calls[1].messages.at(-1);
    assert.equal(tool.toolCallId, "a");
    assert.match(tool.content[1].text, vision ? /上下文预算/ : /未声明视觉/);
    assertWithinBudget(gateway, model);
  }
});

test("onBeforeModel 追加输入也受最终预算限制", async () => {
  const { session } = openSession();
  const gateway = createGateway([]);
  const runner = new TurnRunner({
    session, gateway, tools: createTools(), contextModel: smallModel,
    hooks: { onBeforeModel: () => session.appendMessage(userMessage("大".repeat(3200))) },
  });
  assert.match((await runner.run({ input: "检查" })).error, /预算/);
  assert.equal(gateway.calls.length, 0);
});

/* ------------------------------------- P2-A.1 估算缓存（增量 + tools memo） */

test("estimateRequestTokens：同一 tools 数组只序列化一次（identity memo）", () => {
  const tools = [{ name: "read_file", description: "读取文件", parameters: { type: "object", properties: {} } }];
  const first = estimateRequestTokens({ system: "sys", messages: [userMessage("你好")], tools });
  assert.ok(first > 0);

  const originalStringify = JSON.stringify;
  let serialisations = 0;
  JSON.stringify = function patched(value, ...rest) {
    if (value === tools) serialisations += 1;
    return originalStringify.call(this, value, ...rest);
  };
  try {
    const second = estimateRequestTokens({ system: "sys", messages: [userMessage("你好")], tools });
    const third = estimateRequestTokens({ system: "别的", messages: [], tools });
    assert.equal(second, first, "同数组同输入，总数不变");
    // third 的 messages 为空，比 first 少了 userMessage("你好") 的消息开销
    const thirdExpected =
      first - estimateTokens("sys") - estimateMessageTokens(userMessage("你好")) + estimateTokens("别的");
    assert.equal(third, thirdExpected, "system/消息变化不影响 tools memo 命中");
    assert.equal(serialisations, 0, "toolsJson 只在 memo 外算过一次，此后不再序列化");
  } finally {
    JSON.stringify = originalStringify;
  }

  const otherTools = [{ name: "write_file", description: "写文件", parameters: { type: "object", properties: {} } }];
  let otherSerialisations = 0;
  JSON.stringify = function patched2(value, ...rest) {
    if (value === otherTools) otherSerialisations += 1;
    return originalStringify.call(this, value, ...rest);
  };
  try {
    estimateRequestTokens({ tools: otherTools });
    estimateRequestTokens({ tools: otherTools });
  } finally {
    JSON.stringify = originalStringify;
  }
  assert.equal(otherSerialisations, 1, "新数组各序列化一次，之后 memo 命中");
});

test("Compactor：同分支增量测量 —— 首测全量扫描，之后只估算新增消息", async () => {
  const { session } = openSession();
  seedMessages(session, 4);
  const summarize = createSummarizer();
  const compactor = new Compactor({
    session, summarize, contextWindow: 1_000_000, keepRecentMessages: 2,
  });
  const sumAll = compactor._sumMessageTokens.bind(compactor);
  let scans = 0;
  compactor._sumMessageTokens = (list) => {
    scans += 1;
    return sumAll(list);
  };

  const first = await compactor.maybeCompact({ system: "sys" });
  assert.equal(first.reason, "below_threshold");
  assert.equal(scans, 1, "第一次测量走全量扫描");

  // 追加新消息（模拟下一模型步）后：前缀可证 → 增量命中，不再重扫历史
  session.appendMessage(assistantTextMessage(seedText("增量", 1)));
  const second = await compactor.maybeCompact({ system: "sys" });
  assert.equal(second.reason, "below_threshold");
  assert.equal(scans, 1, "同分支前缀命中增量 memo，全量扫描次数不增加");

  // 估算语义完全不变：全新 Compactor（无 memo）全量扫出的总数必须一致
  const fresh = new Compactor({
    session, summarize: createSummarizer(), contextWindow: 1_000_000, keepRecentMessages: 2,
  });
  const reference = await fresh.maybeCompact({ system: "sys" });
  assert.equal(reference.reason, "below_threshold");
  assert.equal(
    second.measured.estimatedTokens,
    reference.measured.estimatedTokens,
    "增量总数与全量扫描逐字节一致",
  );

  // 压缩条目取代保留前缀后：memo 验证失败 → 退回一次全量扫描
  const small = new Compactor({
    session,
    summarize: createSummarizer({ summary: "工作摘要" }),
    contextWindow: 120,
    keepRecentMessages: 2,
    threshold: 0.5,
    minStepsBetweenCompactions: 0,
  });
  const compacted = await small.maybeCompact({ system: "sys" });
  assert.equal(compacted.compacted, true);
  const sumSmall = small._sumMessageTokens.bind(small);
  let smallScans = 0;
  small._sumMessageTokens = (list) => {
    smallScans += 1;
    return sumSmall(list);
  };
  // 压缩后 modelSnapshot 的 contextOnly 分支只暴露保留尾部（2 条 ≤ keepRecentMessages），
  // 立即再压会因 too_short 被拒——先追加消息再测量。
  session.appendMessage(userMessage(seedText("压缩后", 1)));
  const afterCompact = await small.maybeCompact({ system: "sys" });
  assert.equal(smallScans, 1, "新前缀（摘要 + 尾部）首次测量退回全量扫描");
  // 前缀稳定后的继续增量用大窗口压缩器验证（小窗口会再次压缩、前缀不稳）。
  // minStepsBetweenCompactions=0：fresh 实例撞会话级节流会早退不测量。
  const wide = new Compactor({
    session, summarize: createSummarizer(), contextWindow: 1_000_000, keepRecentMessages: 2,
    minStepsBetweenCompactions: 0,
  });
  const sumWide = wide._sumMessageTokens.bind(wide);
  let wideScans = 0;
  wide._sumMessageTokens = (list) => {
    wideScans += 1;
    return sumWide(list);
  };
  // wide 首测前再追加一条，避免 too_short（保留尾部 2 条 ≤ keepRecentMessages）
  session.appendMessage(userMessage(seedText("宽窗前", 1)));
  const wFirst = await wide.maybeCompact({ system: "sys" });
  assert.equal(wFirst.reason, "below_threshold");
  assert.equal(wideScans, 1, "大窗口压缩器对新前缀首测全量");
  session.appendMessage(userMessage(seedText("再追加", 1)));
  const incremental = await wide.maybeCompact({ system: "sys" });
  assert.equal(incremental.reason, "below_threshold");
  assert.equal(wideScans, 1, "前缀稳定，继续增量不再全量扫描");
  // 与无 memo 的新 Compactor 全量测量对账
  const verify = new Compactor({
    session, summarize: createSummarizer(), contextWindow: 1_000_000, keepRecentMessages: 2,
    minStepsBetweenCompactions: 0,
  });
  const verified = await verify.maybeCompact({ system: "sys" });
  assert.equal(verified.reason, "below_threshold");
  assert.equal(incremental.measured.estimatedTokens, verified.measured.estimatedTokens);
});

test("Compactor：显式传入 messages 绕过增量 memo（每次全量，语义不变）", async () => {
  const { session } = openSession();
  seedMessages(session, 4);
  const compactor = new Compactor({
    session, summarize: createSummarizer(), contextWindow: 1_000_000, keepRecentMessages: 2,
  });
  const sumAll = compactor._sumMessageTokens.bind(compactor);
  let scans = 0;
  compactor._sumMessageTokens = (list) => {
    scans += 1;
    return sumAll(list);
  };
  await compactor.maybeCompact({ messages: [userMessage("显式一"), userMessage("显式二"), userMessage("显式三")] });
  await compactor.maybeCompact({
    messages: [userMessage("显式一"), userMessage("显式二"), userMessage("显式三"), userMessage("显式四")],
  });
  assert.equal(scans, 2, "调用方自带 messages 无法绑定到叶子：逐次全量扫描");
});

test("kernel_backend：registry 缓存 —— 工具面不变时复用，失效后重建", async () => {
  const { createEngine } = await import("../src/engine/runtime.js");
  const { createKernelBackend, closeKernelStores } = await import("../src/harness/kernel_backend.js");
  onCleanup(() => closeKernelStores());

  const engine = await createEngine({
    provider: "deepseek",
    apiKey: "test-key-not-real",
    defaultModel: "deepseek-flash",
    fetchImpl: async () => ({ ok: true, status: 200, json: async () => ({ data: [{ id: "deepseek-flash" }] }) }),
  });
  let builds = 0;
  const runner = {
    engine,
    modelId: "deepseek-flash",
    sessionId: "ctx-registry-cache",
    runnerKey: "main",
    role: "main",
    cwd: process.cwd(),
    thinkingLevel: "off",
    hooks: {},
    activeToolNames: () => ["ls"],
    resolveCustomTools() {
      builds += 1;
      return [];
    },
    _publish: () => {},
  };
  const backend = await createKernelBackend(runner);
  onCleanup(() => backend.dispose());

  const gateway = engine.modelGateway;
  const first = backend._buildRegistry(runner.cwd, gateway);
  assert.equal(builds, 1);
  assert.ok(first.has("ls"), "内置 ls 已注册");

  // 工具面不变：同一 registry 对象被复用，自定义工具不再重新解析
  assert.equal(backend._buildRegistry(runner.cwd, gateway), first);
  assert.equal(backend._buildRegistry(runner.cwd, gateway), first);
  assert.equal(builds, 1, "resolveCustomTools 只在缓存未建时跑一次");

  // canonical specs 与 registry 同缓存：每回合每步拿到同一个数组对象
  const specs = backend._canonicalToolSpecs(first);
  assert.equal(backend._canonicalToolSpecs(first), specs);
  assert.deepEqual(specs.map((spec) => spec.name), ["ls"]);

  // 失效路径 1：公开的 invalidateRegistryCache()
  backend.invalidateRegistryCache();
  const rebuilt = backend._buildRegistry(runner.cwd, gateway);
  assert.equal(builds, 2, "显式失效后重建");
  assert.notEqual(rebuilt, first);

  // 失效路径 2：setActiveToolsByName 收窄允许集 → 缓存作废
  backend.setActiveToolsByName(["ls"]);
  const narrowed = backend._buildRegistry(runner.cwd, gateway);
  assert.equal(builds, 3, "允许集变化后重建");
  assert.ok(narrowed.has("ls"));
});

test("agents：listAgents 带 TTL 缓存 —— 命中时不重复扫盘，返回副本", async () => {
  const fsModule = await import("node:fs");
  const { listAgents, resetAgentsCache } = await import("../src/harness/agents.js");
  const realReaddir = fsModule.default.readdirSync;
  let scans = 0;
  fsModule.default.readdirSync = function patched(...args) {
    scans += 1;
    return realReaddir.apply(this, args);
  };
  try {
    resetAgentsCache();
    const first = listAgents({});
    assert.ok(first.some((agent) => agent.name === "worker"), "内置档案在内");
    assert.ok(scans >= 1, "第一次真实扫盘");

    const second = listAgents({});
    assert.deepEqual(second, first);
    assert.equal(scans, 1, "TTL 内命中缓存，不再扫盘");

    // 返回的是副本：调用方的改动不会污染缓存
    second.push({ name: "mutation" });
    assert.equal(listAgents({}).some((agent) => agent.name === "mutation"), false);
  } finally {
    fsModule.default.readdirSync = realReaddir;
    resetAgentsCache();
  }
});
