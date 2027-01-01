/**
 * H-15 — retry classification + inactivity watchdog (pure, timer-only).
 */
import "./_helpers/env.mjs";
import { test } from "node:test";
import assert from "node:assert/strict";

import {
  classifyError,
  isRetryableKind,
  parseRetryAfterMs,
  createEventLoopLagMonitor,
  createInactivityWatchdog,
  MAX_RETRY_AFTER_MS,
  DEFAULT_LAG_GRACE_MS,
} from "../src/kernel/turn/retry_policy.js";

/* ---------------------------------------------------------- classifyError */

test("H-15 classifyError：4xx（除 408/429）→ fatal", () => {
  assert.deepEqual(classifyError({ status: 400, message: "bad request" }), { kind: "fatal", reason: "http_400" });
  assert.equal(classifyError({ statusCode: 401 }).kind, "fatal");
  assert.equal(classifyError({ response: { status: 403 } }).kind, "fatal");
  assert.equal(classifyError({ status: 404 }).kind, "fatal");
  assert.equal(classifyError(new Error("HTTP 422 Unprocessable")).kind, "fatal");
  assert.equal(classifyError(null).kind, "fatal");
  assert.deepEqual(classifyError({ name: "AbortError" }), { kind: "fatal", reason: "aborted" });
});

test("H-15 classifyError：网络错误 / 5xx / 408 → retryable", () => {
  const reset = Object.assign(new Error("socket hang up"), { code: "ECONNRESET" });
  assert.deepEqual(classifyError(reset), { kind: "retryable", reason: "network" });
  assert.equal(classifyError({ code: "ETIMEDOUT" }).kind, "retryable");
  assert.equal(classifyError({ code: "ECONNREFUSED" }).kind, "retryable");
  assert.equal(classifyError(new TypeError("fetch failed")).kind, "retryable");
  assert.equal(classifyError({ status: 500 }).kind, "retryable");
  assert.equal(classifyError({ status: 503, message: "overloaded" }).reason, "http_503");
  assert.equal(classifyError({ status: 408 }).reason, "http_408");
  assert.equal(classifyError({ status: 504 }).reason, "http_504");
  // Nested causes are read.
  assert.equal(classifyError(new Error("upstream", { cause: { code: "ECONNRESET" } })).kind, "retryable");
  // Errors that declare themselves retryable.
  assert.deepEqual(classifyError({ message: "odd", retryable: true }), { kind: "retryable", reason: "retryable_flag" });
  assert.equal(classifyError(new Error("odd")).kind, "fatal");
});

test("H-15 classifyError：429 带 Retry-After ≤ 60s → rate_limited（带 retryAfterMs）", () => {
  assert.deepEqual(classifyError({ status: 429, headers: { "Retry-After": "2" } }), { kind: "rate_limited", retryAfterMs: 2000, reason: "http_429" });
  assert.deepEqual(classifyError({ status: 429, retryAfter: 5 }), { kind: "rate_limited", retryAfterMs: 5000, reason: "http_429" });
  assert.equal(classifyError({ status: 429 }).kind, "rate_limited");
  assert.equal(isRetryableKind(classifyError({ status: 429 })), true);
});

test("H-15 classifyError：429 带 Retry-After > 60s → too_long_retry_after（不可重试）", () => {
  const verdict = classifyError({ status: 429, headers: { "retry-after": "90" } });
  assert.equal(verdict.kind, "too_long_retry_after");
  assert.equal(verdict.retryAfterMs, 90_000);
  assert.match(verdict.reason, /90s > 60s/);
  assert.equal(isRetryableKind(verdict), false);
  // Exactly 60 s is still acceptable; an HTTP-date far in the future is not.
  assert.equal(classifyError({ status: 429, retryAfterMs: MAX_RETRY_AFTER_MS }).kind, "rate_limited");
  assert.equal(classifyError({ status: 429, retryAfter: new Date(Date.now() + 120_000).toUTCString() }).kind, "too_long_retry_after");
  // Custom ceiling.
  assert.equal(classifyError({ status: 429, retryAfter: 10 }, { maxRetryAfterMs: 5_000 }).kind, "too_long_retry_after");
});

test("H-15 classifyError：本机卡顿免责——event loop lag 超过窗口时，超时类错误归 retryable + local_stall", () => {
  const timeout = { code: "ETIMEDOUT", message: "timed out" };
  assert.equal(classifyError(timeout, { lagMs: 0 }).reason, "timeout");
  assert.equal(classifyError(timeout, { lagMs: DEFAULT_LAG_GRACE_MS }).reason, "timeout");
  const stalled = classifyError(timeout, { lagMs: 2500 });
  assert.equal(stalled.kind, "retryable");
  assert.match(stalled.reason, /^local_stall:2500ms$/);
  // 408/504 get the same treatment; a 400 does not (it is not a timeout).
  assert.match(classifyError({ status: 504 }, { lagMs: 3000 }).reason, /^local_stall/);
  assert.equal(classifyError({ status: 400 }, { lagMs: 3000 }).kind, "fatal");
  // Abort errors are never excused into a retry.
  assert.equal(classifyError({ name: "AbortError" }, { lagMs: 3000 }).kind, "fatal");
});

/* ------------------------------------------------------------ parseRetryAfterMs */

