/**
 * 03-aux-model §04 — 后台调度：优先级 标题 > 总结 > 复盘；后台并发从 1 开始；
 * 主对话繁忙时暂停低优先级工作（标题照常）；延迟任务的取消与替换；
 * 运行中任务的信号中止；按会话取消。
 */
import "./_helpers/env.mjs";
import { test } from "node:test";
import { spawnSync } from "node:child_process";
import { fileURLToPath } from "node:url";
import { setImmediate as nextTurn } from "node:timers/promises";
import assert from "node:assert/strict";

import { AUX_PURPOSES } from "../src/kernel/model/gateway.js";
import {
  AUX_PRIORITY,
  MAIN_BUSY_POLICIES,
  PURPOSE_PRIORITY,
  AuxScheduler,
  priorityForPurpose,
} from "../src/auxmodel/scheduler.js";

const sleep = (ms) => new Promise((resolve) => setTimeout(resolve, ms));

function deferred() {
  let resolve;
  const promise = new Promise((res) => {
    resolve = res;
  });
  return { promise, resolve };
}

test("purpose → 优先级映射：标题 > 总结 > 复盘", () => {
  assert.deepEqual({ ...PURPOSE_PRIORITY }, {
    [AUX_PURPOSES.TITLE]: AUX_PRIORITY.HIGH,
    [AUX_PURPOSES.SESSION_SUMMARY]: AUX_PRIORITY.NORMAL,
    [AUX_PURPOSES.REFLECTION]: AUX_PRIORITY.LOW,
  });
  assert.equal(priorityForPurpose(AUX_PURPOSES.TITLE), AUX_PRIORITY.HIGH);
  assert.equal(priorityForPurpose(AUX_PURPOSES.SESSION_SUMMARY), AUX_PRIORITY.NORMAL);
  assert.equal(priorityForPurpose(AUX_PURPOSES.REFLECTION), AUX_PRIORITY.LOW);
  assert.equal(priorityForPurpose("Title"), AUX_PRIORITY.HIGH, "大小写归一");
  assert.equal(priorityForPurpose("unknown_purpose"), AUX_PRIORITY.NORMAL, "未知用途按普通优先级");
  assert.equal(priorityForPurpose(""), AUX_PRIORITY.NORMAL);
  assert.ok(AUX_PRIORITY.HIGH < AUX_PRIORITY.NORMAL && AUX_PRIORITY.NORMAL < AUX_PRIORITY.LOW);
});

test("并发从 1 开始：同一时刻只运行一个后台任务；排队按优先级出队", async () => {
  const scheduler = new AuxScheduler(); // 默认 concurrency 1
  assert.equal(scheduler.concurrency, 1);
  const started = [];
  const settled = [];
  scheduler.onSettled((task, outcome) => settled.push([task.taskId, outcome.status]));

  // 占住唯一执行槽。
  const blocker = deferred();
  scheduler.enqueue({ taskId: "blocker", purpose: AUX_PURPOSES.TITLE, run: () => blocker.promise });
  await sleep(5);
  assert.deepEqual(scheduler.running().map((task) => task.taskId), ["blocker"]);

  // 低→高依次入队：出队顺序应为 标题 > 总结 > 复盘。
  const reflection = deferred();
  const summary = deferred();
  const title = deferred();
  scheduler.enqueue({ taskId: "reflection", purpose: AUX_PURPOSES.REFLECTION, run: () => { started.push("reflection"); return reflection.promise; } });
  scheduler.enqueue({ taskId: "summary", purpose: AUX_PURPOSES.SESSION_SUMMARY, run: () => { started.push("summary"); return summary.promise; } });
  scheduler.enqueue({ taskId: "title", purpose: AUX_PURPOSES.TITLE, run: () => { started.push("title"); return title.promise; } });
  assert.equal(scheduler.pending(), 3);

  blocker.resolve(null);
  await sleep(5);
  assert.deepEqual(started, ["title"], "最高优先级（标题）先出队");
  title.resolve(null);
  await sleep(5);
  assert.deepEqual(started, ["title", "summary"]);
  summary.resolve(null);
  await sleep(5);
  assert.deepEqual(started, ["title", "summary", "reflection"]);
  reflection.resolve(null);
  await scheduler.drain();
  assert.deepEqual(settled, [
    ["blocker", "completed"],
    ["title", "completed"],
    ["summary", "completed"],
    ["reflection", "completed"],
  ]);
  assert.equal(scheduler.pending(), 0);
  assert.equal(scheduler.running().length, 0);
});

