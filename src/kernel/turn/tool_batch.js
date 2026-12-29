import { KERNEL_DEFAULTS, STOP_REASONS, newId } from "../contracts.js";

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
      return { error: "工具参数必须是完整的 JSON 对象" };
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
