/**
 * H-8 — per-tool output thresholds for the kernel output clamp.
 *
 * Acceptance (UPGRADE-CHECKLIST §三 H-8):
 *   - a bash tool result of 20k chars is NOT spooled,
 *   - a grep tool result of 6k chars IS spooled,
 *   - the `FUSION_SPOOL_THRESHOLD_CHARS` env override still applies and beats
 *     the per-tool table.
 */
import "./_helpers/env.mjs";
import { test } from "node:test";
import assert from "node:assert/strict";

import {
  DEFAULT_SPOOL_THRESHOLD_CHARS,
  SEARCH_SPOOL_THRESHOLD_CHARS,
  SHELL_SPOOL_THRESHOLD_CHARS,
  SPOOL_THRESHOLDS_BY_TOOL,
  applyOutputClamp,
  createOutputClamper,
  resolveThresholdChars,
  resolveUseLegacy,
  thresholdForTool,
} from "../src/kernel/guards/output_clamp.js";

const ENV_KEY = "FUSION_SPOOL_THRESHOLD_CHARS";

/** Remove the env override for the duration of one test, restore afterwards. */
function withoutEnvOverride(t) {
  const previous = process.env[ENV_KEY];
  delete process.env[ENV_KEY];
  t.after(() => {
    if (previous === undefined) delete process.env[ENV_KEY];
    else process.env[ENV_KEY] = previous;
  });
}

function textResult(text, extra = {}) {
  return { content: [{ type: "text", text }], ...extra };
}

/* ------------------------------------------------------------------ table */

test("H-8 分档表：shell 类用大阈值、检索类用小阈值，其它走默认 8192", (t) => {
  withoutEnvOverride(t);
  assert.equal(DEFAULT_SPOOL_THRESHOLD_CHARS, 8192, "默认阈值保持 8192 不变");
  assert.equal(SHELL_SPOOL_THRESHOLD_CHARS, 32768);
  assert.equal(SEARCH_SPOOL_THRESHOLD_CHARS, 4096);

  for (const name of ["bash", "powershell", "shell", "sh", "zsh", "cmd"]) {
    assert.equal(resolveThresholdChars(undefined, name), 32768, `${name} 应使用大阈值`);
  }
  for (const name of ["grep", "find", "glob", "search", "rg", "ls"]) {
    assert.equal(resolveThresholdChars(undefined, name), 4096, `${name} 应使用小阈值`);
  }
  for (const name of ["read", "write", "edit", "task", "unknown_tool"]) {
    assert.equal(resolveThresholdChars(undefined, name), 8192, `${name} 不在表内应走默认`);
  }
  // 表本身被冻结，运行期不可被改写
  assert.ok(Object.isFrozen(SPOOL_THRESHOLDS_BY_TOOL));
});

test("H-8 resolveThresholdChars：toolName 可选，不传时退回原 explicit → env → default 行为", (t) => {
  withoutEnvOverride(t);
  assert.equal(resolveThresholdChars(undefined), 8192);
  assert.equal(resolveThresholdChars(null), 8192);
  assert.equal(resolveThresholdChars(1234), 1234, "显式正数优先");
  assert.equal(resolveThresholdChars(0), 8192, "非正数视为未提供");
  assert.equal(resolveThresholdChars(-5), 8192);
  assert.equal(resolveThresholdChars("2048"), 2048, "字符串数字被接受（与原实现一致）");
  assert.equal(resolveThresholdChars("abc"), 8192);

  process.env[ENV_KEY] = "1500";
  assert.equal(resolveThresholdChars(undefined), 1500, "env 覆盖默认");
  assert.equal(resolveThresholdChars(777), 777, "显式值优先于 env");
  delete process.env[ENV_KEY];
});

