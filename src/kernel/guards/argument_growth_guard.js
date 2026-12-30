/**
 * Kernel P2-B (H-13) — argument-growth guard.
 *
 * Catches the "same unit, ever larger payload" loop: a model that keeps
 * re-sending one argument value (a file body, a command, a patch) in every
 * call of a turn. Each distinct argument *unit* (the stable JSON of one
 * top-level argument value) is metered per tool; once the cumulative size of
 * one unit reaches `thresholdChars` (default 16 KiB, matching Alma's
 * "argument unit repeated ≥ 16 KB → cut") the next call carrying that unit is
 * rejected with a recovery hint instead of being forwarded.
 *
 * Counting rule (per tool):
 *   - a unit is only metered when it is at least `minUnitChars` long, so
 *     cheap flags and short paths never accumulate;
 *   - the first occurrence is charged at full size; every later occurrence
 *     of the *same* unit is charged again (the model is repeating itself);
 *   - the charge is keyed on the stable JSON of the value, so a changed
 *     argument (real progress) starts a fresh meter.
 *
 * Pure bookkeeping, no I/O. The guard is deliberately cheap: one hash per
 * large argument per call.
 *
 * @typedef {{ blocked: boolean, reason?: string, count?: number, guard?: string }} ArgumentGrowthVerdict
 */

const DEFAULT_THRESHOLD_CHARS = 16 * 1024;
const DEFAULT_MIN_UNIT_CHARS = 256;

/** @param {any} value */
function isPlainObject(value) {
  return Boolean(value) && typeof value === "object" && !Array.isArray(value);
}

/**
 * Deterministic JSON: object keys sorted recursively; cycles / bigint /
 * functions degrade to a safe placeholder instead of throwing.
 * @param {any} value
 * @param {Set<any>} [seen]
 * @returns {string}
 */
function stableJson(value, seen = new Set()) {
  if (value === null || value === undefined) return "null";
  switch (typeof value) {
    case "string":
      return JSON.stringify(value);
    case "number":
    case "boolean":
      return JSON.stringify(value);
    case "bigint":
      return `"${String(value)}"`;
    case "function":
    case "symbol":
      return "null";
    default:
      break;
  }
  if (typeof value.toJSON === "function") {
    try {
      return stableJson(value.toJSON(), seen);
    } catch {
      /* fall through to structural serialisation */
    }
  }
  if (seen.has(value)) return '"[Circular]"';
  seen.add(value);
  try {
    if (Array.isArray(value)) return `[${value.map((item) => stableJson(item, seen)).join(",")}]`;
    if (isPlainObject(value)) {
      const keys = Object.keys(value).sort();
      return `{${keys.map((key) => `${JSON.stringify(key)}:${stableJson(value[key], seen)}`).join(",")}}`;
    }
    return JSON.stringify(String(value));
  } finally {
    seen.delete(value);
  }
}

/** 32-bit FNV-1a, hex. @param {string} text */
function fnv1a(text) {
  let hash = 0x811c9dc5;
  for (let i = 0; i < text.length; i += 1) {
    hash ^= text.charCodeAt(i);
    hash = Math.imul(hash, 0x01000193) >>> 0;
  }
  return hash.toString(16).padStart(8, "0");
}

/**
 * Split `args` into meterable units: one per top-level argument whose stable
 * JSON is at least `minUnitChars` long.
 * @param {Record<string, any>} args
 * @param {number} minUnitChars
 * @returns {Array<{ key: string, chars: number }>}
 */
export function argumentUnits(args, minUnitChars = DEFAULT_MIN_UNIT_CHARS) {
  if (!isPlainObject(args)) return [];
  const units = [];
  for (const key of Object.keys(args)) {
    const text = stableJson(args[key]);
    if (text.length < minUnitChars) continue;
    units.push({ key: `${key}#${fnv1a(text)}`, chars: text.length });
  }
  return units;
}

/**
 * Build the guard.
 *
 * @param {{ thresholdChars?: number, minUnitChars?: number, maxUnits?: number }} [options]
 *   thresholdChars  cumulative chars of one unit before it is cut (default 16 KiB)
 *   minUnitChars    units shorter than this are never metered (default 256)
 *   maxUnits        meter entries kept per tool (LRU-ish, default 512)
 * @returns {{ name: string, thresholdChars: number, check(toolName: string, args: Record<string, any>) => ArgumentGrowthVerdict, reset(): void, size(): number }}
 */
export function createArgumentGrowthGuard({ thresholdChars = DEFAULT_THRESHOLD_CHARS, minUnitChars = DEFAULT_MIN_UNIT_CHARS, maxUnits = 512 } = {}) {
  const threshold = Number.isFinite(thresholdChars) && thresholdChars > 0 ? Math.floor(thresholdChars) : DEFAULT_THRESHOLD_CHARS;
  const minimum = Number.isFinite(minUnitChars) && minUnitChars >= 0 ? Math.floor(minUnitChars) : DEFAULT_MIN_UNIT_CHARS;
  const capacity = Number.isFinite(maxUnits) && maxUnits > 0 ? Math.floor(maxUnits) : 512;
  /** @type {Map<string, { chars: number, count: number }>} key = `${tool}\u0000${unitKey}` */
  const meters = new Map();

  const meterKey = (tool, unit) => `${tool}\u0000${unit.key}`;

  /**
   * @param {string} toolName
   * @param {Record<string, any>} args
   * @returns {ArgumentGrowthVerdict}
   */
  function check(toolName, args) {
    const tool = String(toolName ?? "");
    const units = argumentUnits(args, minimum);
    if (!units.length) return { blocked: false };

    // Decide before charging so the rejected call itself is not counted.
    for (const unit of units) {
      const meter = meters.get(meterKey(tool, unit));
      if (meter && meter.chars + unit.chars >= threshold) {
        return {
          blocked: true,
          guard: "argument_growth",
          count: meter.count + 1,
          reason:
            `<tool_recovery_hint>检测到参数膨胀：工具 ${tool} 的参数 "${unit.key.slice(0, unit.key.lastIndexOf("#"))}" ` +
            `同一内容已累计重复 ${meter.count} 次（约 ${Math.round((meter.chars + unit.chars) / 1024)} KB，上限 ${Math.round(threshold / 1024)} KB）。` +
            "请改为引用（路径 / 行号 / 文件名）或只传差异，不要每次重发整段内容。</tool_recovery_hint>",
        };
      }
    }

    for (const unit of units) {
      const key = meterKey(tool, unit);
      const meter = meters.get(key) || { chars: 0, count: 0 };
      meter.chars += unit.chars;
      meter.count += 1;
      meters.delete(key);
      meters.set(key, meter);
    }
    while (meters.size > capacity) meters.delete(meters.keys().next().value);
    return { blocked: false };
  }

  return {
    name: "argument_growth",
    thresholdChars: threshold,
    check,
    reset() {
      meters.clear();
    },
    size() {
      return meters.size;
    },
  };
}

export default createArgumentGrowthGuard;
