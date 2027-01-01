import "./_helpers/env.mjs";
import assert from "node:assert/strict";
import fs from "node:fs";
import http from "node:http";
import path from "node:path";
import { test } from "node:test";
import { DATA_ROOT } from "../src/config.js";
import { startServer } from "../src/api/server.js";
import { ArtifactManager } from "../src/artifacts/index.js";
import { criteriaFromSprintEvaluation } from "../src/harness/goal_criteria.js";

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

test("AF04 unit: reuses SprintContract/SprintEvaluation structures cleanly", () => {
  const contract = {
    id: "ct_1",
    criteria: [
      { id: "c1", description: "单测全绿", threshold: 100, weight: 1, source: "user" },
      { id: "c2", description: "导出报告", threshold: 80, weight: 1, source: "planner" },
    ],
  };
  const evaluation = {
    grades: [
      { criterionId: "c1", passed: true, score: 100, feedback: "12/12 passed" },
      { criterionId: "c2", passed: false, score: 40, feedback: "缺少摘要章节" },
    ],
  };
  const mapped = criteriaFromSprintEvaluation(contract, evaluation);
  assert.equal(mapped.length, 2);
  assert.equal(mapped[0].status, "passed");
  assert.equal(mapped[0].evidence[0].kind, "test_result");
  assert.equal(mapped[0].evidence[0].exit_code, 0);
  assert.equal(mapped[1].status, "failed");
  assert.equal(mapped[1].reason, "缺少摘要章节");
});

