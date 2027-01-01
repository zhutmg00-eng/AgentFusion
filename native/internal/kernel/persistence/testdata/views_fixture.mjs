// Materialize only synthetic records through the actual Node Store. Optionally
// supply an independently checked-out historical source root for a version probe.
import path from 'node:path';import fs from 'node:fs';import crypto from 'node:crypto';import {fileURLToPath,pathToFileURL} from 'node:url';import{backup}from'node:sqlite';
const root=process.argv[2],source=process.argv[3]||fileURLToPath(new URL('../../../../../',import.meta.url));
if(!root||!path.isAbsolute(root)||!path.isAbsolute(source))throw Error('absolute test fixture/source directories required');
process.env.FUSION_DATA_ROOT=path.join(root,'synthetic-host');fs.mkdirSync(root,{recursive:true});
const mod=p=>import(pathToFileURL(path.join(source,p)).href);
const{Store}=await mod('src/store.js'),{HarnessManager}=await mod('src/harness/manager.js'),{createApproval}=await mod('src/approval.js');const store=new Store(path.join(root,'materialize.db'));
const fixtureTime='2027-01-01T00:00:00.000Z';const projectDir=path.join(root,'workspace');fs.mkdirSync(projectDir,{recursive:true});store.createProject({id:'p',name:'测试项目',root_path:projectDir,description:'synthetic'});const approval=createApproval({store});approval.setMode('ask',{scopeKey:'alpha',by:'fixture'});
const binding={artifact_id:'doc',file_id:'f',title:'报告.md',version:2,turn_id:'turn2'};
const inputs=[{sid:'alpha',project:'p',state:'ready',preset:'collaborate',settings:{plan_mode:true,goal_mode:true,allow_browser:false,allow_computer:false,read_only:'session',task_file_write:false,workbench:{pending_review:binding}}},{sid:'beta',project:null,state:'accepted',preset:'review',settings:{plan_mode:true,goal_mode:true,workbench:{approved_plan:binding,accepted_review:binding}}},{sid:'crashed',project:'p',state:'running',preset:'collaborate',settings:{read_only:'turn',workbench:{}}}];
for(const row of inputs){const id=row.sid;store.upsertHarnessSession({session_id:id,title:id,preset:row.preset,status:'active',state:row.state,model:'test-only',project_id:row.project,settings:row.settings,created_at:fixtureTime,updated_at:fixtureTime});
 for(let i=0;i<5;i++)store.appendHarnessMessage(id,{speaker:i%2?'assistant':'user',content:id+' 合成 '+i,kind:'message',meta:{n:i,scope:id},ts:fixtureTime});
 store.upsertHarnessFile(id,{file_id:'input',path:'inputs/source.txt',tags:['input'],updated_at:fixtureTime});store.upsertHarnessFile(id,{file_id:'f',path:'报告.md',description:'输出',tags:['deliverable'],updated_at:fixtureTime});
 store.upsertHarnessSubrun(id,{run_id:'child',agent:'reviewer',task:'fixed',status:'done',result:'verified',usage:{input:4},events:[{type:'ended'}],created_at:fixtureTime,updated_at:fixtureTime});if(typeof store.saveHarnessGoalChecklist==='function')store.saveHarnessGoalChecklist(id,{plan_artifact_id:'doc',plan_version:2,workspace_revision:1,criteria:[{id:'proof',status:'pending'}],updated_at:21});
}
const bytesDir=path.join(root,'snapshots','doc');fs.mkdirSync(bytesDir,{recursive:true});for(let version=1;version<=2;version++){
 const bytes=Buffer.from('真实 Node 版本 '+version);const rel='doc/v'+version+'.md';fs.writeFileSync(path.join(root,'snapshots',rel),bytes);
 store.commitArtifactDelivery({artifact:{artifact_id:'doc',project_id:'p',session_id:'alpha',file_id:'f',path:'报告.md',title:'报告',source:'agent',description:'示例'},version:{version,storage_path:rel,path:'报告.md',file_id:'f',content_hash:crypto.createHash('sha256').update(bytes).digest('hex'),size:bytes.length,note:'第'+version+'版',turn_id:'turn'+version,message_seq:version},eventKey:'ev'+version,expectedVersion:version-1});
}
const views={};for(const row of inputs){const id=row.sid;const heads=store.listArtifacts({projectId:row.project,sessionId:id,includeRemoved:true});views[id]={session:store.getHarnessSession(id),project:row.project?store.getProject(row.project):null,goal:store.getHarnessGoalChecklist?.(id)??null,messages:store.listHarnessMessages(id,{limit:3}),files:store.listHarnessFiles(id),subruns:store.listHarnessSubruns(id),artifacts:heads,versions:Object.fromEntries(heads.map(a=>[a.artifact_id,store.listArtifactVersions(a.artifact_id)])),approval_mode:approval.getMode(id)}}
await backup(store.db,path.join(root,'reference.db'));
const manager=new HarnessManager({store});await manager.restore();
for(const row of inputs){const ses=manager.get(row.sid);if(!ses)throw Error('Node restore missing session');const s=ses.summary();views[row.sid].reopened={};for(const k of ['session_id','state','plan_mode','goal_mode','read_only','pending_review','accepted_review','plan_pending'])views[row.sid].reopened[k]=s[k]??null;views[row.sid].reopened.approved_plan=ses.settings.workbench?.approved_plan??null}
fs.writeFileSync(path.join(root,'expected.json'),JSON.stringify(views));manager.dispose();store.close();
