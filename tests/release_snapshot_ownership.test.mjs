import './_helpers/env.mjs';
import { test } from 'node:test';
import assert from 'node:assert/strict';
import fs from 'node:fs';
import path from 'node:path';
import { Store } from '../src/store.js';
import { HarnessManager } from '../src/harness/manager.js';
import { TEST_TEMP_DIR, TEST_DB_DIR } from './_helpers/env.mjs';
import { ArtifactManager } from '../src/artifacts/manager.js';
import { HarnessSession } from '../src/harness/session.js';

test('independent snapshot preparations each own their bytes', () => {
  const root=fs.mkdtempSync(path.join(TEST_TEMP_DIR,'immutable-'));
  const manager=new ArtifactManager({store:{},root});
  const write=s=>manager.writeSnapshot({artifactId:'fixture',version:1,ext:'.txt',bytes:Buffer.from(s)});
  const one=write('original'); const two=write('secondary'); const three=write('original');
  assert.equal(new Set([one.rel,two.rel,three.rel]).size,3);
  manager.deleteSnapshotQuiet(two.abs);manager.deleteSnapshotQuiet(three.abs);
  assert.equal(fs.readFileSync(one.abs,'utf8'),'original');
});

test('restored review records retain their exact immutable-version binding', () => {
  for (const field of ['pending_review','accepted_review']) {
    const binding={turn_id:'saved-turn',artifact_id:'saved-artifact',version:2};
    const session=new HarnessSession({record:{session_id:'saved-session',state:'idle',settings:{workbench:{[field]:binding}}},messages:[],subruns:[],fileSpace:{}});
    assert.deepEqual(session.settings.workbench[field],binding);
    assert.notEqual(session.settings.workbench[field],binding);
  }
});

test('storage errors leave the live session, messages and user files available for retry', async t => {
  const store=new Store(path.join(TEST_DB_DIR,'delete-release.db'));
  const manager=new HarnessManager({store,engine:null});
  t.after(()=>{manager.dispose();store.close();});
  const s=manager.create({session_id:'owned-session',title:'fixture'});
  const file=await s.fileSpace.save({name:'notes.md',content:'retain me',actor:'user'});
  const verify=()=>{
    assert.equal(manager.get(s.session_id),s);assert.ok(store.getHarnessSession(s.session_id));
    assert.equal(s.fileSpace.read({fileId:file.file_id}).content,'retain me');
  };
  const art={materializeIndependentSnapshots(){throw Error('simulated snapshot I/O failure');}};
  assert.throws(()=>manager.delete(s.session_id,{artifactManager:art}),/simulated snapshot/);verify();
  const erase=store.deleteHarnessSession.bind(store);
  store.deleteHarnessSession=id=>{erase(id);throw Error('simulated transaction failure');};
  assert.throws(()=>manager.delete(s.session_id),/simulated transaction/);verify();
  store.deleteHarnessSession=erase;
  const done=manager.delete(s.session_id);assert.equal(done.ok,true);assert.equal(manager.get(s.session_id),null);
  assert.throws(()=>s.fileSpace.assertActive(),e=>e.code==="SESSION_CLOSED");
});
