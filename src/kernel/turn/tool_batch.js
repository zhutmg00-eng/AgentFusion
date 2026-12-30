import { KERNEL_DEFAULTS, STOP_REASONS, newId } from "../contracts.js";
import { stableStringify } from "../../engine/cache_optimizer.js";

/**
 * Validate the entire provider batch before committing it or starting tools.
 * Retrying a partially executed batch could repeat a write. Never forward
 * the parser's placeholder {} for malformed arguments.
 */
export function prepareToolBatch(message) {
  const calls = [];
  const ids = new Set();
  const content = [];
  for (const block of message.content) {
    if (block?.type !== "tool_call") {
      content.push(block);
      continue;
    }
    if (message.stopReason === STOP_REASONS.LENGTH) return { error: "工具调用被截断" };
    if (calls.length >= KERNEL_DEFAULTS.maxToolCallsPerStep) {
      return { error: `单步工具调用超过 ${KERNEL_DEFAULTS.maxToolCallsPerStep} 个` };
    }
    const id = String(block.id ?? "").trim() || newId("call");
    if (ids.has(id)) return { error: "工具调用 ID 重复" };
    ids.add(id);
    const name = typeof block.name === "string" ? block.name.trim() : "";
    if (!name) return { error: "缺少工具名" };
    const args = block.args === undefined ? {} : block.args;
    if (block.argumentsError || !args || typeof args !== "object" || Array.isArray(args)) {
      return { error: `第 ${calls.length + 1} 个工具 ${name.slice(0, 80)} 的参数必须是完整的 JSON 对象` };
    }
    const call = { ...block, id, name, args };
    calls.push(call);
    content.push(call);
  }
  if (!calls.length && message.stopReason === STOP_REASONS.TOOL_CALLS) {
    return { error: "模型没有返回完整的工具调用" };
  }
  return { content, calls };
}

// Only consecutive, entirely failed batches count. Ignore provider-generated
// IDs and JSON key order. A changed query, partial success or steering resets it.
export function createFailureTracker() {
  let previous;
  let count = 0;
  return (batch, results) => {
    const key = results.every((r) => r.isError)
      ? stableStringify(batch.map(({ name, args }) => [name, args]))
      : null;
    count = key && key === previous ? count + 1 : 1;
    previous = key;
    return count > KERNEL_DEFAULTS.maxToolRepairs;
  };
}