test("同优先级内保持先进先出", async () => {
  const scheduler = new AuxScheduler();
  const order = [];
  const blocker = deferred();
  const make = (id) => () => { order.push(id); return Promise.resolve(null); };
  scheduler.enqueue({ taskId: "b", purpose: AUX_PURPOSES.TITLE, run: () => blocker.promise });
  scheduler.enqueue({ taskId: "s1", purpose: AUX_PURPOSES.SESSION_SUMMARY, run: make("s1") });
  scheduler.enqueue({ taskId: "s2", purpose: AUX_PURPOSES.SESSION_SUMMARY, run: make("s2") });
  scheduler.enqueue({ taskId: "s3", purpose: AUX_PURPOSES.SESSION_SUMMARY, run: make("s3") });
  blocker.resolve(null);
  await scheduler.drain();
  assert.deepEqual(order, ["s1", "s2", "s3"]);
});

test("主对话繁忙：默认策略暂停低优先级（标题继续）；空闲后恢复", async () => {
  const scheduler = new AuxScheduler(); // pause_below_title（默认）
  assert.equal(scheduler.mainBusyPolicy, MAIN_BUSY_POLICIES.PAUSE_BELOW_TITLE);
  const ran = [];
  const make = (id) => () => { ran.push(id); return Promise.resolve(null); };

  scheduler.setMainBusy(true);
  assert.equal(scheduler.isMainBusy(), true);
  scheduler.enqueue({ taskId: "summary", purpose: AUX_PURPOSES.SESSION_SUMMARY, run: make("summary") });
  scheduler.enqueue({ taskId: "reflection", purpose: AUX_PURPOSES.REFLECTION, run: make("reflection") });
  scheduler.enqueue({ taskId: "title", purpose: AUX_PURPOSES.TITLE, run: make("title") });
  await sleep(10);
  assert.deepEqual(ran, ["title"], "繁忙时只有标题（最高优先级）继续");
  assert.equal(scheduler.pending(), 2, "总结与复盘被暂停");

  scheduler.setMainBusy(false);
  await scheduler.drain();
  assert.deepEqual(ran, ["title", "summary", "reflection"], "空闲后按优先级恢复");
});

test("主对话繁忙：pause_all 策略连标题也暂停", async () => {
  const scheduler = new AuxScheduler({ mainBusyPolicy: MAIN_BUSY_POLICIES.PAUSE_ALL });
  const ran = [];
  scheduler.setMainBusy(true);
  scheduler.enqueue({ taskId: "title", purpose: AUX_PURPOSES.TITLE, run: () => { ran.push("title"); return Promise.resolve(null); } });
  await sleep(10);
  assert.deepEqual(ran, []);
  assert.equal(scheduler.pending(), 1);
  scheduler.setMainBusy(false);
  await scheduler.drain();
  assert.deepEqual(ran, ["title"]);
});

test("按会话标记繁忙：只暂停该会话的低优先级任务", async () => {
  const scheduler = new AuxScheduler();
  const ran = [];
  const make = (id) => () => { ran.push(id); return Promise.resolve(null); };
  scheduler.setMainBusy("s1", true);
  assert.equal(scheduler.isMainBusy("s1"), true);
  assert.equal(scheduler.isMainBusy("s2"), false);
  assert.equal(scheduler.isMainBusy(), false, "全局未繁忙");

  scheduler.enqueue({ taskId: "recap1", sessionId: "s1", purpose: AUX_PURPOSES.SESSION_SUMMARY, run: make("recap1") });
  scheduler.enqueue({ taskId: "recap2", sessionId: "s2", purpose: AUX_PURPOSES.SESSION_SUMMARY, run: make("recap2") });
  await sleep(10);
  assert.deepEqual(ran, ["recap2"], "只有 s2 的回顾运行");
  scheduler.setMainBusy("s1", false);
  await scheduler.drain();
  assert.deepEqual(ran, ["recap2", "recap1"]);
});

test("运行中的任务不被繁忙标记抢占（只暂停“开始新工作”）", async () => {
  const scheduler = new AuxScheduler();
  const ran = [];
  const summary = deferred();
  scheduler.enqueue({ taskId: "summary", purpose: AUX_PURPOSES.SESSION_SUMMARY, run: () => { ran.push("summary"); return summary.promise; } });
  await sleep(5);
  scheduler.setMainBusy(true); // 运行中 → 不中止
  summary.resolve(null);
  await scheduler.drain();
  assert.deepEqual(ran, ["summary"], "运行中的调用照常完成");
});

