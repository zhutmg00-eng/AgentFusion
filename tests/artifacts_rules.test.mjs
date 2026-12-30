/**
 * Artifacts 收录规则（src/artifacts/rules.js）：三道判断的纯决策逻辑。
 *
 * 构造输入直接测，不读文件、不查库、不启动服务（PRODUCT_UPDATE_PLAN 验收 A）：
 *   ① 有交付动作 —— agent_marked / user_added；自称完成、粘贴路径不触发。
 *   ② 有可用内容 —— 非空、可解析（JSON/魔数）、纯文本排除空白与占位。
 *   ③ 有明确归属 —— 有项目 ID 进全局视图；没有则 unassigned 留在对话内。
 */
import "./_helpers/env.mjs";
import { test } from "node:test";
import assert from "node:assert/strict";

import {
  DELIVER_ACTION_AGENT,
  DELIVER_ACTION_USER,
  EXCLUDED_KINDS,
  classifySessionFile,
  evaluateAdmission,
  typeLabelOf,
  validateContent,
} from "../src/artifacts/rules.js";

const TEXT = (s) => Buffer.from(s, "utf8");
const sessionFile = { file_id: "ab12cd34", path: "报告.md", tags: [] };

/* ------------------------------------------------------------------ ① 交付动作 */

test("rules: 没有交付动作一律拒绝（stage=action）", () => {
  for (const action of [undefined, null, "", "claimed_done", "path_pasted", "file_created"]) {
    const result = evaluateAdmission({ action, sessionFile, bytes: TEXT("正文"), projectId: "p1" });
    assert.equal(result.ok, false, `action=${action} 不应收录`);
    assert.equal(result.stage, "action");
    assert.match(result.reason, /交付动作/);
  }
});

test("rules: 两种明确交付动作都通过 ①", () => {
  for (const action of [DELIVER_ACTION_AGENT, DELIVER_ACTION_USER]) {
    const result = evaluateAdmission({ action, sessionFile, bytes: TEXT("正文"), projectId: "p1" });
    assert.equal(result.ok, true, `action=${action} 应通过`);
  }
});

test("rules: 上传资料/草稿/截图/构建日志默认不收录，仅用户明确加入才可能通过", () => {
  for (const kind of EXCLUDED_KINDS) {
    const agent = evaluateAdmission({
      action: DELIVER_ACTION_AGENT, kind, sessionFile, bytes: TEXT("正文"), projectId: "p1",
    });
    assert.equal(agent.ok, false, `${kind} 代理标注交付也不收录`);
    assert.equal(agent.stage, "action");
    // 例外路径：用户明确「加入项目产物」交给 ②/③ 继续判断。
    const user = evaluateAdmission({
      action: DELIVER_ACTION_USER, kind, sessionFile, bytes: TEXT("正文"), projectId: "p1",
    });
    assert.equal(user.ok, true, `${kind} 用户明确指定可通过 ①`);
  }
});

/* ------------------------------------------------------------------ ② 可用内容 */

test("rules: 文件不属于会话（无 sessionFile）拒绝（stage=content）", () => {
  const result = evaluateAdmission({ action: DELIVER_ACTION_AGENT, bytes: TEXT("正文"), projectId: "p1" });
  assert.equal(result.ok, false);
  assert.equal(result.stage, "content");
  assert.match(result.reason, /会话/);
});

test("rules: 来源不可追溯拒绝（stage=content）", () => {
  const result = evaluateAdmission({
    action: DELIVER_ACTION_AGENT, sessionFile, sourceTraceable: false, bytes: TEXT("正文"), projectId: "p1",
  });
  assert.equal(result.ok, false);
  assert.equal(result.stage, "content");
});

test("rules: 空内容不收录", () => {
  for (const bytes of [null, undefined, Buffer.alloc(0)]) {
    const result = evaluateAdmission({
      action: DELIVER_ACTION_AGENT, sessionFile, bytes, projectId: "p1",
    });
    assert.equal(result.ok, false);
    assert.equal(result.stage, "content");
    assert.match(result.reason, /空/);
  }
});

test("rules: 纯文本排除空白与占位内容", () => {
  for (const text of ["", "   \n\t  ", "TODO", "TBD。", "占位", "待补充，", "lorem ipsum", "无", "N/A", "暂无内容"]) {
    const result = evaluateAdmission({
      action: DELIVER_ACTION_AGENT, sessionFile, format: "text", bytes: TEXT(text), projectId: "p1",
    });
    assert.equal(result.ok, false, `占位文本 ${JSON.stringify(text)} 不应收录`);
    assert.equal(result.stage, "content");
  }
  const okText = evaluateAdmission({
    action: DELIVER_ACTION_AGENT, sessionFile, format: "text", bytes: TEXT("# 调研报告\n正文内容。"), projectId: "p1",
  });
  assert.equal(okText.ok, true);
});

