import {testPath} from "./_helpers/env.mjs";
import test from "node:test";
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import {MissionStore} from "../src/kernel/mission/store.js";
import {SprintHarness} from "../src/kernel/mission/sprint/harness.js";
import {createArtifactStore} from "../src/kernel/mission/sprint/artifacts.js";
const scripts=JSON.parse(fs.readFileSync(new URL("../native/internal/kernel/orchestration/testdata/sprints.json",import.meta.url)));
for (const c of scripts) test("M12 legacy SprintHarness / "+c.name, async t=>{
 const folder=testPath("M12-"+c.name);fs.mkdirSync(folder,{recursive:true});const store=new MissionStore({dbPath:path.join(folder,"kernel.db")});t.after(()=>store.close());
 const mission=store.getOrCreateAgentMission({threadId:"p",rootMessageId:"t",title:"fixture",objective:"quality gate"});const artifacts=createArtifactStore({dataRoot:folder});const dir=artifacts.missionDir(mission.id);const phases=[];let inf=0;
 const harness=new SprintHarness({store,artifacts,executeAgent:async q=>{
  phases.push(q.harnessRole);
  if(q.harnessRole==="planner"){fs.mkdirSync(dir,{recursive:true});fs.writeFileSync(path.join(dir,"sprints.json"),JSON.stringify(c.plan));return {success:true,result:"spec"}}
  if(q.harnessRole==="generator")return {success:!c.generatorFails,result:"written proof",error:c.generatorFails?"failed":null};
  const target=store.getSprintsByMissionId(mission.id).find(s=>s.id===q.sprintId);
  const dest=path.join(dir,"sprints","sprint-"+target.sprintNumber,"evaluation-"+q.attemptNumber+".json");fs.mkdirSync(path.dirname(dest),{recursive:true});fs.writeFileSync(dest,JSON.stringify(c.reports[inf++]));
  return {success:!c.evaluatorFails,result:"examined",error:c.evaluatorFails?"failed":null}
 }});const out=await harness.runMission({missionId:mission.id,userBrief:"sprint fixture",maxIterationsPerSprint:c.maxAttempts});
 assert.equal(out.success,c.pass,out.error);assert.deepEqual(phases,c.phases);assert.deepEqual(store.getSprintsByMissionId(mission.id).map(v=>v.status),c.states);
});
