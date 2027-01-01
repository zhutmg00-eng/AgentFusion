import "./_helpers/env.mjs";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { test } from "node:test";
import { TurnRunner } from "../src/kernel/turn/runner.js";
const cases=JSON.parse(readFileSync(new URL("../native/internal/kernel/turn/testdata/turns.json", import.meta.url)));
for (const c of cases) test("M09 real Node turn / "+c.name, async()=>{
  const history=[],calls=[],requests=[];
  const session={id:"offline-case",modelId:"offline",get leafEntryId(){return String(history.length)},appendMessage(m){history.push(m)},appendMessages(ms){history.push(...ms)},messagesForModel(){return history.slice()}};
  const gateway={async *stream(req){const index=requests.length;requests.push(req.messages.slice());assert.ok(index<c.steps.length,"extra gateway call");for(const e of c.steps[index])yield structuredClone(e)}};
  const tools={async executeBatch(batch){calls.push(...batch.map(x=>x.id));return batch.map(x=>({toolCallId:x.id,toolName:x.name,content:[{type:"text",text:c.errorTool?"denied":"ok:"+x.id}],isError:!!c.errorTool}))}};
  const out=await new TurnRunner({session,gateway,tools,toolSpecs:[{name:"read"}],maxSteps:c.maxSteps||8,maxRetries:2,retryDelayMs:0,inactivityTimeoutMs:0}).run({input:"fixture"});
  const summary={roles:history.map(m=>m.role),calls,terminal:out.aborted?"aborted":out.error==="max_steps"?"max_steps":out.error?"error":"completed",requests:requests.length,steps:out.steps,text:out.text};
  assert.deepEqual(summary,c.want);
  if(c.name==="multi-tool-persist-then-next-request"){assert.deepEqual(requests[1].slice(-2).map(m=>[m.toolCallId,m.content[0].text]),[["a","ok:a"],["b","ok:b"]])}
});
