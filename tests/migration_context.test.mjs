import "./_helpers/env.mjs";
import test from "node:test";
import assert from "node:assert/strict";
import {readFileSync} from "node:fs";
import {TokenBudget,estimateMessageTokens,estimateRequestTokens,PromptBuilder,Compactor} from "../src/kernel/context/index.js";
import {createTurnBudget} from "../src/kernel/context/compactor.js";
import {previewEvidence,projectMessages,pruneToolHistory} from "../src/kernel/context/projection.js";
import {KernelSession} from "../src/kernel/session/session.js";
import {SessionStore} from "../src/kernel/session/store.js";
import {testPath} from "./_helpers/env.mjs";
const f=JSON.parse(readFileSync(new URL("../native/internal/kernel/context/testdata/contract.json",import.meta.url)));
for(const row of f.budget) test("M08 budget "+row.name,()=>{
 const b=createTurnBudget(row.model), m=b.measure(row);
 assert.deepEqual(row.messages.map(estimateMessageTokens),row.expect);
 assert.equal(m.estimatedTokens,row.estimated);
 assert.equal(estimateRequestTokens(row),row.estimated);
 if("effective" in row) assert.equal(m.effectiveTokens,row.effective);
 if("shouldCompact" in row) assert.equal(m.shouldCompact,row.shouldCompact);
});
test("M08 cache prefix: replacement retains slot; removal and re-add; clone isolated",()=>{
 const p=new PromptBuilder(f.prompt.parts);
 for(const [k,v] of f.prompt.operations)p.setSection(k,v);
 const copy=p.clone().add("fork").removeSection("stable");
 assert.equal(p.render(),f.prompt.expected);
 assert.notEqual(copy.render(),p.render());
});
test("M08 branch-local replay, compacted parallel calls and synthetic tail",()=>{
 const store=new SessionStore({dbPath:testPath("m08-branch.db")});
 try{
 const session=KernelSession.create(store,{id:"m08"});
 for(const e of f.branch.entries)session.append(e.kind,e.payload,{entryId:e.entryId,parentId:e.parentId,createdAt:e.createdAt});
 for(const c of f.branch.cases){
 session.setLeaf(c.leaf);
 const s=session.modelSnapshot();
 assert.deepEqual(s.messageEntries.map(e=>e.entryId),c.ids);
 assert.deepEqual(s.messages.map(m=>m.role),c.roles);
 if(c.leaf==="g"){
 assert.deepEqual(s.messages[0],{role:"user",content:[{type:"text",text:"[Context summary]\nfolded"}],synthetic:true,timestamp:1767225600000});
 assert.deepEqual(s.messages[1].content.map(x=>x.id),s.messages.slice(2,4).map(x=>x.toolCallId));
 }
 }
 }finally{store.close()}
});
test("M08 projection caps log size and keeps diagnostic provenance, IDs and original messages",()=>{
 const log="command\n"+"a".repeat(1200)+"\nerror 42\n"+"b".repeat(1200)+"\nexit:1";
 const original=[{role:"tool",toolCallId:"old",content:log},{role:"assistant",content:[]},{role:"tool",toolCallId:"new",isError:true,content:log}];
 const result=projectMessages(original,{},384);
 assert.equal(result[0].content[0].text,"command\n"+"a".repeat(29)+"\n…[已省略部分输出]…\nerror 42\n"+"b".repeat(30)+"\nexit:1");assert.ok(result[0].content[0].text.includes("error 42"));
 assert.ok(result[0].content[0].text.startsWith("command"));assert.ok(result[0].content[0].text.endsWith("exit:1"));
 const pruned=pruneToolHistory(original,1,false);
 assert.equal(pruned[1],original[1]);assert.equal(pruned[2],original[2]);assert.equal(original[0].content,log);
});
test("M08 force compaction never separates parallel tool pairs or synthetic continuations",async()=>{
 for(const width of [1,2,4,8,16]){
 const store=new SessionStore({dbPath:testPath("m08-forced-"+width+".db")});
 try{
 const session=KernelSession.create(store,{id:"paired-"+width});
 session.appendMessage({role:"user",content:"historical notes ".repeat(32)});
 session.appendMessage({role:"assistant",content:"past"});
 const first=session.appendMessage({role:"assistant",content:Array.from({length:width},(_,i)=>({type:"tool_call",id:"id-"+i,name:"read",args:{}}))});
 for(let i=0;i<width;i++)session.appendMessage({role:"tool",toolCallId:"id-"+i,content:"ok"});
 session.appendMessage({role:"user",content:"continue",synthetic:true});
 const before=session.modelSnapshot();
 const c=new Compactor({session,contextWindow:4096,keepRecentMessages:1,archive:false,workspaceRoot:null,summarize:()=>({summary:"past"})});
 const out=await c.maybeCompact({force:true});
 assert.equal(out.compacted,true);assert.equal(out.keepFromEntryId,first.entryId);
 const after=session.modelSnapshot();assert.deepEqual(after.messages.slice(1),before.messages.slice(2));
 }finally{store.close()}
 }
});
import {finalizeSummary,createTurnCompactor} from "../src/kernel/context/compactor.js";
import {canonicalizeToolSpecs} from "../src/kernel/guards/index.js";
for(const row of f.summaries)test("M08 summary sections "+row.name,()=>assert.equal(finalizeSummary(row),row.expected));
for(const row of f.prefixOrders)test("M08 UTF16 tool prefix "+row.name,()=>{
 const specs=row.names.map((name,i)=>({name,tag:i}));
 assert.deepEqual(canonicalizeToolSpecs(specs).map(x=>x.tag),row.indices);
 assert.deepEqual(specs.map(x=>x.tag),row.names.map((_,i)=>i));
});

