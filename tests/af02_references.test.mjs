import "./_helpers/env.mjs";
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import { test } from "node:test";
import { DATA_ROOT } from "../src/config.js";
import { startServer } from "../src/api/server.js";
import { ArtifactManager } from "../src/artifacts/index.js";
import { isExcludedCredentialPath, parseReferenceSpec } from "../src/harness/references.js";

function apiClient(server) {
  return async (urlPath, method = "GET", body) => {
    const response = await fetch(server.url + urlPath, {
      method,
      ...(body !== undefined ? { headers: { "Content-Type": "application/json" }, body: JSON.stringify(body) } : {}),
    });
    let json = null;
    try { json = await response.json(); } catch { /* non-JSON */ }
    return { status: response.status, json };
  };
}

test("AF02 unit: parses @path#20-45 / @artifact@v2 syntax and identifies excluded credential paths", () => {
  assert.deepEqual(parseReferenceSpec("@native/internal/views/newtask.go#20-45"), {
    kind: "project_file",
    path: "native/internal/views/newtask.go",
    start_line: 20,
    end_line: 45,
  });
  assert.deepEqual(parseReferenceSpec("@src/app.js#12"), {
    kind: "project_file",
    path: "src/app.js",
    start_line: 12,
    end_line: 12,
  });
  assert.deepEqual(parseReferenceSpec("@artifact:art_demo123@v2#3-8"), {
    kind: "artifact",
    artifact_id: "art_demo123",
    version: 2,
    start_line: 3,
    end_line: 8,
  });

  for (const secretPath of [
    ".env",
    ".env.local",
    "config/.env.production",
    "certs/private.pem",
    "certs/server.key",
    ".ssh/id_rsa",
    ".aws/credentials",
    "credentials.json",
    "app.secrets.yaml",
    ".npmrc",
  ]) {
    assert.equal(isExcludedCredentialPath(secretPath), true, `expected ${secretPath} to be excluded`);
  }
  assert.equal(isExcludedCredentialPath("src/newtask.go"), false);
  assert.equal(isExcludedCredentialPath("docs/README.md"), false);
});

