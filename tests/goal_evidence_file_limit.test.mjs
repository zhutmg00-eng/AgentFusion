/** Goal 来源证据文件设大小上限：超限记为无法校验，不整读、不算有效证据。 */
import "./_helpers/env.mjs";
import assert from "node:assert/strict";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import { test } from "node:test";
import { MAX_GOAL_EVIDENCE_FILE_BYTES, evaluateEvidenceItem, normalizeEvidence } from "../src/harness/goal_criteria.js";

test("source 证据：超限文件无法校验，上限内文件照常校验摘要", (t) => {
  const root = fs.mkdtempSync(path.join(os.tmpdir(), "af-goal-"));
  t.after(() => fs.rmSync(root, { recursive: true, force: true }));
  const big = path.join(root, "big.log");
  fs.writeFileSync(big, "");
  fs.truncateSync(big, MAX_GOAL_EVIDENCE_FILE_BYTES + 1); // 稀疏文件，不占磁盘
  fs.writeFileSync(path.join(root, "ok.md"), "结论\n");

  const ev = normalizeEvidence({ kind: "source", path: "big.log" }, { projectRoot: root });
  assert.equal(ev.content_hash, null);
  assert.match(ev.unverifiable_reason, /无法校验/);
  const e1 = evaluateEvidenceItem(ev, { projectRoot: root });
  assert.equal(e1.valid_for_pass, false);
  assert.equal(e1.unverifiable, true);

  // 记录时在上限内、之后长大到超限：同样记为无法校验，而不是整读比对。
  fs.writeFileSync(big, "small");
  // 超限时未取得摘要，后来缩小文件不能使原证据自动通过。
  for (const opts of [{ projectRoot: root }, {}]) {
    const old = evaluateEvidenceItem(ev, opts);
    assert.equal(old.valid_for_pass, false);
    assert.equal(old.unverifiable, true);
  }
  const ev2 = normalizeEvidence({ kind: "source", path: "big.log" }, { projectRoot: root });
  assert.match(ev2.content_hash, /^[0-9a-f]{64}$/);
  assert.equal(evaluateEvidenceItem(ev2, { projectRoot: root }).valid_for_pass, true);
  fs.truncateSync(big, MAX_GOAL_EVIDENCE_FILE_BYTES + 1);
  const e2 = evaluateEvidenceItem(ev2, { projectRoot: root });
  assert.equal(e2.valid_for_pass, false);
  assert.equal(e2.unverifiable, true);
  assert.match(e2.stale_reason, /无法校验/);

  const ok = normalizeEvidence({ kind: "source", path: "ok.md" }, { projectRoot: root });
  const e3 = evaluateEvidenceItem(ok, { projectRoot: root });
  assert.equal(e3.valid_for_pass, true);
  assert.equal(e3.unverifiable, undefined);
  fs.writeFileSync(path.join(root, "ok.md"), "改过\n");
  assert.equal(evaluateEvidenceItem(ok, { projectRoot: root }).valid_for_pass, false);
});