for(const row of f.decisions)test("M08 compactor transaction "+row.name,async()=>{
 const store=new SessionStore({dbPath:testPath("m08-tx-"+row.name+".db")});
 try{
 const session=KernelSession.create(store,{id:"ctx"});session.appendMessage({role:"user",content:"do not upload\n"+"notes ".repeat(140)});
 session.appendMessage({role:"assistant",content:"past"});session.appendMessage({role:"user",content:"next"});
 const ctl=new AbortController();
 const comp=new Compactor({session,summarize:async()=>{
 if(row.mode==="error")throw new Error("synthetic");if(row.mode==="cancel")ctl.abort();
 if(row.mode==="stale")session.appendMessage({role:"user",content:"changed"});
 return {summary:row.mode==="empty"?"":"summary"};},archive:false,workspaceRoot:null,keepRecentMessages:1,contextWindow:2048});
 const out=await comp.maybeCompact({force:row.mode!=="normal",signal:ctl.signal});
 assert.equal(out.reason==="force"?"manual":out.reason,row.want);assert.equal(session.getBranch().filter(x=>x.kind==="compaction").length,row.commits);
 if(row.commits)assert.equal(out.entry.payload.summary,"summary\n历史用户要求摘录（后续变更优先）\ndo not upload");
 }finally{store.close()}
});

import {createGatewaySummarizer,renderCompactionArchive,writeCompactionArchive,writeActiveWorkFile,applyResumeReminder,buildResumeReminder} from "../src/kernel/context/compactor.js";
import {mkdirSync,readFileSync as readText} from "node:fs";import path from "node:path";
test("M08 bounded real summarizer pages and usage (no fee)",async()=>{
 const x=f.summaryPages,body=x.first+x.text.repeat(x.repeat)+"\n\n"+x.other.repeat(x.otherRepeat)+x.last,seen=[];
 const gateway={async *stream(req){assert.equal(req.tools.length,0);assert.equal(req.purpose,"summary");assert.equal(req.thinkingLevel,"off");seen.push(req.messages[0].content);yield {type:"usage",usage:{input:1,output:1,total:2}};yield {type:"finish",message:{content:[{type:"text",text:"summary"+seen.length}],stopReason:"stop"}}}};
 const run=createGatewaySummarizer({gateway,modelId:x.model,maxTranscriptChars:x.cap});
 const out=await run({messages:[{role:"user",content:body}],reason:"auto",maxSummaryTokens:x.max,limits:new TokenBudget({contextWindow:x.window,maxOutputTokens:x.output})});
 assert.equal(seen.length,x.wantPages);assert.equal(out.summary,"summary"+x.wantPages);assert.equal(out.usage.total,2*x.wantPages);assert.ok(seen[0].includes(x.first));assert.ok(seen[1].includes("[上一段摘要] summary1"));assert.ok(seen.at(-1).includes(x.last));
});
test("M08 archive preserves original tool evidence, not thinking or inline image bytes",()=>{
 const dir=testPath("archive");mkdirSync(dir,{recursive:true});const ms=[{role:"assistant",content:[{type:"thinking",text:"do-not-archive"},{type:"tool_call",name:"read",args:{safe:1}}]},{role:"tool",toolCallId:"x",isError:true,content:[{type:"text",text:"evidence-".repeat(90)+"tail-marker"},{type:"image",data:"image-secret"}]}];const d=new Date("2026-01-01T00:00:00Z");const body=renderCompactionArchive({messages:ms,sessionId:"a",reason:"auto",createdAt:d});assert.ok(body.includes("tail-marker"));assert.ok(!body.includes("do-not-archive"));assert.ok(!body.includes("image-secret"));const p=writeCompactionArchive({workspaceRoot:dir,sessionId:"a",content:body,now:d});assert.equal(readText(path.join(dir,p),"utf8"),body);assert.notEqual(writeCompactionArchive({workspaceRoot:dir,sessionId:"a",content:"other",now:d}),p);const active=writeActiveWorkFile({workspaceRoot:dir,sessionId:"a",activeWork:"verify",createdAt:d});assert.ok(readText(path.join(dir,active),"utf8").includes("verify"));
 const old=[{role:"user",synthetic:true,content:"summary"}];const mem=applyResumeReminder(old,buildResumeReminder("verify",{archivePath:p}));assert.equal(old[0].content,"summary");assert.match(mem[0].content[1].text,/system-reminder/);
});