test("延迟任务：到点入队；新消息到达取消尚未开始的任务（abortRunning:false）", async () => {
  const scheduler = new AuxScheduler();
  const ran = [];
  const run = () => { ran.push("recap"); return Promise.resolve(null); };
  scheduler.enqueue({ taskId: "recap:s1", sessionId: "s1", purpose: AUX_PURPOSES.SESSION_SUMMARY, delayMs: 5_000, run });
  assert.equal(scheduler.pending(), 1, "10 分钟窗口内处于等待");
  const cancelled = scheduler.cancel("recap:s1", { abortRunning: false });
  assert.equal(cancelled, true);
  assert.equal(scheduler.pending(), 0);
  await sleep(30);
  assert.deepEqual(ran, [], "取消后永不再运行");
});

test("延迟任务：replace 用同 taskId 重新武装（每轮重置空闲窗口）", async (t) => {
  t.mock.timers.enable({ apis: ["setTimeout"] });
  const scheduler = new AuxScheduler();
  const ran = [];
  const run = () => { ran.push("check"); return Promise.resolve(null); };
  scheduler.enqueue({ taskId: "recap:s1", purpose: AUX_PURPOSES.SESSION_SUMMARY, delayMs: 80, run });
  t.mock.timers.tick(20);
  scheduler.enqueue({ taskId: "recap:s1", purpose: AUX_PURPOSES.SESSION_SUMMARY, delayMs: 80, replace: true, run });
  assert.equal(scheduler.pending(), 1, "旧任务被替换而非叠加");
  t.mock.timers.tick(60); // the original timer would fire now
  await nextTurn();
  assert.deepEqual(ran, []);
  assert.equal(scheduler.pending(), 1);
  t.mock.timers.tick(20);
  await scheduler.drain();
  assert.deepEqual(ran, ["check"], "只触发最后一次武装的检查");
});

// Real clocks, no test-runner/IPC host in the child. The parent timeout only
// fails the test if production accidentally starts keeping the child alive.
test("pending recap and silent credential bridge do not keep a hostless process alive", () => {
  const program = `
    import { AuxScheduler } from "./src/auxmodel/scheduler.js";
    import { createCryptoBridge } from "./src/desktop/credentials.js";
    const scheduler = new AuxScheduler();
    let ran = false;
    let sent = 0;
    scheduler.enqueue({ taskId: "pending", delayMs: 60_000, run: () => { ran = true; } });
    const bridge = createCryptoBridge({ send: () => { sent++; }, timeoutMs: 60_000 });
    void bridge.providerCrypto.encrypt("test-only").catch(() => {});
    // Registering a pending drain must not silently ref the background timer.
    void scheduler.drain();
    process.once("beforeExit", () => console.log(JSON.stringify({
      queued: scheduler.pending(), ran, sent, pending: bridge.pending,
    })));
  `;
  const proc = spawnSync(process.execPath, ["--input-type=module", "--eval", program], {
    cwd: fileURLToPath(new URL("../", import.meta.url)),
    windowsHide: true, encoding: "utf8", timeout: 10_000,
  });
  assert.ifError(proc.error);
  assert.equal(proc.signal, null);
  assert.equal(proc.status, 0, proc.stderr);
  assert.deepEqual(JSON.parse(proc.stdout), { queued: 1, ran: false, sent: 1, pending: 1 });
});

test("取消运行中的任务：abortRunning:true 通过 AbortSignal 中止；false 则放行", async () => {
  // abortRunning: true → run 内部感知 signal.aborted 并退出。
  const scheduler = new AuxScheduler();
  let observedAbort = null;
  const slow = deferred();
  const outcome = deferred();
  scheduler.onSettled((task, result) => outcome.resolve([task.taskId, result.status]));
  scheduler.enqueue({
    taskId: "recap:s1",
    purpose: AUX_PURPOSES.SESSION_SUMMARY,
    run: ({ signal }) => {
      observedAbort = signal;
      return slow.promise.then(() => (signal.aborted ? Promise.reject(Object.assign(new Error("aborted"), { name: "AbortError" })) : null));
    },
  });
  await sleep(5);
  assert.equal(scheduler.cancel("recap:s1", { abortRunning: true }), true);
  assert.equal(observedAbort.aborted, true, "运行中任务收到中止信号");
  slow.resolve(null);
  const [taskId, status] = await outcome.promise;
  assert.equal(taskId, "recap:s1");
  assert.equal(status, "aborted");
  await scheduler.drain();

  // abortRunning: false → 会话删除前的“取消未开始”语义不杀运行中调用。
  const scheduler2 = new AuxScheduler();
  let finished = false;
  const slow2 = deferred();
  scheduler2.enqueue({
    taskId: "recap:s2",
    purpose: AUX_PURPOSES.SESSION_SUMMARY,
    run: () => slow2.promise.then(() => {
      finished = true;
      return null;
    }),
  });
  await sleep(5);
  assert.equal(scheduler2.cancel("recap:s2", { abortRunning: false }), false);
  slow2.resolve(null);
  await scheduler2.drain();
  assert.equal(finished, true, "运行中的调用未被取消打断");
});

