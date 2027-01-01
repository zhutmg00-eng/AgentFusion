import './_helpers/env.mjs';
import { TEST_DATA_ROOT } from './_helpers/env.mjs';
import { test } from 'node:test';
import assert from 'node:assert/strict';
import fs from 'node:fs';
import path from 'node:path';
import { fileURLToPath } from 'node:url';
import { spawnSync } from 'node:child_process';
const base=new URL('../native/internal/kernel/persistence/',import.meta.url);
test('M14 Go and Node share the business, session, task and mission table definitions',()=>{
 for(const [go,js] of [['business','store.js'],['session','kernel/session/store.js'],['task','kernel/task/store.js'],['mission','kernel/mission/store.js']]){
 const source=fs.readFileSync(new URL('../src/'+js,import.meta.url),'utf8').replaceAll('\r\n','\n');
 const m=/const SCHEMA = `([\s\S]*?)`;/.exec(source);assert.ok(m,js);
 assert.equal(fs.readFileSync(new URL(go+'.sql',base),'utf8').replaceAll('\r\n','\n'),m[1],go);
 }
});
test('M14 baseline Node branch, batch rollback and artifact commit cases',()=>{
 const root=fs.mkdtempSync(path.join(TEST_DATA_ROOT,'node-vectors-'));
 const c=spawnSync(process.execPath,[fileURLToPath(new URL('testdata/fixture.mjs',base)),'node-oracle',root],{encoding:'utf8'});
 assert.equal(c.status,0,c.stderr);assert.ok(fs.statSync(path.join(root,'kernel.db')).size>0);
});