test("H-8 大小写与 MCP 风格名字：Bash / mcp__server__grep 也能命中分档表", (t) => {
  withoutEnvOverride(t);
  assert.equal(resolveThresholdChars(undefined, "Bash"), 32768);
  assert.equal(resolveThresholdChars(undefined, " PowerShell "), 32768, "首尾空白被忽略");
  assert.equal(resolveThresholdChars(undefined, "mcp__fs__grep"), 4096, "MCP 前缀按最后一段匹配");
  assert.equal(resolveThresholdChars(undefined, "srv:find"), 4096);
  assert.equal(resolveThresholdChars(undefined, "mcp__fs__read"), 8192, "未登记的最后一段走默认");
  assert.equal(resolveThresholdChars(undefined, ""), 8192, "空名字走默认");
  assert.equal(resolveThresholdChars(undefined, 42), 8192, "非字符串走默认");
  assert.equal(thresholdForTool("grep"), 4096);
  assert.equal(thresholdForTool("read"), null, "未登记工具返回 null");
  assert.equal(thresholdForTool(undefined), null);
});

test("H-8 env 覆盖优先级高于分档表：FUSION_SPOOL_THRESHOLD_CHARS 对 bash/grep 都生效", (t) => {
  const previous = process.env[ENV_KEY];
  t.after(() => {
    if (previous === undefined) delete process.env[ENV_KEY];
    else process.env[ENV_KEY] = previous;
  });

  // 1) env 比表更大：grep 6k 不再 spool
  process.env[ENV_KEY] = "12000";
  assert.equal(resolveThresholdChars(undefined, "grep"), 12000);
  assert.equal(resolveThresholdChars(undefined, "bash"), 12000);
  let clamper = createOutputClamper({ runner: null });
  let out = clamper.clampResult({ toolName: "grep", callId: "c1", result: textResult("g".repeat(6000)) });
  assert.equal(out.details, undefined, "env=12000 时 grep 6k 不应 spool");

  // 2) env 比表更小：bash 20k 被 spool
  process.env[ENV_KEY] = "1024";
  out = clamper.clampResult({ toolName: "bash", callId: "c2", result: textResult("b".repeat(20000)) });
  assert.equal(out.details?.is_spooled, true, "env=1024 时 bash 20k 应 spool");
  assert.equal(resolveThresholdChars(undefined, "bash"), 1024);

  // 3) 非法 env（非数字 / 非正数）被忽略，退回分档表
  for (const bad of ["abc", "0", "-3", "   "]) {
    process.env[ENV_KEY] = bad;
    assert.equal(resolveThresholdChars(undefined, "bash"), 32768, `env=${JSON.stringify(bad)} 应被忽略`);
  }

  // 4) 显式 thresholdChars 仍是最优先
  process.env[ENV_KEY] = "1024";
  assert.equal(resolveThresholdChars(40000, "bash"), 40000);
});

/* -------------------------------------------------------------- clamper */

test("H-8 验收：bash 20k 输出不截（不 spool），grep 6k 输出即 spool", (t) => {
  withoutEnvOverride(t);
  const { clampResult } = createOutputClamper({ runner: null });

  const bashText = "export const value = 1;\n".repeat(600); // ≈ 15k… make sure it is > 8192
  assert.ok(bashText.length > 8192, "前置：bash 文本应超过旧默认阈值，否则用例无意义");
  const bashResult = textResult(bashText, { details: { exitCode: 0 } });
  const bashOut = clampResult({ toolName: "bash", callId: "c-bash", result: bashResult });
  assert.equal(bashOut, bashResult, "bash 输出未超 32768，应原样返回同一对象（不 spool）");
  assert.equal(bashOut.content[0].text, bashText);
  assert.deepEqual(bashOut.details, { exitCode: 0 });

  const grepText = "src/a.js:12:match\n".repeat(400); // ≈ 7.2k：低于旧默认 8192，高于检索阈值 4096
  assert.ok(grepText.length > 4096 && grepText.length < 8192, "前置：grep 文本应落在 (4096, 8192)");
  const grepResult = textResult(grepText);
  const grepOut = clampResult({ toolName: "grep", callId: "c-grep", result: grepResult });
  assert.notEqual(grepOut, grepResult, "grep 输出超过 4096 应被替换");
  assert.match(grepOut.content[0].text, /<persisted-output[^>]*tool="grep"/);
  assert.ok(grepOut.content[0].text.length < grepText.length, "spool 存根应显著短于原文");
  assert.deepEqual(grepOut.details, { is_clamped: true, is_spooled: true });
  assert.equal(grepResult.content[0].text, grepText, "原结果不被就地修改");
});

