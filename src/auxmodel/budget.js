/**
 * AgentFusion aux services — token & money budget (docs/product-update/03-aux-model.md §04).
 *
 * Two distinct limits, both owned here:
 *
 *  1. **Per-call caps** (`AUX_BUDGET_DEFAULTS.purposes`): every aux request —
 *     prompts included — must fit `input` tokens and may emit at most `output`
 *     tokens. `planRequest()` clamps a request into those caps, compressing the
 *     user content first ("超过预算先压缩输入"). A request whose system prompt
 *     alone busts the cap reports `fits: false` and the caller defers/skips.
 *
 *  2. **Daily envelope** ("日预算先按最大用量预留，再按实际消耗结算"): the day is
 *     *reserved* from planned call counts × per-call caps (the doc's example:
 *     50 titles + 10 summaries + 2 reflections → 36,000 input / 4,640 output
 *     tokens), then *settled* by actual usage via `record()`. `canAfford()`
 *     checks the worst-case estimate of the next call against what is left.
 *
 * Money: when a strict `moneyLimit` is configured and prices are unknown, every
 * automatic call is paused (`canAfford()` → `price_unknown`) instead of blindly
 * billed; with prices known the projected cost is checked against the limit.
 *
 * Pure bookkeeping, no model calls — everything is offline-testable.
 */
import { AUX_PURPOSES } from "../kernel/model/gateway.js";
import { estimateTokens } from "../kernel/context/budget.js";

/** Structural overhead of one request (message framing), kept in the input cap. */
const REQUEST_OVERHEAD_TOKENS = 4;

/**
 * Trial budgets (试用值，含提示词) of the three aux purposes.
 * @type {Readonly<Record<string, Readonly<{input: number, output: number}>>>}
 */
export const AUX_BUDGET_DEFAULTS = Object.freeze({
  [AUX_PURPOSES.TITLE]: Object.freeze({ input: 320, output: 32 }),
  [AUX_PURPOSES.SESSION_SUMMARY]: Object.freeze({ input: 1600, output: 240 }),
  [AUX_PURPOSES.REFLECTION]: Object.freeze({ input: 2000, output: 320 }),
});

/**
 * Planned daily call counts used to RESERVE the daily envelope (worst case).
 * Frequencies per session/task are enforced by the services, not here.
 * @type {Readonly<Record<string, number>>}
 */
export const AUX_DAILY_COUNTS = Object.freeze({
  [AUX_PURPOSES.TITLE]: 50,
  [AUX_PURPOSES.SESSION_SUMMARY]: 10,
  [AUX_PURPOSES.REFLECTION]: 2,
});

/** Which end of the content survives compression. */
export const KEEP = Object.freeze({ HEAD: "head", TAIL: "tail" });

/**
 * Longest prefix (or suffix) of `text` whose token estimate stays within
 * `maxTokens`. Never splits a surrogate pair. Linear scan from the cheap end —
 * content here is already excerpt-sized.
 * @param {string} text
 * @param {number} maxTokens
 * @param {"head"|"tail"} keep
 * @returns {string}
 */
function trimToTokens(text, maxTokens, keep) {
  if (maxTokens <= 0) return "";
  const chars = Array.from(text);
  if (keep === KEEP.TAIL) {
    let used = 0;
    let start = chars.length;
    while (start > 0) {
      const cost = estimateTokens(chars[start - 1]) || 1;
      if (used + cost > maxTokens) break;
      used += cost;
      start -= 1;
    }
    return chars.slice(start).join("");
  }
  let used = 0;
  let end = 0;
  while (end < chars.length) {
    const cost = estimateTokens(chars[end]) || 1;
    if (used + cost > maxTokens) break;
    used += cost;
    end += 1;
  }
  return chars.slice(0, end).join("");
}

/** Calendar day key of a millisecond timestamp ("2026-12-30"). */
function dayKeyOf(now) {
  return new Date(now()).toISOString().slice(0, 10);
}

export function normalizeAuxPrices(prices) {
  if (!prices || typeof prices !== "object") return null;
  const {inputPerMillion, outputPerMillion} = prices;
  if (![inputPerMillion, outputPerMillion].every(n => typeof n === "number" && Number.isFinite(n) && n >= 0)) return null;
  return {inputPerMillion, outputPerMillion};
}

