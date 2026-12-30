/**
 * Kernel tool registry (P1) — the single place where {@link KernelToolDef}
 * objects live.
 *
 * Contract: docs/KERNEL_P1_CONTRACT.md §C. Shapes come from ../contracts.js.
 * Registration validates the definition eagerly so a malformed tool fails at
 * wiring time (a programming error -> throw) instead of at call time.
 *
 * @typedef {import("../contracts.js").KernelToolDef} KernelToolDef
 * @typedef {import("../contracts.js").KernelToolSpec} KernelToolSpec
 */

/** Allowed tool name shape: 1-80 chars of letters, digits, `_ . : -`. */
const TOOL_NAME_PATTERN = /^[A-Za-z0-9_.:-]{1,80}$/;

/** @returns {Record<string, any>} A minimal JSON Schema object. */
function defaultParameters() {
  return { type: "object", properties: {} };
}

/** True for `{}`-like objects (arrays, null and class instances are rejected). */
function isPlainObject(value) {
  if (typeof value !== "object" || value === null || Array.isArray(value)) return false;
  const proto = Object.getPrototypeOf(value);
  return proto === Object.prototype || proto === null;
}

/**
 * Normalize an allow/deny filter argument into a Set of names.
 * @param {Iterable<string>|string|null|undefined} value
 * @returns {Set<string>|null} `null` when the filter was not given.
 */
function toNameSet(value) {
  if (value === null || value === undefined) return null;
  if (typeof value === "string") return new Set([value]);
  if (value instanceof Set) return value;
  if (Array.isArray(value)) return new Set(value.map(String));
  if (typeof value[Symbol.iterator] === "function") return new Set([...value].map(String));
  throw new Error("allow / deny 必须是名字数组或 Set");
}

export class ToolRegistry {
  /** @type {Map<string, KernelToolDef>} */
  #tools = new Map();

  /**
   * Register a tool definition. A duplicate name overwrites the previous
   * definition (returns the stored def).
   *
   * @param {KernelToolDef} def
   * @param {{ source?: string }} [opts]
   * @returns {KernelToolDef} the stored definition
   */
  register(def, { source } = {}) {
    if (!isPlainObject(def)) throw new Error("工具定义必须是对象");
    const { name, description, parameters, execute } = def;
    if (typeof name !== "string" || !TOOL_NAME_PATTERN.test(name)) {
      throw new Error(`工具名不合法：${String(name)}（只允许字母、数字与 _ . : - ，长度 1-80）`);
    }
    if (typeof description !== "string") throw new Error(`工具 ${name} 缺少 description`);
    const params = parameters === undefined ? defaultParameters() : parameters;
    if (!isPlainObject(params)) throw new Error(`工具 ${name} 的 parameters 必须是对象`);
    if (typeof execute !== "function") throw new Error(`工具 ${name} 缺少 execute 函数`);

    const stored = { ...def, name, description, parameters: params, execute };
    const resolvedSource = def.source ?? source;
    if (resolvedSource === undefined || resolvedSource === null) delete stored.source;
    else stored.source = resolvedSource;

    this.#tools.set(name, stored);
    return stored;
  }

  /**
   * Register several definitions in order.
   * @param {KernelToolDef[]} defs
   * @param {{ source?: string }} [opts]
   * @returns {KernelToolDef[]} the stored definitions
   */
  registerMany(defs, opts) {
    if (!Array.isArray(defs)) throw new Error("registerMany 需要工具定义数组");
    const out = [];
    for (const def of defs) out.push(this.register(def, opts));
    return out;
  }

  /**
   * @param {string} name
   * @returns {boolean} true when a tool was removed
   */
  unregister(name) {
    return this.#tools.delete(name);
  }

  /** Remove every registered tool. */
  clear() {
    this.#tools.clear();
  }

  /**
   * @param {string} name
   * @returns {KernelToolDef|undefined}
   */
  get(name) {
    return this.#tools.get(name);
  }

  /**
   * @param {string} name
   * @returns {boolean}
   */
  has(name) {
    return this.#tools.has(name);
  }

  /** @returns {string[]} Registered names in registration order. */
  names() {
    return [...this.#tools.keys()];
  }

  /**
   * Registered definitions in registration order.
   * `allow` (if given) keeps only those names; `deny` removes — deny wins.
   *
   * @param {{ allow?: Iterable<string>|string, deny?: Iterable<string>|string }} [filter]
   * @returns {KernelToolDef[]}
   */
  list({ allow, deny } = {}) {
    const allowSet = toNameSet(allow);
    const denySet = toNameSet(deny);
    const out = [];
    for (const [name, def] of this.#tools) {
      if (allowSet && !allowSet.has(name)) continue;
      if (denySet && denySet.has(name)) continue;
      out.push(def);
    }
    return out;
  }

  /**
   * Model-facing specs: only `name / description / parameters` (no `execute`,
   * no `source`). `parameters` is deep-copied so consumers cannot mutate
   * the registered schema.
   *
   * @param {{ allow?: Iterable<string>|string, deny?: Iterable<string>|string }} [filter]
   * @returns {KernelToolSpec[]}
   */
  specs({ allow, deny } = {}) {
    return this.list({ allow, deny }).map((def) => ({
      name: def.name,
      description: def.description,
      parameters: structuredClone(def.parameters),
    }));
  }
}
