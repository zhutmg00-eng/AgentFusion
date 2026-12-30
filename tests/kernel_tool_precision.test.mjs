import { TEST_TEMP_DIR } from "./_helpers/env.mjs";
import assert from "node:assert/strict";
import test from "node:test";
import fs from "node:fs/promises";
import path from "node:path";
import { ToolExecutor, ToolRegistry } from "../src/kernel/tools/index.js";
import { createBuiltinTools } from "../src/kernel/tools/builtins/index.js";
import { createKernelGuards } from "../src/kernel/guards/index.js";

function setup(defs, approve = () => {}) {
  const registry = new ToolRegistry();
  registry.registerMany(defs);
  return new ToolExecutor({ registry, ...createKernelGuards({ gate: approve }) });
}

test("stringified containers: do not pick one of two keys or silently round numbers before approval", async () => {
  const approved = [], used = [];
  const tools = setup([{ name: "inspect", description: "inspect sample rows", readOnly: true,
    parameters: { type: "object", required: ["rows"], properties: { rows: { type: "array",
      items: { type: "object", required: ["n"], properties: { n: { type: "number" }, comment: {type:"string"} } } } } },
    execute({ rows }) { used.push(rows); return "ok"; },
  }], ({input}) => { approved.push(input); });
  const cases = [];
  for (let i = 0; i < 32; i++) {
    cases.push(["duplicate", '[{"n":' + i + ',"\\u006e":123}]']);
    cases.push(["rounded", '[{"n":900719925474099' + (3 + i % 5) + '}]']);
    cases.push(["overflow", '[{"n":1e999}]']);
    cases.push(["valid", JSON.stringify([{ n: i + 0.25, comment: 'text includes "n":, }, \\\\ and 字' }])]);
  }
  const results = await tools.executeBatch(cases.map(([_, rows], i) => ({ id: String(i), name:"inspect", args:{rows} })));
  assert.deepEqual(approved.map(x=>x.rows), cases.filter(([k])=>k==="valid").map(([,s])=>JSON.parse(s)));
  assert.deepEqual(used, approved.map(x=>x.rows));
  for (const [i, r] of results.entries()) {
    assert.equal(r.toolCallId, String(i));
    assert.equal(r.isError, cases[i][0]!=="valid");
    if (r.isError) {
      assert.deepEqual([r.recovery.kind, r.recovery.executed], ["arguments", false]);
      assert.match(r.content[0].text, cases[i][0] === "duplicate" ? /重复字段/ : /无损转换/);
    }
  }
});

test("edit: distinguish existing file with stale oldText from missing resource, and recover without duplicate writes", async () => {
  const approvals = [];
  const tools = setup(createBuiltinTools(TEST_TEMP_DIR), ({toolName}) => { approvals.push(toolName); });
  for (let n=0; n<8; n++) {
    const name = "round-" + n + "-timeout-not found.txt", abs=path.join(TEST_TEMP_DIR,name);
    const original="A" + n, next="B" + n;
    const edit = (oldText,newText) => tools.execute({name:"edit", args:{path:name, edits:[{oldText,newText}]}});
    const absent = await edit(original,next);
    assert.equal(absent.recovery.kind,"not_found");
    await fs.writeFile(abs, original, "utf8");
    const stale = await edit("stale",next);
    assert.equal(stale.recovery.kind,"arguments");
    assert.equal(stale.recovery.executed,true);
    assert.equal(await fs.readFile(abs,"utf8"),original);
    const ambiguous = await tools.execute({name:"edit",args:{ path:name, edits: '[{"oldText":"stale","oldText":"' + original + '","newText":"unexpected"}]' }});
    assert.equal(ambiguous.recovery?.executed,false);
    assert.equal(await fs.readFile(abs,"utf8"),original);
    assert.equal((await edit(original,next)).isError,false);
    assert.equal((await edit(original,next)).blocked,true);
    assert.equal(await fs.readFile(abs,"utf8"),next);
  }
  assert.equal(approvals.length, 24);
});
test("per-action consent does not reuse success or repeatedly prompt after matching denials", async () => {
  let approvals=0, executions=0;
  const tools=setup([{name:"fixture_per_action", description:"test only", perCallConsent:true,
    execute(){ executions++; return "ok"; }}],
    ()=>({block:++approvals>3, reason:"denied by test user"}));
  for(let id=0;id<6;id++){
    const result=await tools.execute({name:"fixture_per_action",callId:String(id),args:{which:"same"}});
    assert.equal(result.isError,id>=3);
    if(id>=3) assert.deepEqual([result.recovery.kind,result.recovery.executed],[id===5?"loop":"permission",false]);
  }
  assert.equal(approvals,5);
  assert.equal(executions,3);
});
