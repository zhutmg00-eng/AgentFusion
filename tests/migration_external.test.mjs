import './_helpers/env.mjs';
import {TEST_DATA_ROOT} from './_helpers/env.mjs';
import {test} from 'node:test';
import assert from 'node:assert/strict';
import fs from 'node:fs';
import path from 'node:path';
import {fileURLToPath} from 'node:url';
import {BrowserManager,createBrowserTools} from '../src/automation/browser.js';
import {McpClient} from '../src/mcp/client.js';
import {PluginRegistry} from '../src/plugins/registry.js';
const fixture=n=>fileURLToPath(new URL('../native/internal/kernel/external/testdata/'+n,import.meta.url));
test('M16 browser native JS baseline: listing and closing unused session launch no browser; denied writes never reach driver',async()=>{
 let invoked=0,allowed=false;const manager=new BrowserManager({artifactsRoot:path.join(TEST_DATA_ROOT,'browser'),execImpl:async()=>{invoked++;throw Error('unexpected launch')}});
 const tools=createBrowserTools({manager,sessionKey:'m16-idle',canUse:()=>allowed});
 assert.equal(invoked,0);const close=tools.find(t=>t.name==='browser_close');await assert.rejects(close.execute('1',{}),/禁用|权限/);
 allowed=true;const result=await close.execute('2',{});assert.equal(result.details.closed,true);assert.equal(invoked,0);await manager.killAll();
});
test('M16 actual MCP client protocol against fixed local child',async()=>{
 const c=new McpClient({name:'fixture',config:{transport:'stdio',command:process.execPath,args:[fixture('tiny-mcp.mjs')]}});try{
 assert.equal(c.isConnected,false);await c.connect();const list=await c.listTools();assert.equal(list[0].name,'echo');const res=await c.callTool('echo',{text:'合成'});assert.equal(res.content[0].text,'合成');assert.equal(res.structuredContent.calls,1);
 }finally{await c.close()}
});
test('M16 plugin is discovered separately from activation, selects permitted read-only tool',async()=>{
 const root=path.join(TEST_DATA_ROOT,'plugin-scope');const dir=path.join(root,'plugins','migrationtest');fs.mkdirSync(dir,{recursive:true});fs.copyFileSync(fixture('plugin.mjs'),path.join(dir,'fixture.mjs'));fs.copyFileSync(fixture('plugin.json'),path.join(dir,'fusion-plugin.json'));
 const m=new PluginRegistry({dataRoot:root,pluginsDir:path.join(root,'plugins')});try{
 m.discover();assert.equal(m.getCustomTools().length,0);const a=await m.activate('migrationtest');assert.equal(a.ok,true);assert.equal(m.getCustomTools({allowedPlugins:[]}).length,0);const [t]=m.getCustomTools({allowedPlugins:['migrationtest'],readOnly:true});assert.equal(t.name,'plugin__migrationtest__echo');assert.equal((await t.execute('x',{text:'ok'})).content[0].text,'ok');
 }finally{await m.dispose()}
});
