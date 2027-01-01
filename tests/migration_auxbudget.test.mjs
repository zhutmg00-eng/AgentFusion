import "./_helpers/env.mjs";
import assert from "node:assert/strict";
import {readFileSync} from "node:fs";
import test from "node:test";
import {AuxBudget} from "../src/auxmodel/budget.js";
import {createAuxGenerate} from "../src/auxmodel/generate.js";
const cases=JSON.parse(readFileSync(new URL("../native/internal/kernel/auxbudget/testdata/plans.json",import.meta.url)));
for(const c of cases)test("M07 auxiliary Node plan / "+c.name,()=>{
 const b=new AuxBudget(),r=b.planRequest(c.purpose,{system:c.system,userContent:c.user,keep:c.keep});assert.deepEqual({fits:r.fits,estimated:r.estimatedInputTokens,maxOut:r.maxOutputTokens,user:r.userContent,compressed:r.compressed,...(r.reason?{reason:r.reason}:{})},c.want);
});
test("legacy explicit model, no tools and purpose tag",async()=>{const requests=[];const g={streamFor(){},async generateOnce(req){requests.push(req);return {ok:true,text:"ok"}}};assert.equal(createAuxGenerate({gateway:g,modelId:""}),null);assert.equal(requests.length,0);const gen=createAuxGenerate({gateway:g,modelId:"aux"});const r=await gen({purpose:"reflection",system:"policy",userContent:"note",maxOutputTokens:320});assert.equal(r.ok,true);const q=requests[0];assert.equal(q.modelId,"aux");assert.deepEqual(q.tools,[]);assert.equal(q.purpose,"reflection");assert.equal(q.thinkingLevel,"off");assert.equal(q.maxOutputTokens,320)});
test("legacy accounting positive, unknown, in-flight and idempotent settlement",()=>{
 const price={inputPerMillion:1,outputPerMillion:2};
 const b=new AuxBudget({prices:price,moneyLimit:0.000384});
 assert.deepEqual(b.reservation(),{input:36000,output:4640,cost:(36000+9280)/1e6});
 const handle=b.reserve("title");assert.equal(handle.ok,true);assert.equal(b.reserve("title").reason,"money_limit");handle.release();assert.equal(b.spent().calls,0);
 const h=b.reserve("title");h.settle({input:12,output:3,cost:0});h.settle(null);assert.equal(b.spent().calls,1);assert.equal(b.spent().cost,(12+6)/1e6);
 const b2=new AuxBudget({prices:price,moneyLimit:0.000384});b2.reserve("title").settle(null);assert.equal(b2.spent().input,320);assert.equal(b2.spent().output,32);assert.equal(b2.spent().calls,1);
 assert.equal(new AuxBudget({moneyLimit:1}).canAfford("title").reason,"price_unknown");
});