test("rules: JSON 能解析则验证解析", () => {
  const good = evaluateAdmission({
    action: DELIVER_ACTION_AGENT, sessionFile, format: "json", bytes: TEXT('{"a":1}'), projectId: "p1",
  });
  assert.equal(good.ok, true);
  for (const bad of ["{oops", "42", '"str"', "null"]) {
    const result = evaluateAdmission({
      action: DELIVER_ACTION_AGENT, sessionFile, format: "json", bytes: TEXT(bad), projectId: "p1",
    });
    assert.equal(result.ok, false, `JSON ${bad} 不应通过`);
    assert.equal(result.stage, "content");
  }
});

test("rules: 二进制按魔数校验，文件头与扩展名不符不收录", () => {
  const png = evaluateAdmission({
    action: DELIVER_ACTION_AGENT, sessionFile, format: "image",
    bytes: Buffer.concat([Buffer.from([0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a]), Buffer.alloc(8)]),
    projectId: "p1",
  });
  assert.equal(png.ok, true);
  const fakePng = evaluateAdmission({
    action: DELIVER_ACTION_AGENT, sessionFile, format: "image", bytes: TEXT("这不是图片"), projectId: "p1",
  });
  assert.equal(fakePng.ok, false);
  assert.match(fakePng.reason, /魔数|文件头/);
  const pdf = evaluateAdmission({
    action: DELIVER_ACTION_AGENT, sessionFile, format: "pdf", bytes: TEXT("%PDF-1.4 …"), projectId: "p1",
  });
  assert.equal(pdf.ok, true);
});

test("rules: validateContent 直接暴露空与占位语义", () => {
  const empty = validateContent({ format: "text", bytes: Buffer.alloc(0) });
  assert.equal(empty.ok, false);
  assert.match(empty.reason, /空/);
  assert.equal(validateContent({ format: "text", bytes: TEXT("x") }).ok, true);
  assert.equal(validateContent({ format: "binary", bytes: TEXT("whatever") }).ok, true, "无魔数要求的格式只验非空");
});

/* ------------------------------------------------------------------ ③ 明确归属 */

test("rules: 无项目归属时通过但标记 unassigned（留在对话内）", () => {
  const result = evaluateAdmission({
    action: DELIVER_ACTION_USER, sessionFile, bytes: TEXT("正文"), projectId: null,
  });
  assert.equal(result.ok, true);
  assert.equal(result.unassigned, true);
  const bound = evaluateAdmission({
    action: DELIVER_ACTION_USER, sessionFile, bytes: TEXT("正文"), projectId: "proj_x",
  });
  assert.equal(bound.ok, true);
  assert.equal(bound.unassigned, undefined);
});

/* -------------------------------------------------------------------- 分类 */

test("rules: 会话文件类别默认不收录项的识别", () => {
  assert.equal(classifySessionFile({ path: "inputs/1-参考资料.md" }).kind, "input");
  assert.equal(classifySessionFile({ path: "报告.md", tags: ["input"] }).kind, "input");
  assert.equal(classifySessionFile({ path: "屏幕截图.png" }).kind, "screenshot");
  assert.equal(classifySessionFile({ path: "error_screenshot_01.png" }).kind, "screenshot");
  assert.equal(classifySessionFile({ path: "方案草稿.md" }).kind, "draft");
  assert.equal(classifySessionFile({ path: "报告.md", tags: ["Draft"] }).kind, "draft");
  assert.equal(classifySessionFile({ path: "build.log" }).kind, "build_log");
  assert.equal(classifySessionFile({ path: "构建日志.log" }).kind, "build_log");
  assert.equal(classifySessionFile({ path: "compile-build.log" }).kind, "build_log");
  // 正式交付物不被误伤。
  assert.equal(classifySessionFile({ path: "调研报告.md" }).kind, "deliverable");
  assert.equal(classifySessionFile({ path: "安装包说明.md" }).kind, "deliverable");
  assert.equal(classifySessionFile({ path: "slides.pptx" }).kind, "deliverable");
});

test("rules: typeLabelOf 只描述预览方式，不猜测重要性", () => {
  assert.equal(typeLabelOf(".png"), "image");
  assert.equal(typeLabelOf(".jpg"), "image");
  assert.equal(typeLabelOf(".xlsx"), "table");
  assert.equal(typeLabelOf(".csv"), "table");
  assert.equal(typeLabelOf(".docx"), "document");
  assert.equal(typeLabelOf(".pdf"), "document");
  assert.equal(typeLabelOf(".js"), "code");
  assert.equal(typeLabelOf(".md"), "text");
  assert.equal(typeLabelOf(".zip"), "archive");
  assert.equal(typeLabelOf(".exe"), "executable");
  assert.equal(typeLabelOf(".weird"), "file");
  assert.equal(typeLabelOf(""), "file");
});