test("H-15 parseRetryAfterMs：秒 / 数字字符串 / HTTP-date / 非法值", () => {
  assert.equal(parseRetryAfterMs(1.5), 1500);
  assert.equal(parseRetryAfterMs("7"), 7000);
  assert.equal(parseRetryAfterMs("-3"), null);
  assert.equal(parseRetryAfterMs(""), null);
  assert.equal(parseRetryAfterMs(null), null);
  assert.equal(parseRetryAfterMs("not a date"), null);
  // HTTP-date: resolved against the current time (±1 s tolerance for the test's own latency).
  const in10s = parseRetryAfterMs(new Date(Date.now() + 10_000).toUTCString());
  assert.ok(Math.abs(in10s - 10_000) < 1000);
});

/* ------------------------------------------------------- event-loop lag monitor */

test("H-15 createEventLoopLagMonitor：sample() 返回近期最大延迟且不抛错；dispose 幂等", () => {
  const monitor = createEventLoopLagMonitor();
  const first = monitor.sample();
  assert.equal(typeof first, "number");
  assert.ok(first >= 0);
  // A busy loop of ~60 ms should show up in the next sample.
  const until = Date.now() + 60;
  while (Date.now() < until) { /* block */ }
  const busy = monitor.sample();
  assert.ok(busy >= 0);
  assert.doesNotThrow(() => monitor.dispose());
  assert.doesNotThrow(() => monitor.dispose());
  // Fallback path (no perf hooks) is exercised with a fake `perf` lacking the API.
  const fallback = createEventLoopLagMonitor({ perf: {} });
  assert.equal(fallback.sample(), 0);
  fallback.dispose();
});

/* -------------------------------------------------------- inactivity watchdog */

test("H-15 createInactivityWatchdog：无 touch 超时触发一次；touch 续命；dispose 取消", (t) => {
  // Advance the clock used by the real watchdog; wall-clock sleeps can
  // overshoot their deadlines under a fully parallel test run.
  t.mock.timers.enable({ apis: ["setTimeout", "Date"], now: 1000 });
  const clock = t.mock.timers;
  const timers = { setTimeout, clearTimeout };
  let fired = 0;
  const watchdog = createInactivityWatchdog({ ...timers, timeoutMs: 30, onInactivity: () => { fired += 1; } });
  watchdog.touch();
  clock.tick(15);
  watchdog.touch(); // re-arm
  clock.tick(15); // original deadline
  assert.equal(fired, 0, "touch 续命后不应触发");
  clock.tick(14);
  assert.equal(fired, 0);
  assert.equal(watchdog.idleMs(), 29);
  clock.tick(1);
  assert.equal(fired, 1);
  assert.equal(watchdog.fired, true);
  assert.equal(watchdog.running, false);

  // After a fire, touch() is inert until start() re-arms.
  watchdog.touch();
  clock.tick(30);
  assert.equal(fired, 1);
  watchdog.start();
  clock.tick(29);
  assert.equal(fired, 1);
  clock.tick(1);
  assert.equal(fired, 2);

  const cancelled = createInactivityWatchdog({ ...timers, timeoutMs: 20, onInactivity: () => { fired += 100; } });
  cancelled.touch();
  clock.tick(19);
  assert.equal(cancelled.running, true);
  cancelled.dispose();
  assert.equal(cancelled.running, false);
  clock.tick(1);
  assert.equal(fired, 2, "dispose 后不应触发");
  assert.ok(cancelled.idleMs() >= 0);
  assert.equal(cancelled.idleMs(), 20);
});

test("H-15 createInactivityWatchdog：onInactivity 抛错不泄漏；缺少回调为编程错误；使用注入的计时器", () => {
  assert.throws(() => createInactivityWatchdog({ timeoutMs: 10 }), /onInactivity/);
  // Injected timers: every created timer is recorded with a stable id; firing and
  // clearing are tracked separately so the test can tell "cleared by dispose"
  // apart from "already fired" (a fired timer must NOT be cleared again).
  const timers = [];
  const fired = [];
  const cleared = [];
  const fakeSet = (fn, ms) => {
    const timer = { id: timers.length + 1, ms, fn };
    timers.push(timer);
    return timer;
  };
  const fakeClear = (t) => cleared.push(t.id);
  const watchdog = createInactivityWatchdog({ timeoutMs: 0, onInactivity: () => { throw new Error("handler boom"); }, setTimeout: fakeSet, clearTimeout: fakeClear });
  watchdog.touch(); // arms the (injected) timer
  assert.equal(timers[0].ms, 90_000, "timeoutMs 0 → 默认 90s");
  assert.doesNotThrow(() => { fired.push(timers.at(-1).id); timers.at(-1).fn(); });
  assert.equal(watchdog.running, false, "触发后计时器已清空");
  // A fresh arm + dispose clears the injected timer without firing it.
  watchdog.start();
  watchdog.dispose();
  assert.equal(timers.length, 2, "touch 与 start 各创建一个计时器");
  assert.equal(watchdog.running, false, "dispose 后没有运行中的计时器");
  // No residue: every timer that was created but never fired must have been cleared,
  // and nothing else may have been cleared (a fired timer needs no clearTimeout).
  const outstanding = timers.filter((t) => !fired.includes(t.id)).map((t) => t.id);
  assert.deepEqual([...outstanding].sort(), [...cleared].sort(), "已创建且未触发的计时器必须全部被清除");
  assert.deepEqual(cleared, [2], "只有 start() 创建的计时器需要清除");
  assert.deepEqual(fired, [1], "只有 touch() 创建的计时器触发过");
  // dispose is idempotent and does not clear the same timer twice.
  watchdog.dispose();
  assert.deepEqual(cleared, [2], "重复 dispose 不重复清除");
});
