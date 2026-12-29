/**
 * AgentFusion Kernel — P2 context: system prompt assembly
 * (contract docs/KERNEL_P2_P3_CONTRACT.md §P2-A.2).
 *
 * The prompt is assembled in a *stable* order on purpose: a byte-identical
 * prefix is what makes provider prefix-caching work, so parts keep insertion
 * order and sections keep the order in which they were first added.
 */

/** Keep only usable strings: anything blank (after trim) or non-string is dropped. */
function usableParts(parts) {
  if (typeof parts === "string") return [parts];
  if (!Array.isArray(parts)) return [];
  const out = [];
  for (const part of parts) {
    if (typeof part !== "string") continue;
    if (!part.trim()) continue;
    out.push(part);
  }
  return out;
}

/**
 * Join prompt parts with a blank line. `null` / `undefined` / blank strings are
 * dropped; the result is trimmed.
 * @param {Array<string|null|undefined>} parts
 * @returns {string}
 */
export function buildSystemPrompt(parts) {
  return usableParts(parts).join("\n\n").trim();
}

/**
 * Incremental system prompt builder: an ordered list of parts plus named
 * sections (re-set a section to replace it in place, add it to drop it).
 *
 * `render()` is pure: it always recomputes from the current state, so calling
 * it repeatedly with no changes yields the same string.
 */
export class PromptBuilder {
  /** @param {Array<string|null|undefined>} [parts] */
  constructor(parts = []) {
    /** @type {string[]} */
    this._parts = [];
    /** @type {Map<string, string>} insertion-ordered */
    this._sections = new Map();
    this.setParts(parts);
  }

  /**
   * Replace the free-form parts (sections are left untouched).
   * @param {Array<string|null|undefined>|string} parts
   * @returns {this}
   */
  setParts(parts) {
    this._parts = usableParts(parts);
    return this;
  }

  /** The current parts (copy). @returns {string[]} */
  get parts() {
    return [...this._parts];
  }

  /** The current section names, in first-added order. @returns {string[]} */
  get sectionNames() {
    return [...this._sections.keys()];
  }

  /**
   * Append one part. Blank / non-string values are ignored.
   * @param {string|null|undefined} part
   * @returns {this}
   */
  add(part) {
    if (typeof part === "string" && part.trim()) this._parts.push(part);
    return this;
  }

  /**
   * Set (or replace in place) a named section. An empty / nullish `text`
   * behaves like {@link PromptBuilder#removeSection}.
   * @param {string} name
   * @param {string|null|undefined} text
   * @returns {this}
   */
  setSection(name, text) {
    const key = String(name ?? "");
    if (!key) return this;
    if (typeof text !== "string" || !text.trim()) return this.removeSection(key);
    // Map keeps the position of an existing key, so a replacement stays put.
    this._sections.set(key, text);
    return this;
  }

  /**
   * Drop a named section (no-op when absent).
   * @param {string} name
   * @returns {this}
   */
  removeSection(name) {
    this._sections.delete(String(name ?? ""));
    return this;
  }

  /** True when a section with this name exists. @param {string} name */
  hasSection(name) {
    return this._sections.has(String(name ?? ""));
  }

  /**
   * Assemble the prompt: parts first, then sections in first-added order.
   * @returns {string}
   */
  render() {
    return buildSystemPrompt([...this._parts, ...this._sections.values()]);
  }

  /** Deep enough copy: mutating the clone never touches the original. */
  clone() {
    const copy = new PromptBuilder([]);
    copy._parts = [...this._parts];
    copy._sections = new Map(this._sections);
    return copy;
  }
}

export default PromptBuilder;