export class AuxBudget {
  /**
   * @param {Object} [options]
   * @param {Record<string, {input: number, output: number}>} [options.purposes]  Per-call caps by purpose.
   * @param {Record<string, number>} [options.dailyCounts]                        Planned calls/day by purpose (reservation basis).
   * @param {{inputPerMillion: number, outputPerMillion: number}|null} [options.prices]  Prices of the chosen aux model.
   * @param {number|null} [options.moneyLimit]                                    Strict money limit for the day; null disables money checks.
   * @param {() => number} [options.now]                                          Injectable clock (ms).
   */
  constructor({
    purposes = AUX_BUDGET_DEFAULTS,
    dailyCounts = AUX_DAILY_COUNTS,
    prices = null,
    moneyLimit = null,
    now = () => Date.now(),
    storage = null,
  } = {}) {
    this.purposes = { ...purposes };
    this.dailyCounts = { ...dailyCounts };
    this.prices = normalizeAuxPrices(prices);
    this.moneyLimit = Number.isFinite(Number(moneyLimit)) && moneyLimit !== null ? Number(moneyLimit) : null;
    this.now = typeof now === "function" ? now : () => Date.now();
    this._storage = storage && typeof storage.load === "function" && typeof storage.save === "function" ? storage : null;
    this._day = dayKeyOf(this.now);
    this._spent = this._emptySpent();
    this._inFlight = new Map();
    this._nextReservationId = 1;
    // WeakSet 按 usage 对象去重：无内存泄漏，且防止同一笔调用被多处重复结算。
    this._settledUsage = new WeakSet();
    this._loadPersisted();
  }

  /** Zeroed settlement counters. */
  _emptySpent() {
    return { input: 0, output: 0, cost: 0, calls: 0, byPurpose: {} };
  }

  /** 从持久化账本恢复当日消耗（跨日自动丢弃旧日数据）。 */
  _loadPersisted() {
    if (!this._storage) return;
    try {
      const saved = this._storage.load();
      if (!saved || typeof saved !== "object" || saved.day !== this._day) return;
      const raw = saved.spent;
      if (!raw || typeof raw !== "object") return;
      const spent = this._emptySpent();
      spent.input = Math.max(0, Number(raw.input) || 0);
      spent.output = Math.max(0, Number(raw.output) || 0);
      spent.cost = Math.max(0, Number(raw.cost) || 0);
      spent.calls = Math.max(0, Math.floor(Number(raw.calls) || 0));
      if (raw.byPurpose && typeof raw.byPurpose === "object") {
        for (const [purpose, entry] of Object.entries(raw.byPurpose)) {
          if (!entry || typeof entry !== "object") continue;
          spent.byPurpose[purpose] = {
            input: Math.max(0, Number(entry.input) || 0),
            output: Math.max(0, Number(entry.output) || 0),
            cost: Math.max(0, Number(entry.cost) || 0),
            calls: Math.max(0, Math.floor(Number(entry.calls) || 0)),
          };
        }
      }
      this._spent = spent;
    } catch {
      /* 账本读取异常不得阻塞启动 */
    }
  }

  /** 持久化当日账本快照。 */
  _savePersisted() {
    if (!this._storage) return;
    try {
      this._storage.save({
        day: this._day,
        spent: {
          ...this._spent,
          byPurpose: Object.fromEntries(Object.entries(this._spent.byPurpose).map(
            ([purpose, entry]) => [purpose, { ...entry }],
          )),
        },
        updatedAt: this.now(),
      });
    } catch {
      /* 账本写入异常不得弄崩已完成的调用 */
    }
  }

  /** Roll the settlement counters over when the calendar day changed. */
  _rollDay() {
    const day = dayKeyOf(this.now);
    if (day !== this._day) {
      this._day = day;
      this._spent = this._emptySpent();
      this._inFlight.clear();
      this._savePersisted();
    }
  }

  /** 当前所有在途预留的合计用量。 */
  _inFlightTotals() {
    let input = 0;
    let output = 0;
    let cost = 0;
    for (const item of this._inFlight.values()) {
      input += item.input;
      output += item.output;
      cost += item.cost;
    }
    return { input, output, cost, count: this._inFlight.size };
  }

  /**
   * Per-call caps of a purpose (a frozen copy) or null when unknown.
   * @param {string} purpose
   * @returns {{input: number, output: number}|null}
   */
  purposeCaps(purpose) {
    const caps = this.purposes[purpose];
    if (!caps || typeof caps !== "object") return null;
    const input = Number(caps.input);
    const output = Number(caps.output);
    if (!Number.isFinite(input) || input <= 0 || !Number.isFinite(output) || output <= 0) return null;
    return { input, output };
  }

