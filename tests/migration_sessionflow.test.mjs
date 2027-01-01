import "./_helpers/env.mjs";
import {test} from "node:test";import assert from "node:assert/strict";import {readFileSync} from "node:fs";import {testPath} from "./_helpers/env.mjs";import {parseModeCommands} from "../src/harness/presets.js";import {HarnessManager} from "../src/harness/manager.js";import {Store} from "../src/store.js";import {EventBus} from "../src/events.js";
const f=JSON.parse(readFileSync(new URL("../native/internal/kernel/sessionflow/testdata/flow.json",import.meta.url)));
for(const [i,r] of f.modes.entries())test("M11 mode "+i,()=>assert.deepEqual(parseModeCommands(r.text),{text:r.plain,plan:r.plan,goal:r.goal}));
for(const [i,r] of f.ended.entries())test("M11 formal delivery decision "+i,()=>{const db=new Store(testPath("flow"+i+".db"));try{const m=new HarnessManager({store:db,events:new EventBus(db),engine:null});const s=m.create({session_id:"flow-"+i,preset:r.preset,settings:{plan_mode:r.plan,goal_mode:r.goal}});const art={artifact_id:"artifact",version:1,file_id:"file"};assert.equal(s._stateAfterTurn({userStopped:false,aborted:false,failed:false,turnDeliveries:[art],latestDelivery:art,userText:r.text}),r.result);assert.equal(s._stateAfterTurn({userStopped:true,failed:true}),"idle");assert.equal(s._stateAfterTurn({failed:true}),"attention")}finally{db.close()}});
test("M11 answer is single-use, not plan approval or goal acceptance",async()=>{const db=new Store(testPath("flowasks.db"));try{const m=new HarnessManager({store:db,events:new EventBus(db),engine:null});const s=m.create({session_id:"asks",preset:"plan",settings:{goal_mode:true}});const r=f.asks[0];const pending=s._handleAsk(r);const [a]=s.pendingAsksView();assert.deepEqual(a.options,r.expect);assert.equal(s.answerAsk(a.id,r.answer).answer,"yes");assert.deepEqual(await pending,{status:"answered",text:"yes"});assert.equal(s.answerAsk(a.id,"again"),null);assert.equal(s._planning(),true);assert.equal(s.summary().accepted_review,null);const wait=s._handleAsk({question:"next"});s._settleAsks("stop");assert.equal((await wait).status,"aborted")}finally{db.close()}});

import {mkdirSync} from "node:fs";
import {ArtifactManager} from "../src/artifacts/manager.js";
import {classifySessionFile,evaluateAdmission} from "../src/artifacts/rules.js";
const av=JSON.parse(readFileSync(new URL("../native/internal/kernel/sessionflow/testdata/approved_artifacts.json",import.meta.url)));
test("M11 Node immutable versions, draft separation, dashboard project scope",async()=>{
 const db=new Store(testPath("artifact-view.db"));const root=testPath("checked-project");mkdirSync(root,{recursive:true});
 try{const p=db.createProject({id:"pilot-project",name:"试用项目",root_path:root});const m=new HarnessManager({store:db,events:new EventBus(db),engine:null});const ss=m.create({session_id:"artifact-scope",preset:"collaborate",project_id:p.id});const a=new ArtifactManager({store:db});let id=null;let file=null;
 for(const [i,content] of av.versions.entries()){file=await ss.fileSpace.save({name:av.name,content,actor:"assistant"});const result=a.deliver({fileSpace:ss.fileSpace,fileId:file.file_id,action:"agent_marked",note:"fixture "+i});assert.equal(result.ok,true);id??=result.artifact.artifact_id;assert.equal(result.artifact.artifact_id,id);assert.equal(result.artifact.current_version,i+1)}
 await ss.fileSpace.save({name:av.name,content:av.draft,actor:"assistant"});
 for(const [i,content] of av.versions.entries())assert.equal(a.previewArtifact({artifactId:id,version:i+1}).bytes.toString("utf8"),content);
 assert.equal(a.homeView().groups[0].latest[0].artifact_id,id);assert.equal(a.projectView({projectId:p.id,q:"报告",limit:1,offset:0}).total,1);
 assert.equal(a.previewArtifact({artifactId:id,version:99}).ok,false)
 }finally{db.close()}
});
for(const [name,content] of av.excluded)test("M11 artifact admission reject "+name,()=>{
 const {kind,format}=classifySessionFile({path:name});assert.equal(evaluateAdmission({actor:"assistant",action:"agent_marked",kind,format,bytes:Buffer.from(content),projectId:"p",sessionFile:{file_id:"f"}}).ok,false)
});