test("H-8 验收（20k 精确）：bash 20000 字符不 spool；同样 20000 字符对 read（默认 8192）会 spool", (t) => {
  withoutEnvOverride(t);
  const { clampResult } = createOutputClamper({ runner: null });
  const text = "x".repeat(20000);

  const bashOut = clampResult({ toolName: "bash", callId: "c1", result: textResult(text) });
  assert.equal(bashOut.details, undefined, "bash 20k 不应 spool");
  assert.equal(bashOut.content[0].text.length, 20000);

  const readOut = clampResult({ toolName: "read", callId: "c2", result: textResult(text) });
  assert.equal(readOut.details?.is_spooled, true, "read 20k 超过默认 8192 应 spool");

  const grepOut = clampResult({ toolName: "grep", callId: "c3", result: textResult(text) });
  assert.equal(grepOut.details?.is_spooled, true, "grep 20k 超过 4096 应 spool");
});

test("H-8 createOutputClamper：thresholdChars 字段仍为数字（兜底阈值），useLegacy 不受影响", (t) => {
  withoutEnvOverride(t);
  const clamper = createOutputClamper({ runner: null });
  assert.equal(clamper.thresholdChars, 8192, "未传 thresholdChars 时暴露默认阈值");
  assert.equal(clamper.useLegacy, false);
  assert.equal(typeof clamper.clampResult, "function");

  const explicit = createOutputClamper({ thresholdChars: 600, useLegacy: true });
  assert.equal(explicit.thresholdChars, 600);
  assert.equal(explicit.useLegacy, true);
  // 显式 600 对所有工具生效（包括 bash），并走 legacy 格式
  const out = explicit.clampResult({ toolName: "bash", callId: "c1", result: textResult("y".repeat(700)) });
  assert.match(out.content[0].text, /已截断/);
  assert.equal(out.details.is_spooled, false);
  assert.equal(resolveUseLegacy(undefined), false);
});

test("H-8 applyOutputClamp：不传 threshold 时按 toolName 解析；传了则按传入值", (t) => {
  withoutEnvOverride(t);
  const text = "z".repeat(6000);
  // 不传 threshold → 查表
  const viaTableGrep = applyOutputClamp(textResult(text), { toolName: "grep", legacy: false });
  assert.equal(viaTableGrep.details?.is_spooled, true, "grep 6000 > 4096 → spool");
  const viaTableBash = applyOutputClamp(textResult(text), { toolName: "bash", legacy: false });
  assert.equal(viaTableBash.details, undefined, "bash 6000 < 32768 → 不 spool");
  const viaTableNone = applyOutputClamp(textResult(text), { legacy: false });
  assert.equal(viaTableNone.details, undefined, "无 toolName → 默认 8192 → 不 spool");
  // 传 threshold → 完全按传入值
  const forced = applyOutputClamp(textResult(text), { toolName: "bash", threshold: 1000, legacy: false });
  assert.equal(forced.details?.is_spooled, true);
});

test("H-8 原有行为保持：错误结果不截、task_file_read 分页跳过、短文本原样", (t) => {
  withoutEnvOverride(t);
  const { clampResult } = createOutputClamper({ runner: null });
  const text = "q".repeat(20000);

  const errored = textResult(text, { isError: true });
  assert.equal(clampResult({ toolName: "grep", result: errored }), errored, "错误结果永不截断");

  const paged = textResult(text, { details: { paged: true } });
  assert.equal(clampResult({ toolName: "task_file_read", result: paged }), paged, "分页读取不再截断");

  const short = textResult("short");
  assert.equal(clampResult({ toolName: "grep", result: short }), short);
  assert.equal(clampResult({ toolName: "", result: short }), short);
  assert.equal(clampResult({ toolName: "nope", result: undefined }), undefined, "空结果安全返回");
});