  /**
   * Clamp one aux request into the per-call caps of its purpose.
   * Compression trims the USER content (head or tail, caller's choice) — never
   * the system prompt. `fits: false` means even the prompt alone busts the cap
   * and the caller must defer/skip the call.
   * @param {string} purpose
   * @param {{system?: string, userContent?: string, keep?: "head"|"tail"}} [input]
   * @returns {{purpose: string, system: string, userContent: string, maxOutputTokens: number,
   *            estimatedInputTokens: number, compressed: boolean, fits: boolean, reason?: string}}
   */
  planRequest(purpose, { system = "", userContent = "", keep = KEEP.HEAD } = {}) {
    const caps = this.purposeCaps(purpose);
    if (!caps) {
      return {
        purpose, system: "", userContent: "", maxOutputTokens: 0,
        estimatedInputTokens: 0, compressed: false, fits: false, reason: "unknown_purpose",
      };
    }
    const sys = typeof system === "string" ? system : "";
    const sysTokens = estimateTokens(sys);
    if (sysTokens + REQUEST_OVERHEAD_TOKENS >= caps.input) {
      return {
        purpose, system: sys, userContent: "", maxOutputTokens: caps.output,
        estimatedInputTokens: sysTokens, compressed: true, fits: false, reason: "prompt_too_large",
      };
    }
    const room = caps.input - sysTokens - REQUEST_OVERHEAD_TOKENS;
    let content = typeof userContent === "string" ? userContent : "";
    let compressed = false;
    if (estimateTokens(content) > room) {
      compressed = true;
      content = trimToTokens(content, room, keep === KEEP.TAIL ? KEEP.TAIL : KEEP.HEAD);
    }
    return {
      purpose,
      system: sys,
      userContent: content,
      maxOutputTokens: caps.output,
      estimatedInputTokens: sysTokens + estimateTokens(content) + REQUEST_OVERHEAD_TOKENS,
      compressed,
      fits: true,
    };
  }

  /**
   * The reserved daily envelope: planned counts × per-call caps
   * ("按最大用量预留"). `cost` is the worst-case money estimate when prices
   * are configured, else null (费用未知).
   * @returns {{input: number, output: number, cost: number|null}}
   */
  reservation() {
    let input = 0;
    let output = 0;
    for (const [purpose, count] of Object.entries(this.dailyCounts)) {
      const caps = this.purposeCaps(purpose);
      if (!caps) continue;
      const n = Math.max(0, Math.floor(Number(count) || 0));
      input += n * caps.input;
      output += n * caps.output;
    }
    return { input, output, cost: this.estimateCost({ input, output }) };
  }

  /**
   * Worst-case money estimate of a token pair, or null when prices are unknown.
   * @param {{input: number, output: number}} tokens
   * @returns {number|null}
   */
  estimateCost({ input = 0, output = 0 }) {
    if (!this.prices) return null;
    return (Number(input) / 1e6) * this.prices.inputPerMillion
      + (Number(output) / 1e6) * this.prices.outputPerMillion;
  }

  /**
   * Actual consumption of the day so far ("按实际消耗结算" — what `record()`
   * settled, not the reservation).
   * @returns {{input: number, output: number, cost: number, calls: number, byPurpose: Record<string, {input: number, output: number, cost: number, calls: number}>}}
   */
  spent() {
    this._rollDay();
    return {
      ...this._spent,
      byPurpose: Object.fromEntries(Object.entries(this._spent.byPurpose).map(
        ([purpose, entry]) => [purpose, { ...entry }],
      )),
    };
  }

  /**
   * Whether one more call of `purpose` fits the daily envelope. Without
   * explicit estimates the per-call caps are used (worst case). Money rules:
   * strict limit + unknown prices → paused (`price_unknown`); known prices →
   * projected cost checked against the remaining limit.
   * @param {string} purpose
   * @param {{estimatedInput?: number, estimatedOutput?: number}} [estimate]
   * @returns {{ok: boolean, reason?: "unknown_purpose"|"daily_input"|"daily_output"|"money_limit"|"price_unknown"}}
   */
  canAfford(purpose, { estimatedInput, estimatedOutput } = {}) {
    this._rollDay();
    const caps = this.purposeCaps(purpose);
    if (!caps) return { ok: false, reason: "unknown_purpose" };
    const input = Math.max(0, Math.floor(Number(estimatedInput ?? caps.input)));
    const output = Math.max(0, Math.floor(Number(estimatedOutput ?? caps.output)));
    const reserved = this.reservation();
    const inflight = this._inFlightTotals();
    if (this._spent.input + inflight.input + input > reserved.input) return { ok: false, reason: "daily_input" };
    if (this._spent.output + inflight.output + output > reserved.output) return { ok: false, reason: "daily_output" };
    if (this.moneyLimit !== null) {
      const cost = this.estimateCost({ input, output });
      if (cost === null) return { ok: false, reason: "price_unknown" };
      if (this._spent.cost + inflight.cost + cost > this.moneyLimit + 1e-12) return { ok: false, reason: "money_limit" };
    }
    return { ok: true };
  }