test("cancelSession：会话删除/功能关闭 → 清空该会话全部任务（含运行中）", async () => {
  const scheduler = new AuxScheduler();
  const ran = [];
  const slow = deferred();
  const aborted = [];
  scheduler.onSettled((task, outcome) => {
    if (outcome.status !== "completed") aborted.push([task.taskId, outcome.status]);
  });
  scheduler.enqueue({ taskId: "recap:s1", sessionId: "s1", purpose: AUX_PURPOSES.SESSION_SUMMARY, delayMs: 5_000, run: () => { ran.push("delayed"); } });
  scheduler.enqueue({
    taskId: "reflection:s1:t1",
    sessionId: "s1",
    purpose: AUX_PURPOSES.REFLECTION,
    run: ({ signal }) => slow.promise.then(() => (signal.aborted ? Promise.reject(Object.assign(new Error("x"), { name: "AbortError" })) : { ran: ran.push("reflection") })),
  });
  scheduler.enqueue({ taskId: "recap:s2", sessionId: "s2", purpose: AUX_PURPOSES.SESSION_SUMMARY, run: () => { ran.push("s2"); } });
  await sleep(5);
  const count = scheduler.cancelSession("s1");
  assert.equal(count, 2, "等待中 + 运行中都被处理");
  slow.resolve(null);
  await scheduler.drain();
  assert.deepEqual(ran, ["s2"], "s1 的任务全部消失");
  assert.deepEqual(aborted.filter(([id]) => id.startsWith("recap:s1") || id.startsWith("reflection:s1")).map(([id, status]) => [id, status]),
    [["recap:s1", "cancelled"], ["reflection:s1:t1", "aborted"]], "旧结果回写由服务层守卫拒绝");
});

test("任务失败不阻塞队列；stop() 清空并等待收尾", async () => {
  const scheduler = new AuxScheduler();
  const ran = [];
  scheduler.enqueue({ taskId: "bad", purpose: AUX_PURPOSES.TITLE, run: () => Promise.reject(new Error("boom")) });
  scheduler.enqueue({ taskId: "good", purpose: AUX_PURPOSES.TITLE, run: () => { ran.push("good"); return Promise.resolve(null); } });
  await scheduler.drain();
  assert.deepEqual(ran, ["good"], "失败任务释放执行槽");

  const slow = deferred();
  scheduler.enqueue({ taskId: "late", purpose: AUX_PURPOSES.SESSION_SUMMARY, run: () => slow.promise });
  scheduler.enqueue({ taskId: "never", purpose: AUX_PURPOSES.SESSION_SUMMARY, delayMs: 60_000, run: () => { ran.push("never"); } });
  const stopping = scheduler.stop();
  slow.resolve(null);
  await stopping;
  assert.deepEqual(ran, ["good"], "stop 丢弃排队任务");
  await sleep(30);
  assert.equal(ran.includes("never"), false);
  // 参数校验。
  assert.throws(() => scheduler.enqueue({ run: () => {} }), TypeError);
  assert.throws(() => scheduler.enqueue({ taskId: "x" }), TypeError);
});

test("并发可调（并发 2 时两个任务同时运行）", async () => {
  const scheduler = new AuxScheduler({ concurrency: 2 });
  const a = deferred();
  const b = deferred();
  const started = [];
  scheduler.enqueue({ taskId: "a", purpose: AUX_PURPOSES.TITLE, run: () => { started.push("a"); return a.promise; } });
  scheduler.enqueue({ taskId: "b", purpose: AUX_PURPOSES.SESSION_SUMMARY, run: () => { started.push("b"); return b.promise; } });
  await sleep(10);
  assert.deepEqual(started, ["a", "b"]);
  assert.equal(scheduler.running().length, 2);
  a.resolve(null);
  b.resolve(null);
  await scheduler.drain();
});
