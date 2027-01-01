import "./_helpers/env.mjs";
import test from "node:test";
import assert from "node:assert/strict";
import {readFileSync} from "node:fs";
import {createKernelSubagentTool} from "../src/harness/kernel_subagent_tool.js";
const cases=JSON.parse(readFileSync(new URL("../native/internal/kernel/orchestration/testdata/cases.json",import.meta.url)));
for(const c of cases)test("M12 legacy kernel subagent / "+c.name,async()=>{
 let creates=0,starts=0;const jobs=new Map();
 const manager={createTask(options){const id="job"+String(++creates);jobs.set(id,options);return {id}},start(id){starts++;const j=jobs.get(id);const raw=j.prompt.split("\n")[0];const failed=raw==="fail";return {promise:Promise.resolve({task:{id,status:failed?"failed":"completed",result:failed?"":"result-"+j.lane,...(failed?{error:"test failure"}:{})}})}}};
 const tool=createKernelSubagentTool({runner:{sessionId:"parent",turnCount:1},taskManager:manager,availableAgents:["worker","reviewer","explore"].map(name=>({name,tools:["read"]}))});
 if(c.invalid){await assert.rejects(()=>tool.execute(c.args,{toolCallId:"call"}));assert.equal(creates,0);return}
 const res=await tool.execute(c.args,{toolCallId:"call"});assert.deepEqual({mode:res.details.mode,status:res.details.runs.map(r=>r.status),errors:!!res.isError,starts},c.want);
 if(c.name==="single"){const j=[...jobs.values()][0];assert.ok(j.prompt.includes("<handoff>\nGoal: check A"));assert.ok(j.prompt.includes("Write back as: decision"));assert.ok(!j.prompt.includes("parent-private"))}
 if(c.name==="chain"){const jobsList=[...jobs.values()];assert.match(jobsList[1].prompt,/inspect result-worker/);assert.match(jobsList[2].prompt,/上一步结果（供参考）\nresult-reviewer/)}
});
