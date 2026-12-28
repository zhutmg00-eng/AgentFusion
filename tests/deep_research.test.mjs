import "./_helpers/env.mjs";
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import { test } from "node:test";
import { startServer } from "../src/api/server.js";
import { DIRS } from "../src/config.js";
import { createSkills, builtinResearchPrompt } from "../src/skills.js";
import { agentSystemPrompt, getAgent, listAgents } from "../src/harness/agents.js";
import { HarnessRunner } from "../src/harness/runner.js";

test("Deep Research is bundled for the researcher profile and upgrades without replacing custom skill data", (t) => {
  const builtIn = createSkills({ seed: false }).get("deep-research");
  assert.equal(builtIn?.license, "Apache-2.0");
  assert.equal(builtIn.disable_model_invocation, true);
  assert.match(builtIn.body, /未解决问题/);
  assert.match(builtIn.body, /subagent/);
  assert.match(builtIn.body, /task_file_save/);
  assert.doesNotMatch(builtIn.body, /群主|群文件|群附件|侦察员|其他成员/);
  assert.ok(fs.existsSync(path.join(builtIn.dir, "NOTICE.md")));
  assert.ok(fs.existsSync(path.join(builtIn.dir, "LICENSE")));

  const custom = path.join(DIRS.skills, "deep-research");
  const packageFile = path.join(custom, "SKILL.md");
  fs.mkdirSync(custom, { recursive: true });
  const contents = "---\nname: deep-research\ndescription: 本地保留版本\n---\n\n不要覆盖我的技能。\n";
  fs.writeFileSync(packageFile, contents, "utf8");
  t.after(() => fs.unlinkSync(packageFile));

  const registry = createSkills();
  assert.equal(registry.get("deep-research").description, "本地保留版本");
  assert.equal(fs.readFileSync(packageFile, "utf8"), contents);

  // The bundled workflow is injected into the researcher profile, never the user's mutable override.
  assert.doesNotMatch(builtinResearchPrompt(), /不要覆盖我的技能/);
  const researcher = getAgent("researcher");
  const prompt = agentSystemPrompt(researcher);
  assert.equal(researcher.readOnly, true);
  assert.match(prompt, /内置深度调研流程/);
  assert.match(prompt, /没有可用工具时明确说明未联网/);
  assert.match(prompt, /未解决问题/);
  assert.doesNotMatch(prompt, /不要覆盖我的技能/);
  assert.ok(researcher.tools.includes("task_file_read"));
  assert.ok(!researcher.tools.includes("subagent"));
  const worker = getAgent("worker");
  assert.doesNotMatch(agentSystemPrompt(worker), /内置深度调研流程/);
  assert.ok(listAgents().some((agent) => agent.name === "researcher"));
});

test("Deep Research preset uses one read-only harness with attachment tools and read-only researcher subagents", { timeout: 15000 }, async (t) => {
  const server = await startServer({ host: "127.0.0.1", port: 0, skipGateway: true });
  t.after(() => server.close());
  const create = server.app.harness.create.bind(server.app.harness);
  server.app.harness.create = (input) => {
    const created = create(input);
    created._enqueueTurn = () => Promise.resolve();
    return created;
  };
  const skills = await (await fetch(server.url + "/api/skills")).json();
  assert.ok(skills.skills.some((skill) => skill.name === "deep-research"));
  const presets = await (await fetch(server.url + "/api/presets")).json();
  const researchPreset = presets.presets.find((preset) => preset.key === "research");
  assert.equal(researchPreset.label, "深度调研");
  assert.equal(researchPreset.read_only, true);
  assert.deepEqual(researchPreset.subagents, ["researcher", "explore", "reviewer"]);

  const res = await fetch(server.url + "/api/sessions", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({
      request_id: "29020304050607080910111213141516",
      preset: "research",
      prompt: "根据附件调查园艺实验的结果。",
      inputs: [{ name: "实验.txt", content: "记录日期和测量值。" }],
    }),
  });
  assert.equal(res.status, 201);
  const task = await res.json();
  assert.equal(task.preset, "research");
  assert.equal(task.preset_label, "深度调研");
  assert.equal(task.settings.workbench.preset, "research");
  assert.deepEqual(task.subagents, { enabled: true, allowed: ["researcher", "explore", "reviewer"] });
  assert.equal(task.files.length, 1);
  assert.match(task.files[0].path, /^inputs\//);

  const session = server.app.harness.get(task.session_id);
  const runner = session.ensureRunner();
  const names = runner.activeToolNames();
  assert.match(runner.buildSystemPrompt(), /内置深度调研流程/);
  assert.equal(runner.readOnly, true);
  assert.ok(names.includes("task_file_read"));
  assert.ok(names.includes("task_file_list"));
  assert.ok(names.includes("task_file_save"));
  assert.ok(names.includes("skill_invoke"));
  assert.ok(names.includes("subagent"));
  assert.ok(!names.some((name) => /^(?:browser_|computer_|bash$|powershell$|edit$|write$)/.test(name)));
  assert.deepEqual(runner._availableSubagentAgents().map((agent) => agent.name), ["explore", "researcher", "reviewer"]);

  // A researcher child is a leaf: no subagent tool, no file writing, research flow appended.
  const researcher = getAgent("researcher");
  const child = new HarnessRunner({
    sessionId: task.session_id,
    role: "subagent",
    agentDef: researcher,
    preset: runner.preset,
    fileSpace: session.fileSpace,
    readOnly: true,
    toolAllowlist: researcher.tools,
  });
  const childTools = child.activeToolNames();
  assert.match(child.buildSystemPrompt(), /内置深度调研流程/);
  assert.ok(childTools.includes("task_file_read"));
  assert.ok(!childTools.includes("task_file_save"));
  assert.ok(!childTools.includes("subagent"));
});
