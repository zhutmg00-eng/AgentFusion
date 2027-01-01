/** 会话文件引用同样受 MAX_REF_FILE_BYTES 限制：超限 413，不整读。 */
import "./_helpers/env.mjs";
import assert from "node:assert/strict";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import { test } from "node:test";
import { MAX_REF_FILE_BYTES, resolveSingleReference } from "../src/harness/references.js";

function fakeSession(dir, files) {
  const recs = files.map((name, i) => ({ file_id: `f${i}`, path: name }));
  return {
    fileSpace: {
      get: (id) => recs.find((r) => r.file_id === id) || null,
      list: () => recs,
      absPath: (rel) => ({ abs: path.join(dir, rel) }),
    },
  };
}

test("session_file 引用：超过上限返回 413 REF_TOO_LARGE，上限内正常", (t) => {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), "af-ref-"));
  t.after(() => fs.rmSync(dir, { recursive: true, force: true }));
  fs.writeFileSync(path.join(dir, "big.txt"), "a".repeat(MAX_REF_FILE_BYTES + 1));
  fs.writeFileSync(path.join(dir, "ok.txt"), "第一行\n第二行\n");
  const session = fakeSession(dir, ["big.txt", "ok.txt"]);

  assert.throws(
    () => resolveSingleReference({ kind: "session_file", file_id: "f0" }, { session }),
    (err) => err.status === 413 && err.code === "REF_TOO_LARGE",
  );
  const ok = resolveSingleReference({ kind: "session_file", file_id: "f1" }, { session });
  assert.equal(ok.record.kind, "session_file");
  assert.equal(ok.record.total_lines >= 2, true);
});