  /**
   * 发起模型调用前进行在途预留（防止并发超支），返回幂等的 settle / release 句柄：
   * - 模型实际调用后在 finally 调用 `settle(usage)`：释放预留并按实际消耗结算（provider 缺失 usage 时走保守预留值，防止白嫖绕过限额）。
   * - 未触达模型即取消时调用 `release()`：仅释放预留，不入账。
   * @param {string} purpose
   * @param {{estimatedInput?: number, estimatedOutput?: number}} [estimate]
   */
  reserve(purpose, { estimatedInput, estimatedOutput } = {}) {
    this._rollDay();
    const check = this.canAfford(purpose, { estimatedInput, estimatedOutput });
    if (!check.ok) return { ok: false, reason: check.reason };
    const caps = this.purposeCaps(purpose);
    const input = Math.max(0, Math.floor(Number(estimatedInput ?? caps.input)));
    const output = Math.max(0, Math.floor(Number(estimatedOutput ?? caps.output)));
    const cost = Math.max(0, this.estimateCost({ input, output }) || 0);
    const id = this._nextReservationId++;
    this._inFlight.set(id, { purpose, input, output, cost });
    let closed = false;
    return {
      ok: true,
      id,
      estimated: { input, output, cost },
      release: () => {
        if (closed) return;
        closed = true;
        this._inFlight.delete(id);
      },
      settle: (usage, { conservative = true } = {}) => {
        if (closed) return;
        closed = true;
        this._inFlight.delete(id);
        this.record(purpose, usage, { fallback: conservative ? { input, output } : null });
      },
    };
  }

  /**
   * Settle one finished call ("按实际消耗结算").
   * - 同一个 usage 对象经 WeakSet 去重，绝不重复计费，也无内存泄漏。
   * - 适配器仅返回占位 cost=0 但有真实 tokens 且已配置单价时，按 prices 折算实际费用。
   * - 通过 reserve().settle(null) 结算缺失 usage 时，使用保守预留 tokens 防止绕过日限额。
   * Never throws — accounting must not fail a finished call.
   * @param {string} purpose
   * @param {{input?: number, output?: number, cost?: number}|null} [usage]
   * @param {{fallback?: {input: number, output: number}|null}} [options]
   */
  record(purpose, usage, { fallback = null } = {}) {
    this._rollDay();
    if (!this.purposeCaps(purpose)) return;
    if (usage && typeof usage === "object") {
      if (this._settledUsage.has(usage)) return;
      this._settledUsage.add(usage);
    }
    const rawInput = Math.max(0, Number(usage?.input) || 0);
    const rawOutput = Math.max(0, Number(usage?.output) || 0);
    const rawCost = Number(usage?.cost);
    const hasExplicitCost = Number.isFinite(rawCost) && rawCost > 0;
    const hasTokens = rawInput > 0 || rawOutput > 0;

    let input = rawInput;
    let output = rawOutput;
    if (!hasTokens && !hasExplicitCost && fallback && typeof fallback === "object") {
      // Provider 未返回 usage：保守按预估/上限入账，不能记 0 绕过预算。
      input = Math.max(0, Number(fallback.input) || 0);
      output = Math.max(0, Number(fallback.output) || 0);
    }

    let cost = 0;
    if (hasExplicitCost) {
      cost = rawCost;
    } else if (this.prices !== null) {
      cost = Math.max(0, this.estimateCost({ input, output }) || 0);
    }

    const entry = this._spent.byPurpose[purpose] ?? (this._spent.byPurpose[purpose] = { input: 0, output: 0, cost: 0, calls: 0 });
    entry.input += input;
    entry.output += output;
    entry.cost += cost;
    entry.calls += 1;
    this._spent.input += input;
    this._spent.output += output;
    this._spent.cost += cost;
    this._spent.calls += 1;
    this._savePersisted();
  }

  /**
   * Human-facing snapshot: reserved vs settled tokens, and the money view
   * ("缺少价格时显示 Token 和『费用未知』").
   * @returns {{day: string, reserved: {input: number, output: number, cost: number|null},
   *            spent: ReturnType<AuxBudget["spent"]>, moneyLimit: number|null, costKnown: boolean}}
   */
  snapshot() {
    const reserved = this.reservation();
    return {
      day: this._day,
      reserved,
      spent: this.spent(),
      moneyLimit: this.moneyLimit,
      costKnown: this.prices !== null,
    };
  }
}