test("AF02 e2e: disambiguates same-name files, attaches only 26 lines, pins artifact v2 after v3, rejects escaping symlinks & credentials, and requires reconfirm on file change", async (t) => {
  const projRoot = path.join(DATA_ROOT, "workspaces", "af02-demo-proj");
  const outsideDir = path.join(DATA_ROOT, "workspaces", "af02-outside-secret");
  fs.mkdirSync(path.join(projRoot, "alpha"), { recursive: true });
  fs.mkdirSync(path.join(projRoot, "beta"), { recursive: true });
  fs.mkdirSync(outsideDir, { recursive: true });

  // Same-name files in two directories: 60 uniquely tagged lines each
  const linesA = Array.from({ length: 60 }, (_, i) => `ALPHA_LINE_${String(i + 1).padStart(2, "0")}_CONTENT`).join("\n") + "\n";
  const linesB = Array.from({ length: 60 }, (_, i) => `BETA_LINE_${String(i + 1).padStart(2, "0")}_CONTENT`).join("\n") + "\n";
  fs.writeFileSync(path.join(projRoot, "alpha", "newtask.go"), linesA, "utf8");
  fs.writeFileSync(path.join(projRoot, "beta", "newtask.go"), linesB, "utf8");

  // Credential files that must be excluded from search AND rejected on resolve/send
  fs.writeFileSync(path.join(projRoot, ".env"), "API_KEY=super-secret\n", "utf8");
  fs.writeFileSync(path.join(projRoot, "private.key"), "-----BEGIN PRIVATE KEY-----\n", "utf8");

  // Binary file (v1 text-only guard)
  fs.writeFileSync(path.join(projRoot, "raw.dat"), Buffer.from([0x00, 0x01, 0x02, 0x03, 0x00, 0xff]));

  // Outside file + escaping symlink inside project
  const outsideSecret = path.join(outsideDir, "outside.txt");
  fs.writeFileSync(outsideSecret, "OUTSIDE_PROJECT_DATA\n", "utf8");
  const escapeLink = path.join(projRoot, "escape-link.txt");
  let symlinkCreated = false;
  try {
    fs.symlinkSync(outsideSecret, escapeLink, "file");
    symlinkCreated = true;
  } catch {
    // On some locked-down Windows configs without Developer Mode, file symlinks may need junction dir
    try {
      fs.symlinkSync(outsideDir, path.join(projRoot, "escape-dir"), "junction");
      symlinkCreated = true;
    } catch { /* fallback tested with .. traversal */ }
  }

  const server = await startServer({ host: "127.0.0.1", port: 0, skipGateway: true });
  t.after(() => server.close());
  const http = apiClient(server);

  // Capture exact instructions received by runner
  const capturedPrompts = [];
  const origCreate = server.app.harness.create.bind(server.app.harness);
  server.app.harness.create = (input) => {
    const session = origCreate(input);
    session.ensureRunner = () => ({
      engine: session.engine,
      run: async ({ prompt }) => {
        capturedPrompts.push(String(prompt ?? ""));
        return {
          text: "已按引用材料处理。",
          segments: ["已按引用材料处理。"],
          usage: { input: 20, output: 10, cacheRead: 0, cacheWrite: 0 },
          ms: 5,
          model: "mock-model",
          toolsUsed: [],
          toolCalls: [],
        };
      },
      dispose() {},
    });
    return session;
  };

  // Register project
  const projRes = await http("/api/projects", "POST", { root_path: projRoot, activate: true });
  assert.equal(projRes.status, 201);
  const projectId = projRes.json.project.id;

  // 1) Search disambiguates two same-name files by directory and excludes .env / private.key / escaping symlinks
  const searchAll = await http(`/api/references/search?project_id=${encodeURIComponent(projectId)}&q=newtask.go`);
  assert.equal(searchAll.status, 200);
  const matches = searchAll.json.items.filter((i) => i.name === "newtask.go");
  assert.equal(matches.length, 2);
  assert.deepEqual(matches.map((m) => m.path).sort(), ["alpha/newtask.go", "beta/newtask.go"]);
  assert.ok(matches.every((m) => m.duplicate_name === true && (m.dir === "alpha" || m.dir === "beta")));

  const searchSecret = await http(`/api/references/search?project_id=${encodeURIComponent(projectId)}&q=env`);
  assert.equal(searchSecret.json.items.some((i) => i.name === ".env"), false);
  const searchKey = await http(`/api/references/search?project_id=${encodeURIComponent(projectId)}&q=private`);
  assert.equal(searchKey.json.items.some((i) => i.name === "private.key"), false);
  const searchEscape = await http(`/api/references/search?project_id=${encodeURIComponent(projectId)}&q=escape`);
  assert.equal(searchEscape.json.items.some((i) => i.path.includes("escape")), false);

  // 2) Reject credential files, binary files, traversal, and escaping symlinks on resolve
  const envReject = await http("/api/references/resolve", "POST", {
    project_id: projectId,
    references: [{ kind: "project_file", path: ".env" }],
  });
  assert.equal(envReject.status, 403);
  assert.equal(envReject.json.code, "REF_CREDENTIAL_EXCLUDED");

  const travReject = await http("/api/references/resolve", "POST", {
    project_id: projectId,
    references: [{ kind: "project_file", path: "../af02-outside-secret/outside.txt" }],
  });
  assert.equal(travReject.status, 403);
  assert.equal(travReject.json.code, "REF_PATH_ESCAPE");

  if (symlinkCreated) {
    const linkPath = fs.existsSync(escapeLink) ? "escape-link.txt" : "escape-dir/outside.txt";
    const linkReject = await http("/api/references/resolve", "POST", {
      project_id: projectId,
      references: [{ kind: "project_file", path: linkPath }],
    });
    assert.equal(linkReject.status, 403);
    assert.equal(linkReject.json.code, "REF_PATH_ESCAPE");
  }

  const binReject = await http("/api/references/resolve", "POST", {
    project_id: projectId,
    references: [{ kind: "project_file", path: "raw.dat" }],
  });
  assert.equal(binReject.status, 400);
  assert.equal(binReject.json.code, "REF_BINARY_UNSUPPORTED");

  // 3) Resolve 26 lines (#20-45) from alpha/newtask.go and verify ONLY those 26 lines enter model prompt
  const resolvedRange = await http("/api/references/resolve", "POST", {
    project_id: projectId,
    references: ["@alpha/newtask.go#20-45"],
  });
  assert.equal(resolvedRange.status, 200);
  const ref26 = resolvedRange.json.references[0];
  assert.equal(ref26.path, "alpha/newtask.go");
  assert.equal(ref26.start_line, 20);
  assert.equal(ref26.end_line, 45);
  assert.equal(ref26.line_count, 26);
  assert.ok(ref26.content_hash);

  const created = await http("/api/sessions", "POST", {
    project_id: projectId,
    prompt: "检查这段逻辑",
    references: [{
      kind: "project_file",
      path: "alpha/newtask.go",
      start_line: 20,
      end_line: 45,
      expected_content_hash: ref26.content_hash,
    }],
  });
  assert.equal(created.status, 201);
  const sid = created.json.session_id;
  await server.app.harness.get(sid).waitForIdle();

  assert.equal(capturedPrompts.length, 1);
  const sentPrompt = capturedPrompts[0];
  assert.ok(sentPrompt.includes("ALPHA_LINE_20_CONTENT"), "line 20 must be included");
  assert.ok(sentPrompt.includes("ALPHA_LINE_45_CONTENT"), "line 45 must be included");
  assert.equal(sentPrompt.includes("ALPHA_LINE_19_CONTENT"), false, "line 19 must NOT be included");
  assert.equal(sentPrompt.includes("ALPHA_LINE_46_CONTENT"), false, "line 46 must NOT be included");
  assert.equal(sentPrompt.includes("BETA_LINE_20_CONTENT"), false, "other same-name file must NOT be mixed in");

  // Verify persisted user message metadata records actual reference
  const snap = await http(`/api/sessions/${sid}`);
  const firstUser = snap.json.messages.find((m) => m.speaker === "user");
  assert.equal(firstUser.meta.references.length, 1);
  assert.equal(firstUser.meta.references[0].path, "alpha/newtask.go");
  assert.equal(firstUser.meta.references[0].start_line, 20);
  assert.equal(firstUser.meta.references[0].end_line, 45);
  assert.equal(firstUser.meta.references[0].content_hash, ref26.content_hash);

  // 4) File changes before sending -> returns 409 REFERENCE_STALE without adding a message; reconfirm succeeds
  const modifiedLines = linesA.replace("ALPHA_LINE_25_CONTENT", "ALPHA_LINE_25_EDITED_BY_USER");
  fs.writeFileSync(path.join(projRoot, "alpha", "newtask.go"), modifiedLines, "utf8");

  const staleSend = await http(`/api/sessions/${sid}/messages`, "POST", {
    content: "再检查一次",
    references: [{
      kind: "project_file",
      path: "alpha/newtask.go",
      start_line: 20,
      end_line: 45,
      expected_content_hash: ref26.content_hash,
    }],
  });
  assert.equal(staleSend.status, 409);
  assert.equal(staleSend.json.code, "REFERENCE_STALE");
  assert.equal(staleSend.json.stale_references.length, 1);
  assert.equal(staleSend.json.stale_references[0].reason, "modified");
  assert.notEqual(staleSend.json.stale_references[0].current_content_hash, ref26.content_hash);
  assert.equal(capturedPrompts.length, 1, "stale send must not trigger a turn");

  // Reconfirm using updated hash -> succeeds and sends updated snippet
  const reconfirmed = await http(`/api/sessions/${sid}/messages`, "POST", {
    content: "已确认变更，请继续",
    references: [{
      kind: "project_file",
      path: "alpha/newtask.go",
      start_line: 20,
      end_line: 45,
      expected_content_hash: staleSend.json.stale_references[0].current_content_hash,
    }],
  });
  assert.equal(reconfirmed.status, 202);
  await server.app.harness.get(sid).waitForIdle();
  assert.equal(capturedPrompts.length, 2);
  assert.ok(capturedPrompts[1].includes("ALPHA_LINE_25_EDITED_BY_USER"));

  // 5) Artifact version pinning: deliver v1, v2, then v3 -> pinning v2 still resolves v2's exact content & hash!
  const sessionObj = server.app.harness.get(sid);
  const artMgr = new ArtifactManager({ store: server.app.store });
  const deliverVersion = async (content, note) => {
    const f = await sessionObj.fileSpace.save({ name: "报告.md", content, description: note, actor: "assistant" });
    const res = artMgr.deliver({
      fileSpace: sessionObj.fileSpace,
      projectId,
      fileId: f.file_id,
      actor: "assistant",
      action: "agent_marked",
      note,
    });
    assert.equal(res.ok, true, res.reason);
    return res;
  };
  const d1 = await deliverVersion("第一版内容：V1_MARKER\n", "v1");
  const d2 = await deliverVersion("第二版内容：V2_UNIQUE_PAYLOAD\n第二行\n", "v2");
  assert.equal(d2.version.version, 2);
  const artId = d1.artifact.artifact_id;

  // Resolve v2 before v3 exists
  const resV2Before = await http("/api/references/resolve", "POST", {
    session_id: sid,
    references: [{ kind: "artifact", artifact_id: artId, version: 2 }],
  });
  assert.equal(resV2Before.status, 200);
  const v2Hash = resV2Before.json.references[0].content_hash;

  // Now deliver v3!
  const d3 = await deliverVersion("第三版内容：V3_NEWER_PAYLOAD\n", "v3");
  assert.equal(d3.version.version, 3);

  // Search surfaces both v3 and v2 so user can pick v2 explicitly
  const searchArt = await http(`/api/references/search?session_id=${encodeURIComponent(sid)}&q=报告`);
  assert.ok(searchArt.json.items.some((i) => i.kind === "artifact" && i.artifact_id === artId && i.version === 2));
  assert.ok(searchArt.json.items.some((i) => i.kind === "artifact" && i.artifact_id === artId && i.version === 3));

  // Send message referencing v2 AFTER v3 exists -> must still resolve v2 (NOT v3!)
  const sendV2 = await http(`/api/sessions/${sid}/messages`, "POST", {
    content: "按旧版 v2 核对",
    references: [{ kind: "artifact", artifact_id: artId, version: 2, expected_content_hash: v2Hash }],
  });
  assert.equal(sendV2.status, 202);
  await server.app.harness.get(sid).waitForIdle();
  assert.equal(capturedPrompts.length, 3);
  assert.ok(capturedPrompts[2].includes("V2_UNIQUE_PAYLOAD"), "pinned v2 content must be sent");
  assert.equal(capturedPrompts[2].includes("V3_NEWER_PAYLOAD"), false, "v3 content must NOT replace pinned v2");

  const finalSnap = await http(`/api/sessions/${sid}`);
  const lastUser = [...finalSnap.json.messages].reverse().find((m) => m.speaker === "user");
  assert.equal(lastUser.meta.references[0].artifact_id, artId);
  assert.equal(lastUser.meta.references[0].version, 2);
  assert.equal(lastUser.meta.references[0].content_hash, v2Hash);
});