test("AF04 e2e: 2/3 evidence roll-up, stale detection & re-verification, Plan+Goal draft guard, restart persistence, and user final acceptance authority", async (t) => {
  const projRoot = path.join(DATA_ROOT, "workspaces", "af04-goal-proj");
  fs.mkdirSync(projRoot, { recursive: true });
  const specPath = path.join(projRoot, "README.md");
  fs.writeFileSync(specPath, "# Spec v1\n", "utf8");

  const server = await startServer({ host: "127.0.0.1", port: 0, skipGateway: true });
  t.after(() => server.close());
  const httpClient = apiClient(server);

  // Use a controllable fake runner so we can drive Plan+Goal cleanly offline
  let nextDeliverPlan = false;
  let nextDeliverResult = false;
  const origCreate = server.app.harness.create.bind(server.app.harness);
  const attachFake = (session) => {
    session.ensureRunner = () => ({
      engine: session.engine,
      run: async ({ onArtifactDelivered }) => {
        const artMgr = new ArtifactManager({ store: server.app.store });
        if (nextDeliverPlan) {
          nextDeliverPlan = false;
          const f = await session.fileSpace.save({ name: "计划.md", content: "# 计划\n1. 三条标准\n", actor: "assistant" });
          const d = artMgr.deliver({ fileSpace: session.fileSpace, fileId: f.file_id, action: "agent_marked", note: "plan v1" });
          onArtifactDelivered?.({ artifact_id: d.artifact.artifact_id, version: d.version.version, file_id: f.file_id, title: "计划.md" });
        }
        if (nextDeliverResult) {
          nextDeliverResult = false;
          const f = await session.fileSpace.save({ name: "结果.md", content: "# 最终结果\n已完成。\n", actor: "assistant" });
          const d = artMgr.deliver({ fileSpace: session.fileSpace, fileId: f.file_id, action: "agent_marked", note: "result v1" });
          onArtifactDelivered?.({ artifact_id: d.artifact.artifact_id, version: d.version.version, file_id: f.file_id, title: "结果.md" });
        }
        return {
          text: "已处理本轮。",
          segments: ["已处理本轮。"],
          usage: { input: 10, output: 10, cacheRead: 0, cacheWrite: 0 },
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
  server.app.harness.create = (input) => attachFake(origCreate(input));

  const projRes = await httpClient("/api/projects", "POST", { root_path: projRoot, activate: true });
  assert.equal(projRes.status, 201);
  const projectId = projRes.json.project.id;

  // 1) Start with combined `/plan /goal` — plan NOT yet approved!
  nextDeliverPlan = true;
  const created = await httpClient("/api/sessions", "POST", {
    project_id: projectId,
    prompt: "/plan /goal 完成三项验收目标",
  });
  assert.equal(created.status, 201);
  const sid = created.json.session_id;
  const sessionObj = server.app.harness.get(sid);
  await sessionObj.waitForIdle();

  const planSnap = await httpClient(`/api/sessions/${sid}`);
  assert.equal(planSnap.json.plan_mode, true);
  assert.equal(planSnap.json.goal_mode, true);
  assert.equal(planSnap.json.plan_pending, true);

  // While planning (before approve_plan), drafting 3 criteria is allowed -> contract_status="draft", all pending
  const draftRes = await httpClient(`/api/sessions/${sid}/goal/criteria`, "PUT", {
    criteria: [
      { id: "c1", description: "单元测试通过", source: "user" },
      { id: "c2", description: "产物报告交付", source: "user" },
      { id: "c3", description: "说明文档已核对", source: "user" },
    ],
  });
  assert.equal(draftRes.status, 200);
  assert.equal(draftRes.json.checklist.contract_status, "draft");
  assert.equal(draftRes.json.checklist.plan_draft_only, true);
  assert.equal(draftRes.json.checklist.label, "0/3");

  // Attempting to mark a criterion PASSED before plan approval MUST be rejected (409)
  const blockedPass = await httpClient(`/api/sessions/${sid}/goal/criteria/c1`, "PATCH", {
    status: "passed",
    evidence: [{ kind: "test_result", summary: "npm test 0 failures", command: "npm test", exit_code: 0 }],
  });
  assert.equal(blockedPass.status, 409);

  // 2) Approve plan -> checklist transitions from draft -> agreed
  const pendingPlan = planSnap.json.pending_review;
  const approveRes = await httpClient(`/api/sessions/${sid}/messages`, "POST", {
    content: "按计划执行",
    approve_plan: { artifact_id: pendingPlan.artifact_id, version: pendingPlan.version },
  });
  assert.equal(approveRes.status, 202);
  await sessionObj.waitForIdle();

  const afterApproveGoal = await httpClient(`/api/sessions/${sid}/goal`);
  assert.equal(afterApproveGoal.status, 200);
  assert.equal(afterApproveGoal.json.checklist.contract_status, "agreed");
  assert.equal(afterApproveGoal.json.checklist.plan_draft_only, false);
  assert.equal(afterApproveGoal.json.checklist.plan_artifact_id, pendingPlan.artifact_id);

  // 3) Deliver a report artifact v1, verify c1 (test_result) & c2 (artifact_version v1), leave c3 blocked with reason -> must show 2/3!
  const artMgr = new ArtifactManager({ store: server.app.store });
  const rep1 = await sessionObj.fileSpace.save({ name: "报告.md", content: "报告第一版\n", actor: "assistant" });
  const del1 = artMgr.deliver({ fileSpace: sessionObj.fileSpace, fileId: rep1.file_id, action: "agent_marked", note: "v1" });
  const repArtId = del1.artifact.artifact_id;

  await httpClient(`/api/sessions/${sid}/goal/criteria/c1`, "PATCH", {
    status: "passed",
    evidence: [{ kind: "test_result", summary: "node --test 全绿", command: "node --test", exit_code: 0 }],
  });
  await httpClient(`/api/sessions/${sid}/goal/criteria/c2`, "PATCH", {
    status: "passed",
    evidence: [{ kind: "artifact_version", artifact_id: repArtId, version: 1, summary: "报告.md v1 已交付" }],
  });
  // Attempt to mark c3 passed WITHOUT evidence -> must NOT count toward passed!
  const fakePass = await httpClient(`/api/sessions/${sid}/goal/criteria/c3`, "PATCH", {
    status: "passed",
    evidence: [],
  });
  assert.equal(fakePass.status, 200);
  assert.equal(fakePass.json.checklist.label, "2/3", "bare passed without evidence must NOT count");
  assert.equal(fakePass.json.checklist.items[2].status, "pending");
  assert.ok(fakePass.json.checklist.items[2].reason.includes("缺少有效验收证据"));

  // Mark c3 blocked with explicit reason
  const blocked3 = await httpClient(`/api/sessions/${sid}/goal/criteria/c3`, "PATCH", {
    status: "blocked",
    reason: "缺少接口负责人确认",
  });
  assert.equal(blocked3.json.checklist.label, "2/3");
  assert.equal(blocked3.json.checklist.blocked, 1);
  assert.equal(blocked3.json.checklist.items[2].reason, "缺少接口负责人确认");

  // 4) Evidence staleness:
  // (a) Artifact advances v1 -> v2 => c2 evidence becomes stale, dropping 2/3 -> 1/3!
  const rep2 = await sessionObj.fileSpace.save({ name: "报告.md", content: "报告第二版（已修订）\n", actor: "assistant" });
  const del2 = artMgr.deliver({ fileSpace: sessionObj.fileSpace, fileId: rep2.file_id, action: "agent_marked", note: "v2" });
  assert.equal(del2.version.version, 2);

  const afterV2 = await httpClient(`/api/sessions/${sid}/goal`);
  assert.equal(afterV2.json.checklist.label, "1/3", "updating artifact to v2 must expire v1 evidence");
  assert.equal(afterV2.json.checklist.stale, 1);
  const item2Stale = afterV2.json.checklist.items.find((i) => i.id === "c2");
  assert.equal(item2Stale.stale, true);
  assert.equal(item2Stale.status, "pending");
  assert.ok(item2Stale.reason.includes("v2"));

  // (b) Workspace mutates => c1 test_result evidence becomes stale, dropping 1/3 -> 0/3!
  sessionObj._onWorkspaceMutated({ tool: "edit", path: specPath });
  const afterMutate = await httpClient(`/api/sessions/${sid}/goal`);
  assert.equal(afterMutate.json.checklist.label, "0/3");
  assert.equal(afterMutate.json.checklist.stale, 2);

  // (c) Re-verify c1, c2 (with v2), and c3 (with source file README.md) -> 3/3!
  await httpClient(`/api/sessions/${sid}/goal/criteria/c1`, "PATCH", {
    status: "passed",
    evidence: [{ kind: "test_result", summary: "重跑测试全绿", command: "npm test", exit_code: 0 }],
  });
  await httpClient(`/api/sessions/${sid}/goal/criteria/c2`, "PATCH", {
    status: "passed",
    evidence: [{ kind: "artifact_version", artifact_id: repArtId, version: 2, summary: "报告.md v2" }],
  });
  await httpClient(`/api/sessions/${sid}/goal/criteria/c3`, "PATCH", {
    status: "passed",
    evidence: [{ kind: "source", path: "README.md", summary: "已核对说明文档" }],
  });
  const allThree = await httpClient(`/api/sessions/${sid}/goal`);
  assert.equal(allThree.json.checklist.label, "3/3");
  assert.equal(allThree.json.checklist.all_passed, true);

  // (d) Source file changes on disk => c3 automatically becomes stale -> 2/3!
  fs.writeFileSync(specPath, "# Spec v2 changed!\n", "utf8");
  const afterDocEdit = await httpClient(`/api/sessions/${sid}/goal`);
  assert.equal(afterDocEdit.json.checklist.label, "2/3");
  assert.equal(afterDocEdit.json.checklist.items.find((i) => i.id === "c3").stale, true);

  // Re-verify c3 again -> 3/3, then deliver final result
  await httpClient(`/api/sessions/${sid}/goal/criteria/c3`, "PATCH", {
    status: "passed",
    evidence: [{ kind: "source", path: "README.md", summary: "重新核对 v2" }],
  });
  nextDeliverResult = true;
  await httpClient(`/api/sessions/${sid}/messages`, "POST", { content: "交付最终结果" });
  await sessionObj.waitForIdle();

  // 5) User retains final acceptance authority: even with 3/3 passed, session is `ready` (NOT auto-accepted!)
  const readySnap = await httpClient(`/api/sessions/${sid}`);
  assert.equal(readySnap.json.state, "ready", "must wait for explicit user acceptance even when 3/3 passed");
  assert.equal(readySnap.json.goal_progress.label, "3/3");

  // 6) Restart server and verify full checklist & progress survive restart!
  await server.close();
  const restarted = await startServer({ host: "127.0.0.1", port: 0, skipGateway: true });
  t.after(() => restarted.close());
  const http2 = apiClient(restarted);
  const restoredSnap = await http2(`/api/sessions/${sid}`);
  assert.equal(restoredSnap.status, 200);
  assert.equal(restoredSnap.json.state, "ready");
  assert.equal(restoredSnap.json.goal_progress.label, "3/3");
  assert.equal(restoredSnap.json.goal_checklist.items.length, 3);
  assert.equal(restoredSnap.json.goal_checklist.items[0].status, "passed");

  // Manual revalidate via API endpoint works
  const reval = await http2(`/api/sessions/${sid}/goal/criteria/c1/revalidate`, "POST", { reason: "用户要求复测" });
  assert.equal(reval.status, 200);
  assert.equal(reval.json.checklist.label, "2/3");
  assert.equal(reval.json.checklist.items[0].stale, true);

  // User explicitly accepts -> transitions to accepted
  const acceptRes = await http2(`/api/sessions/${sid}/accept`, "POST", {
    artifact_id: restoredSnap.json.pending_review.artifact_id,
    version: restoredSnap.json.pending_review.version,
  });
  assert.equal(acceptRes.status, 200);
  assert.equal(acceptRes.json.state, "accepted");
});
