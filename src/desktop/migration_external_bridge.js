/**
 * Optional runtime for the Go migration pilot. Package alongside src/. Wait for
 * host initialization BEFORE importing adapter modules or spawning descendants.
 * stdin/stdout: NDJSON v1; all configuration and tools are host-selected.
 * No networking/discovery, browser, plugin or user DB is touched on startup.
 */
import readline from 'node:readline';
import path from 'node:path';
import fs from 'node:fs';
import { createHash } from 'node:crypto';
import { fileURLToPath } from 'node:url';
const wire = process.stdout.write.bind(process.stdout);
console.log=console.info=console.debug=()=>{};
const install=path.resolve(path.dirname(fileURLToPath(import.meta.url)),'../..');
const data=process.env.FUSION_DATA_ROOT;
const targets=new Map(), mcp=new Map();
let initialized=false,kind,session,browser,registry;
const sha=p=>createHash('sha256').update(fs.readFileSync(p)).digest('hex');
function inside(base,rel) {
 if(typeof rel!=='string'||!rel||path.isAbsolute(rel))throw Error('scope');
 const target=fs.realpathSync(path.resolve(base,rel)),root=fs.realpathSync(base),diff=path.relative(root,target);
 if(!diff||diff==='..'||diff.startsWith('..'+path.sep)||path.isAbsolute(diff))throw Error('scope');
 return target;
}
function safeId(s){return typeof s==='string'&&/^[\w.-]{1,160}$/.test(s)}
async function operate(m){
 if(m?.v!==1||typeof m.id!=='string'||!m.id||typeof m.session!=='string'||!m.args||Array.isArray(m.args)||typeof m.args!=='object')throw Error('protocol');
 if(!initialized){
  if(m.name!=='__init__'||!path.isAbsolute(data||'')||!['browser','mcp','plugin'].includes(m.args.kind)||!Array.isArray(m.args.targets))throw Error('init');
  kind=m.args.kind;session=m.session;
  for(const t of m.args.targets){if(t.kind!==kind||!safeId(t.name)||t.name.startsWith('__')||targets.has(t.name))throw Error('target');targets.set(t.name,t)}
  initialized=true;return {ready:true};
 }
 if(m.session!==session||!targets.has(m.name))throw Error('not authorized');
 const t=targets.get(m.name);
 if(kind==='browser'){
  if(!m.name.startsWith('browser_')||(t.tool&&t.tool!==m.name))throw Error('not authorized');
  if(!browser){const {BrowserManager,createBrowserTools}=await import('../automation/browser.js');const manager=new BrowserManager({artifactsRoot:path.join(data,'automation','artifacts')});const tools=createBrowserTools({manager,sessionKey:'go-'+createHash('sha256').update(session).digest('hex').slice(0,32),canUse:()=>true});browser={manager,tools}}
  const f=browser.tools.find(x=>x.name===m.name);if(!f)throw Error('not installed');return await f.execute(m.id,m.args)
 }
 if(kind==='mcp'){
  if(!safeId(t.server)||!safeId(t.tool))throw Error('bad trusted MCP registration');
  const script=inside(install,t.script);if(!['.js','.mjs','.cjs'].includes(path.extname(script))||sha(script)!==t.sha256)throw Error('unverified MCP script');
  const key=t.server+'|'+t.sha256;let cl=mcp.get(key);if(!cl){const {McpClient}=await import('../mcp/client.js');cl=new McpClient({name:t.server,config:{transport:'stdio',command:process.execPath,args:[script],cwd:path.dirname(script)}});mcp.set(key,cl);await cl.connect()}
  const res=await cl.callTool(t.tool,m.args);if(res.isError)throw Error('MCP failed');return res
 }
 if(!safeId(t.plugin)||!safeId(t.tool))throw Error('invalid plugin');
 const pluginRoot=path.join(data,'plugins');const entryDir=inside(pluginRoot,t.plugin);const manifest=inside(entryDir,fs.existsSync(path.join(entryDir,'fusion-plugin.json'))?'fusion-plugin.json':'plugin.json');if(sha(manifest)!==t.manifestHash)throw Error('unexpected plugin manifest');
 const raw=JSON.parse(fs.readFileSync(manifest,'utf8'));if(raw.id!==t.plugin||raw.enabled===false||!raw.entry||sha(inside(entryDir,raw.entry))!==t.sha256)throw Error('plugin mismatch');
 if(!registry){const {PluginRegistry}=await import('../plugins/registry.js');registry=new PluginRegistry({dataRoot:data,pluginsDir:pluginRoot});registry.discover()}
 registry.discover();const before=registry.getPluginSnapshot(t.plugin);if(!before?.enabled||!before.valid||fs.realpathSync(before.dir)!==entryDir)throw Error('plugin disabled');
 if(before.state!=='active'){const active=await registry.activate(t.plugin,{autoConnectMcp:false});if(!active.ok)throw Error('plugin failed')}
 const f=registry.getCustomTools({allowedPlugins:[t.plugin]}).find(x=>x.name===t.tool);
 if(!f)throw Error('unknown plugin tool');return await f.execute(m.id,m.args)
}
try{
 const lines=readline.createInterface({input:process.stdin,crlfDelay:Infinity});
 for await(const line of lines){let m;try{if(Buffer.byteLength(line)>2**21)break;m=JSON.parse(line);const value=await operate(m);const packet=JSON.stringify({v:1,id:m.id,ok:true,result:value??null});if(Buffer.byteLength(packet)>4*1024*1024-1)throw Error('oversized');wire(packet+'\n')}catch{wire(JSON.stringify({v:1,id:typeof m?.id==='string'?m.id:'',ok:false,code:'external_failed'})+'\n')}}
}finally{
 try{await browser?.manager.killAll()}catch{}
 await Promise.allSettled([...mcp.values()].map(c=>c.close()));try{await registry?.dispose()}catch{}
}
