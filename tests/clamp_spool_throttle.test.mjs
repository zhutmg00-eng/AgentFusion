/**
 * Isolation fix regression tests for the tool-output spool path
 * (`src/engine/clamp.js`): the spill write must stay synchronously readable
 * (callers embed the path in the returned stub and may read it immediately),
 * while the per-spill prune sweep is throttled (once / 60s or once / 20 spills).
 */
import "./_helpers/env.mjs";
import { test } from "node:test";
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";

import { testPath } from "./_helpers/env.mjs";
import { spoolToolOutput } from "../src/engine/clamp.js";

function spillFiles(dir) {
  try {
    return fs.readdirSync(dir).filter((name) => name.endsWith(".log"));
  } catch {
    return [];
  }
}

test("spill 写盘保持同步语义：返回 path 时文件已完整落盘可立即读取", () => {
  const spillDir = testPath("clamp-throttle", "sync-read");
  fs.mkdirSync(spillDir, { recursive: true });
  const raw = `头部标记\n${"x".repeat(4096)}\n尾部标记`;
  const spooled = spoolToolOutput(raw, {
    thresholdChars: 1024,
    toolName: "bash",
    toolCallId: "sync_read",
    spillDir,
  });
  assert.equal(spooled.clamped, true);
  assert.ok(spooled.spillPath, "spillPath 必须生成");
  // The path is handed out synchronously — it must be fully readable right now.
  assert.equal(fs.readFileSync(spooled.spillPath, "utf8"), raw, "spill 文件必须立即可读且字节完整");
});

test("pruneSpillFiles 节流：首 spill 清扫一次，<20 次 / <60s 内不再全目录扫描", () => {
  const spillDir = testPath("clamp-throttle", "throttle");
  fs.mkdirSync(spillDir, { recursive: true });

  // Seed 80 stale files so the count cap (maxFiles=50) has something to prune.
  for (let i = 0; i < 80; i += 1) {
    fs.writeFileSync(path.join(spillDir, `stale_${String(i).padStart(3, "0")}.log`), `old-${i}`);
  }
  assert.equal(spillFiles(spillDir).length, 80);

  // Spill #1 — first spill in this dir this process: prune runs once.
  spoolToolOutput("payload-1".repeat(500), { thresholdChars: 1024, toolName: "bash", toolCallId: "c1", spillDir });
  let files = spillFiles(spillDir);
  assert.ok(files.length <= 50, `首 spill 后应裁剪到 ≤50 个文件，实际 ${files.length}`);

  // Re-seed past the cap; spills #2..#5 fall inside the throttle window
  // (<60s since the last sweep, <20 spills since then) → NO prune.
  for (let i = 0; i < 30; i += 1) {
    fs.writeFileSync(path.join(spillDir, `stale2_${String(i).padStart(3, "0")}.log`), `old2-${i}`);
  }
  for (let n = 2; n <= 5; n += 1) {
    spoolToolOutput(`payload-${n}-`.repeat(400), { thresholdChars: 1024, toolName: "bash", toolCallId: `c${n}`, spillDir });
  }
  files = spillFiles(spillDir);
  assert.ok(
    files.length > 50,
    `节流窗口内不应再触发 prune（文件数应保持 >50），实际 ${files.length}`,
  );

  // Spill on until the 20-spill counter trips the throttle → prune runs again.
  for (let n = 6; n <= 21; n += 1) {
    spoolToolOutput(`payload-${n}-`.repeat(400), { thresholdChars: 1024, toolName: "bash", toolCallId: `c${n}`, spillDir });
  }
  files = spillFiles(spillDir);
  assert.ok(files.length <= 50, `累计 20 次 spill 后应再次 prune 到 ≤50，实际 ${files.length}`);
});

test("prune 节流不改变显式 pruneSpillFiles 的立即执行语义", async () => {
  const { pruneSpillFiles } = await import("../src/engine/clamp.js");
  const spillDir = testPath("clamp-throttle", "explicit");
  fs.mkdirSync(spillDir, { recursive: true });
  for (let i = 0; i < 80; i += 1) {
    fs.writeFileSync(path.join(spillDir, `stale_${String(i).padStart(3, "0")}.log`), `old-${i}`);
  }
  const pruned = pruneSpillFiles({ maxFiles: 50, spillDir });
  assert.equal(pruned, 30, "显式调用应立即清扫");
  assert.equal(spillFiles(spillDir).length, 50);
});
