// Synthetic migration oracle. Inputs are directories created by the test.
// No production account, provider, model HTTP, project or data root is used.
import fs from 'node:fs';
import path from 'node:path';
import crypto from 'node:crypto';
import { DatabaseSync } from 'node:sqlite';
const [mode, root] = process.argv.slice(2);
if (!root || !path.isAbsolute(root)) throw new Error('absolute test directory required');
process.env.FUSION_DATA_ROOT=path.join(root,'unused-config');
const {Store}=await import('../../../../../src/store.js');
const {SessionStore}=await import('../../../../../src/kernel/session/store.js');
const f=n=>path.join(root,n);
const legacy="CREATE TABLE artifacts(artifact_id TEXT PRIMARY KEY, project_id TEXT, session_id TEXT NOT NULL, file_id TEXT NOT NULL, path TEXT NOT NULL, title TEXT NOT NULL, type TEXT, status TEXT NOT NULL DEFAULT 'active', source TEXT, description TEXT, current_version INTEGER NOT NULL DEFAULT 1, version_count INTEGER NOT NULL DEFAULT 1, created_at TEXT NOT NULL, updated_at TEXT NOT NULL, last_delivered_at TEXT NOT NULL); INSERT INTO artifacts(artifact_id,project_id,session_id,file_id,path,title,created_at,updated_at,last_delivered_at) VALUES('retained','project','session','f1','s.md','保留','t','t','t')";
const input=JSON.parse(fs.readFileSync(new URL('./vectors.json',import.meta.url),'utf8'));
function initBusiness(file){const d=new DatabaseSync(file);d.exec(legacy);d.close()}
function summary(file){
 const d=new DatabaseSync(file,{readOnly:true});
 const tables=d.prepare("SELECT name FROM sqlite_master WHERE type='table' ORDER BY name").all().map(x=>x.name);
 const schema=tables.map(name=>({name,fields:d.prepare("SELECT name,type,\"notnull\" AS nn,dflt_value,pk FROM pragma_table_info(?) ORDER BY cid").all(name)}));
 const indexes=d.prepare("SELECT name,sql FROM sqlite_master WHERE type='index' AND sql IS NOT NULL ORDER BY name").all();
 const r=d.prepare("SELECT title,availability_state FROM artifacts WHERE artifact_id='retained'").get();d.close();return {schema,indexes,retained:r};
}
if(mode==='seed'||mode==='node-oracle'){
 fs.mkdirSync(root,{recursive:true});
 initBusiness(f('old.db'));initBusiness(f('node-new.db'));
 const b=new Store(f('node-new.db'));b.close();fs.writeFileSync(f('node-summary.json'),JSON.stringify(summary(f('node-new.db'))));
 const k=new SessionStore(f('kernel.db'));
 for(const s of input.sessions)k.createSession({id:s,cwd:'synthetic',metadata:{origin:'fixture'}});
 k.appendEntries('A',input.seed.map(m=>({entryId:m.id,kind:m.kind,payload:m.payload,createdAt:'fixed',...(m.parent!==undefined?{parentId:m.parent}:{})})));
 const oldLeaf=k.getSession('A').leafEntryId;
 let rejected=0;for(const items of [ [{entryId:'bad_part',kind:'message',payload:1},{entryId:oldLeaf,kind:'message',payload:2}], [{entryId:'foreign',parentId:'absent',kind:'message',payload:null}] ]){
   try{k.appendEntries('A',items)}catch{rejected++}
 }
 if(rejected!==2||k.getEntry('A','bad_part')||k.getSession('A').leafEntryId!==oldLeaf)throw Error('Node rollback oracle failed');
 for(const c of input.branches){
  const got=k.getBranch('A',c.leaf,{contextOnly:c.context}).map(e=>e.entryId);if(JSON.stringify(got)!==JSON.stringify(c.expected)) throw Error('Node branch mismatch '+c.leaf);
 }
 k.close();
 const d=new DatabaseSync(f('artifacts.db'));d.close();const ba=new Store(f('artifacts.db'));const {createMemory}=await import('../../../../../src/memory.js');const memory=createMemory({store:ba});memory.save({scope:'room',roomId:'A',content:'only synthetic migration recall alpha'});memory.save({scope:'room',roomId:'B',content:'other scope synthetic beta'});const bytes=Buffer.from('验收\n');
 const rel='one/v1.txt';fs.mkdirSync(f('files/one'),{recursive:true});fs.writeFileSync(f('files/'+rel),bytes);
 ba.commitArtifactDelivery({artifact:{artifact_id:'one',project_id:'pr',session_id:'A',file_id:'f1',path:'p.txt',title:'P'},version:{version:1,storage_path:rel,file_id:'f1',path:'p.txt',content_hash:crypto.createHash('sha256').update(bytes).digest('hex'),size:bytes.length},expectedVersion:0,eventKey:'delivery1'});ba.close();
}else if(mode==='go-summary'){process.stdout.write(JSON.stringify(summary(f('go-new.db'))));}
else if(mode==='readback'){
 const k=new SessionStore(f('kernel-copy.db'));const ids=k.getBranch('A').map(e=>e.entryId);const last=k.getEntry('A','go2');const bad=k.getEntry('A','partial');k.close();
 if(ids.at(-1)!=='go2'||last.payload.label!=='中文\u0000x'||bad)throw Error('Node readback disagrees with committed Go data');
}else if(mode==='hold-wal'){
 const d=new DatabaseSync(f('wal.db'));d.exec("PRAGMA journal_mode=WAL;PRAGMA wal_autocheckpoint=0; CREATE TABLE IF NOT EXISTS probe(k INTEGER PRIMARY KEY,v TEXT)");
 const q=d.prepare('INSERT INTO probe(k,v) VALUES(?,?)');d.exec('BEGIN IMMEDIATE');for(let i=0;i<200;i++)q.run(i,'committed');d.exec('COMMIT;BEGIN IMMEDIATE');q.run(201,'not committed');
 fs.writeFileSync(f('ready'),'ready');setInterval(()=>{},10000);
}else if(mode==='restored-readback'){
 const base=f('restored');const db=new Store(path.join(base,'data','fusion.db'));const a=db.getArtifact('two');if(a.current_version!==3 || a.version_count!==3||a.project_id!=='P'||!db.hasArtifactEvent('delivery1'))throw Error('business readback mismatch');
 for(let v=1;v<=3;v++){const ref=db.getArtifactVersion('two',v);const bytes=fs.readFileSync(path.join(base,'harness','artifacts',ref.storage_path));if(crypto.createHash('sha256').update(bytes).digest('hex')!==ref.content_hash)throw Error('Go snapshot no longer matches Node metadata')}
 const {createMemory}=await import('../../../../../src/memory.js');const mem=createMemory({store:db});const block=mem.contextBlock({scope:'room',roomId:'A'});if(!block.includes('recall alpha')||block.includes('synthetic beta'))throw Error('memory readback or scope mismatch');db.close();const k=new SessionStore(path.join(base,'data','kernel.db'));if(k.getBranch('A').at(-1).entryId!=='tail')throw Error('restored source branch mismatch');k.close();
}else{throw Error('unknown synthetic fixture mode')}
