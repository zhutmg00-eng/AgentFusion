// Opt-in M17 filesystem QA. Never execute the production installer on this host.
// Source drift is a hard failure; review new shell/registry/exec or path operations first.
import fs from 'node:fs';
import path from 'node:path';
import assert from 'node:assert/strict';
import { createHash, randomBytes } from 'node:crypto';
import { spawnSync } from 'node:child_process';
import { fileURLToPath } from 'node:url';

const here = fileURLToPath(import.meta.url);
const repo = path.resolve(path.dirname(here), '..');
const base = path.dirname(repo);
const digest = x => createHash('sha256').update(x).digest('hex');
const normalized = file => fs.readFileSync(file, 'utf8').replaceAll('\r\n','\n');
const templateHash = '6e800f6b0dd0e8493738944108635688b4b05dd0ef0088920f86bff9f232b7dd';
const builderHash = 'e2b8a7f0be3e909f491d19190a5ed16ca81d9b889e9dbd62a0329d6ca446e94a';
const zipHash = 'c7d27f780ddb6cffb4730138cd1591e841f4b7edb155856901cdf5f214394fa1';
const compiler = path.join(base,'build-tools','nsis-verified','nsis-3.11','makensis.exe');
const source = path.join(repo,'scripts','installer','agentfusion.nsi');
const builder = path.join(repo,'scripts','build_installer.mjs');
const iniSection = 'AgentFusionFSQA';
const product = 'AgentFusion Installer Check';

function once(s, rule, repl) {
  const matches = [...s.matchAll(new RegExp(rule.source,'gm'))];
  assert.equal(matches.length,1,'unreviewed transform: '+rule);
  const m = matches[0];
  return s.slice(0,m.index) + repl + s.slice(m.index+m[0].length);
}
function safeQaRoot(q) {
  assert.match(q,/^D:\\AgentFusionBuild\\go-migration-[0-9]{8}-[0-9]{4}\\go-migration-installer-qa-[A-Za-z0-9]{6}$/i);
}
export function qaScript(src, q, token) {
  safeQaRoot(q);
  assert.match(token,/^[a-f0-9]{32}$/);
  assert.equal(digest(src),templateHash,'Installer changed: review before rehearsal');
  const app=q+'\\app', data=q+'\\data', shell=q+'\\shell', ini=q+'\\status.ini';
  const stop = '  SetErrorLevel 37\n  Quit';
  const guard = prefix => [
    '  IfSilent +3',stop,
    '  ReadEnvStr $R9 "AF_INSTALL_FS_QA_TOKEN"', '  StrCmp $R9 "'+token+'" +3',stop,
    '  IfFileExists "'+q+'\\armed" +3',stop,
    '  StrCmp $INSTDIR "'+app+'" +3',stop,
    ...[q,app,data,shell,shell+'\\menu',shell+'\\desktop',ini].flatMap(p=>[
      '  Push "'+p+'"','  Call '+prefix+'CheckPath','  IfErrors 0 +3',stop
    ]),
  ].join('\n');
  // Remove the interactive pages, language picker and launch-after-setup code entirely.
  let s=src.replace(/^!include "(?:MUI2|nsDialogs)\.nsh"\n/gm,'')
    .replace(/^!define (?:MUI_[^\n]+|REGKEY [^\n]+)\n/gm,'')
    .replace(/^!insertmacro MUI_(?:UN)?PAGE_[^\n]*\n/gm,'')
    .replace(/^Page custom DataPage DataLeave\n/gm,'')
    .replace(/^!insertmacro MUI_LANGUAGE "([^"]+)"/gm,(_,lang)=>'LoadLanguageFile "${NSISDIR}\\Contrib\\Language files\\'+lang+'.nlf"');
  s=once(s,/^InstallDir "[^\n]+"/,'InstallDir "'+app+'"');
  s=once(s,/^Function DataPage\n[\s\S]*?^!macro ValidatePath PREFIX/,'!macro ValidatePath PREFIX');
  const init = [
    'Function .onInit',guard(''),
    '  ${IfNot} ${RunningX64}',stop,'  ${EndIf}',
    '  ReadINIStr $InstalledApp "'+ini+'" "'+iniSection+'" "InstallLocation"',
    '  StrCmp $InstalledApp "" +4','  StrCmp $InstalledApp "'+app+'" +3',stop,
    '  ReadINIStr $DataRoot "'+ini+'" "'+iniSection+'" "DataLocation"',
    '  StrCmp $DataRoot "" 0 +2','  StrCpy $DataRoot "'+data+'"',
    '  ${GetParameters} $Options','  ClearErrors',
    '  ${GetOptions} $Options "/DATADIR=" $3','  IfErrors +2','  StrCpy $DataRoot $3',
    // Only the fixed valid folder and a deliberately invalid, still-private nested path reach Validate.
    '  StrCmp $DataRoot "'+data+'" ok_data','  StrCmp $DataRoot "'+app+'\\overlap" ok_data',stop,
    '  ok_data:', '  ClearErrors','FunctionEnd'
  ].join('\n');
  s=once(s,/^Function \.onInit[\s\S]*?^FunctionEnd/,init);
  s=once(s,/^  SetShellVarContext current\n  ReadRegStr \$0 HKCU [^\n]+/,guard('un.')+'\n  ReadINIStr $0 "'+ini+'" "'+iniSection+'" "InstallLocation"');
  s=s.replace(/^  WriteReg(?:Str|DWORD) HKCU "\$\{REGKEY\}" (.+)$/gm,(_,kv)=>'  WriteINIStr "'+ini+'" "'+iniSection+'" '+kv);
  s=once(s,/^  DeleteRegKey HKCU [^\n]+/,'  DeleteINISec "'+ini+'" "'+iniSection+'"');
  s=s.replaceAll('$SMPROGRAMS',shell+'\\menu').replaceAll('$DESKTOP',shell+'\\desktop');
  // Exercise the optional desktop path as well. Mock shortcut records are plain INI, never shell objects.
  s=once(s,/^Section \/o "\$\(DesktopLabel\)" Desktop/,'Section "$(DesktopLabel)" Desktop');
  s=s.replace(/^  CreateShortcut ("[^"]+") ("[^"]+")$/gm,(_,dest,target)=>'  WriteINIStr '+dest+' "QA" "target" '+target);
  // Registered/fixed source and reviewed substitutions are the primary boundary; this rejects accidental leftovers.
  assert.doesNotMatch(s,/\b(?:HK[A-Z]+|(?:Read|Write|Delete|Enum)Reg\w*|CreateShortcut|Exec(?:Wait|Shell)?|SetShellVarContext|nsDialogs|MUI_|REGKEY)\b|\$(?:DESKTOP|SMPROGRAMS|LOCALAPPDATA|APPDATA|PROGRAMFILES)|(?:FileOpen|Delete) "\\\\|RMDir \/r\b/i);
  assert.equal((s.match(/WriteINIStr /g)||[]).length,10);
  for (const block of [/^Function Validate\n[\s\S]*?^FunctionEnd/m,/^!macro ValidatePath PREFIX[\s\S]*?^!macroend/m]) {
    assert.equal(s.match(block)?.[0],src.match(block)?.[0]);
  }
  for (const x of ['!include "${PREFLIGHT}"','File /r "${PAYLOAD}\\*"','!include "${CLEANUP}"','WriteUninstaller "$INSTDIR\\Uninstall.exe"']) assert(s.includes(x));
  return s;
}

function inside(q,p) {
  const rel=path.relative(q,p);
  assert(!path.isAbsolute(rel) && rel!=='..' && !rel.startsWith('..'+path.sep),'outside private root: '+p);
}
function existingChain(p) {
  for(let cur=p;;cur=path.dirname(cur)) {
    if(fs.existsSync(cur)) {
      assert(!fs.lstatSync(cur).isSymbolicLink(),'unexpected reparse point: '+cur);
      assert.equal(fs.realpathSync.native(cur).toLowerCase(),path.resolve(cur).toLowerCase(),'nonphysical path: '+cur);
    }
    if(cur===path.dirname(cur)) break;
  }
}
function scan(dir, portable=false) {
  const files=[],dirs=[];
  function walk(d,sub) {
    for(const x of fs.readdirSync(d,{withFileTypes:true}).sort((a,b)=>a.name.localeCompare(b.name))) {
      assert(!/[\x00-\x1f:"$*?<>|/\\]/.test(x.name) && !/[. ]$/.test(x.name),'unexpected name: '+x.name);
      const r=path.join(sub,x.name),f=path.join(d,x.name);
      assert(!x.isSymbolicLink(),'untrusted link: '+f);
      const st=fs.lstatSync(f);
      if(x.isDirectory()) { dirs.push(r);walk(f,r); }
      else {
        assert(st.isFile() && st.nlink===1,'not a single-link ordinary file: '+f);
        if(portable)assert(!/(^|[\\/])(?:\.env(?:\.|$)|agentfusion-data-root\.txt$|Uninstall\.exe$|[^\\/]+\.db$)/i.test(r));
        files.push(r);
      }
    }
  }
  existingChain(dir);walk(dir,'');return {files,dirs};
}
function sum(file){return digest(fs.readFileSync(file));}
function treeHash(d,manifest) {
  return digest([...manifest.files].sort().map(f=>f.replaceAll('\\','/')+'\t'+sum(path.join(d,f))).join('\n'));
}
function readIni(f) {
  const buf=fs.readFileSync(f);
  let s=buf[0]===255 && buf[1]===254 ? buf.subarray(2).toString('utf16le') : buf.toString('utf8');
  const groups={};let g={};
  for (const line of s.replace(/^\uFEFF/,'').split(/\r?\n/)) {
    const sec=line.match(/^\[([^\]]+)\]$/);
    if(sec)g=groups[sec[1]]={};
    else if(line.includes('=')){const i=line.indexOf('=');g[line.slice(0,i)]=line.slice(i+1);}
  }
  return groups;
}

function checkIncludes(dist,manifest) {
  const found=fs.readdirSync(dist).filter(x=>x.startsWith('.installer-'));
  assert.equal(found.length,1);
  const scratch=path.join(dist,found[0]);
  const dirs=[...manifest.dirs].reverse();
  const check=(prefix)=>['',...dirs].map(r=>'Push "$INSTDIR\\'+r+'"\nCall '+prefix+'CheckPath\nIfErrors 0 +3\nSetErrorLevel 1\nQuit').join('\n')+'\n';
  const del=(cmd,r)=>cmd+' "$INSTDIR\\'+r+'"';
  const clean=manifest.files.map(r=>del('Delete',r)).concat(dirs.map(r=>del('RMDir',r))).join('\n')+'\n';
  assert.equal(normalized(path.join(scratch,'preflight.nsh')),'\uFEFF'+check(''));
  assert.equal(normalized(path.join(scratch,'uninstall-files.nsh')),'\uFEFF'+check('un.')+clean);
}
function rehearse() {
  assert.equal(process.platform,'win32');
  assert.match(repo,/^D:\\AgentFusionBuild\\go-migration-\d{8}-\d{4}\\work$/i,'only run in the isolated versioned candidate');
  existingChain(repo);
  assert.equal(digest(normalized(builder)),builderHash,'builder changed; review first');
  const src=normalized(source);assert.equal(digest(src),templateHash);
  existingChain(compiler);
  assert.equal(sum(compiler),'f497e92deb9f179f7b8f7553fcb3bd04f511bb2949e5e4a2aee80a10f7b20431');
  assert.equal(sum(path.join(base,'build-tools','nsis-3.11-from-package.zip')),zipHash);
  const payload=path.join(repo,'dist','AgentFusion-win64'), manifest=scan(payload,true);
  const origHash=treeHash(payload,manifest);
  const cfg=JSON.parse(normalized(path.join(repo,'package.json')));
  assert.equal(JSON.parse(normalized(path.join(payload,'package.json'))).version,cfg.version);
  assert.match(cfg.version,/^[0-9]+\.[0-9]+\.[0-9]+(?:[-.][A-Za-z0-9.-]+)?$/);
  const q=fs.mkdtempSync(path.join(base,'go-migration-installer-qa-'));
  safeQaRoot(q);existingChain(q);console.log('Private FS-QA root:',q);
  const token=randomBytes(16).toString('hex');
  const out=(...segs)=>{const p=path.join(q,...segs);inside(q,p);return p;};
  const mk=(...d)=>fs.mkdirSync(out(...d),{recursive:true});
  const put=(f,v)=>fs.writeFileSync(out(f),v,{flag:'wx'});
  const rm=(f)=>fs.unlinkSync(out(f));
  for (const f of ['tmp','home','home/Roaming','home/Local','shell/menu','shell/desktop','data','other'])mk(f);
  const app=out('app'),data=out('data'),ini=out('status.ini');
  const menu=out('shell','menu',product,product+'.lnk'), desktop=out('shell','desktop',product+'.lnk');
  const env={SystemRoot:process.env.SystemRoot,WINDIR:process.env.SystemRoot,
    OS:'Windows_NT',TEMP:out('tmp'),TMP:out('tmp'),APPDATA:out('home','Roaming'),
    LOCALAPPDATA:out('home','Local'),USERPROFILE:out('home'),PATH:path.dirname(process.execPath),
    AF_MAKENSIS:compiler};
  const events=[];
  function run(exe,args,expect,extra={},cwd=q) {
    const result=spawnSync(exe,args,{cwd,env:{...env,...extra},shell:false,windowsHide:true,encoding:'utf8',timeout:180000,maxBuffer:4<<20});
    if(result.error)throw result.error;
    const log=(result.stdout||'')+(result.stderr||'');
    if(result.status!==expect)throw Error(path.basename(exe)+' expected '+expect+' got '+result.status+': '+log.slice(-4000));
    return log;
  }
  function stage(name,legacy) {
    const stageRoot=out(name), ver=legacy?'0.0.0-fsqa':cfg.version;
    const folder=f=>path.join(stageRoot,f);
    mk(name,'scripts','installer');mk(name,'dist','AgentFusion-win64');
    fs.copyFileSync(builder,folder('scripts/build_installer.mjs'),fs.constants.COPYFILE_EXCL);
    fs.writeFileSync(folder('scripts/installer/agentfusion.nsi'),qaScript(src,q,token),{flag:'wx'});
    fs.copyFileSync(path.join(repo,'scripts','installer','icon.ico'),folder('scripts/installer/icon.ico'),fs.constants.COPYFILE_EXCL);
    fs.writeFileSync(folder('package.json'),JSON.stringify({...cfg,version:ver}),{flag:'wx'});
    const dest=folder('dist/AgentFusion-win64');
    if(legacy) {
      for(const f of ['AgentFusion.exe','node/node.exe','src/desktop/entry.js']) {
        fs.mkdirSync(path.dirname(path.join(dest,f)),{recursive:true});
        fs.copyFileSync(path.join(payload,f),path.join(dest,f),fs.constants.COPYFILE_EXCL);
      }
      fs.writeFileSync(path.join(dest,'package.json'),JSON.stringify({name:'agent-fusion',version:ver}));
      fs.writeFileSync(path.join(dest,'LICENSE'),'synthetic older text for upgrade; not a historical release\n');
    } else {
      for(const d of manifest.dirs)fs.mkdirSync(path.join(dest,d),{recursive:true});
      for(const f of manifest.files)fs.copyFileSync(path.join(payload,f),path.join(dest,f),fs.constants.COPYFILE_EXCL);
    }
    const members=scan(dest,true),before=treeHash(dest,members);
    if(!legacy)assert.equal(before,origHash);
    const log=run(process.execPath,[folder('scripts/build_installer.mjs'),'--fast','--skip-portable','--qa'],0,{},stageRoot);
    fs.writeFileSync(folder('qa-build.log'),log);
    checkIncludes(folder('dist'),members);
    const exe=folder('dist/'+[product.replaceAll(' ','-'),ver,'win-x64-setup.exe'].join('-'));
    assert(fs.statSync(exe).size>0);
    return {exe,id:sum(exe),files:members.files,dirs:members.dirs,payload:dest,version:ver,tree:before};
  }
  const publicEvidence={scenario:'filesystem-only, private INI and private mock shell, silent NSIS',setupTemplate:templateHash,builder:builderHash,compilerArchive:zipHash,root:q,checks:events};
  function checkpoint(msg){events.push(msg);console.log('PASS',msg);}
  const stableFiles=[
    ['data/keep.txt','workspace-data'],['other/keep.txt','outside-app-and-data'],
    ['shell/menu/sibling.txt','unknown menu item'],['shell/desktop/sibling.txt','unknown desktop item']
  ];
  for(const [f,value] of stableFiles)put(f,value);
  function kept(){for(const [f,v] of stableFiles)assert.equal(fs.readFileSync(out(f),'utf8'),v);}
  const auth={AF_INSTALL_FS_QA_TOKEN:token};
  function invoke(stage,args,code,withToken=true){
    // Tree is created exclusively for this run; never follow junctions, symlinks or hard links. No concurrent writers assumed.
    scan(q);assert.equal(sum(stage.exe),stage.id);run(stage.exe,args,code,withToken?auth:{});kept();
  }
  function checked(stage) {
    const current=scan(app);
    const expected=stage.files.map(f=>f.replaceAll('/','\\'));
    assert(expected.every(f=>current.files.includes(f)));
    for(const f of expected)assert.equal(sum(path.join(app,f)),sum(path.join(stage.payload,f)),f);
    const receipt=fs.readFileSync(path.join(app,'agentfusion-data-root.txt'));
    assert.equal(receipt.toString('utf16le'),'\uFEFF'+data+'\r\n');
    const keys=readIni(ini)[iniSection];
    assert.equal(keys.InstallLocation,app);assert.equal(keys.DataLocation,data);assert.equal(keys.DisplayVersion,stage.version);
    assert.equal(keys.DisplayName,product);assert.equal(keys.NoModify,'1');assert.equal(keys.NoRepair,'1');
    assert.equal(readIni(menu).QA.target,path.join(app,'AgentFusion.exe'));
    assert.equal(readIni(desktop).QA.target,path.join(app,'AgentFusion.exe'));
  }
  try{
    const prior=stage('v0',true),now=stage('v1',false);
    Object.assign(publicEvidence,{version:now.version,files:now.files.length,directories:now.dirs.length,payloadTreeSha256:origHash,
      desktopExeSha256:sum(path.join(payload,'AgentFusion.exe')),qaFreshExeSha256:prior.id,qaUpdateExeSha256:now.id});
    checkpoint('unchanged builder; exact cleanup/preflight include lists; both private QA executables compiled');
    put('armed','Only while this probe is running.\n');
    invoke(prior,['/S'],37,false);assert(!fs.existsSync(app));assert(!fs.existsSync(ini));
    checkpoint('missing per-run token refused before install');
    invoke(prior,['/S','/D='+out('other')],37);assert(!fs.existsSync(app));assert(!fs.existsSync(ini));
    invoke(prior,['/S','/DATADIR='+out('other')],37);assert(!fs.existsSync(ini));
    checkpoint('non-approved install and data destinations refused; foreign sentinel intact');
    invoke(prior,['/S','/DATADIR='+path.join(app,'overlap')],1);assert(!fs.existsSync(app));assert(!fs.existsSync(ini));
    mk('app');put('app/reject.txt','unknown occupant');
    invoke(prior,['/S'],1);assert.equal(fs.readFileSync(out('app','reject.txt'),'utf8'),'unknown occupant');assert(!fs.existsSync(ini));
    rm('app/reject.txt');fs.rmdirSync(app);
    checkpoint('original Validate rejects overlapping paths and occupied unregistered target');
    invoke(now,['/S'],0);checked(now);
    checkpoint('fresh actual candidate: every payload byte, registration, receipt and both private shell records verified');
    const firstUn={exe:out('fresh-uninstall-qa.exe'),id:sum(path.join(app,'Uninstall.exe'))};
    fs.copyFileSync(path.join(app,'Uninstall.exe'),firstUn.exe,fs.constants.COPYFILE_EXCL);
    invoke(firstUn,['/S','_?='+app],0);
    assert(!fs.existsSync(app));assert(!fs.existsSync(menu) && !fs.existsSync(desktop));
    assert(!fs.existsSync(ini) || !readIni(ini)[iniSection]);assert.deepEqual(scan(data).files,['keep.txt']);
    checkpoint('clean uninstall after genuinely fresh current install: program directory gone, workspace data kept');
    invoke(prior,['/S'],0);checked(prior);
    checkpoint('fresh synthetic older QA installation: all bytes, UTF-16 receipt, registration and both mock shell records');
    const unknown=[['app/owner.txt','not in package'],['app/src/desktop/owner.txt','not owned either']];
    for(const [f,v] of unknown)put(f,v);
    invoke(now,['/S'],0);checked(now);for(const [f,v] of unknown)assert.equal(fs.readFileSync(out(f),'utf8'),v);
    checkpoint('upgrade: every file of actual portable payload matches; new version and prior data/foreign files preserved');
    // Run a private byte-copy so the real cleanup can delete the installed uninstaller; _?= disables NSIS self-copy.
    const un={exe:out('uninstall-qa.exe'),id:sum(path.join(app,'Uninstall.exe'))};
    fs.copyFileSync(path.join(app,'Uninstall.exe'),un.exe,fs.constants.COPYFILE_EXCL);
    invoke(un,['/S','_?='+out('other')],37);checked(now);
    const old=fs.readFileSync(ini);
    fs.writeFileSync(ini,'['+iniSection+']\r\nInstallLocation='+out('other')+'\r\n');
    try{invoke(un,['/S','_?='+app],1);assert(fs.existsSync(path.join(app,'AgentFusion.exe')));}
    finally{fs.writeFileSync(ini,old);}
    checkpoint('uninstaller rejects unexpected directory and mismatched private registration');
    invoke(un,['/S','_?='+app],0);
    assert.deepEqual(scan(app).files.sort(),unknown.map(([f])=>path.relative(app,out(f))).sort());
    for(const [f,v] of unknown)assert.equal(fs.readFileSync(out(f),'utf8'),v);
    assert(!fs.existsSync(menu) && !fs.existsSync(desktop));
    assert(!fs.existsSync(ini) || !readIni(ini)[iniSection]);
    assert.deepEqual(scan(data).files,['keep.txt']);
    checkpoint('uninstall: manifest, receipt, uninstaller, registration and both mock shortcuts removed; unknown nested files and data untouched');
    assert.equal(treeHash(payload,scan(payload,true)),origHash);
    checkpoint('source portable payload byte-for-byte unchanged');
    fs.writeFileSync(out('report.json'),JSON.stringify({...publicEvidence,pass:true},null,2)+'\n',{flag:'wx'});
    console.log('REPORT',out('report.json'));
  } finally { if(fs.existsSync(out('armed')))rm('armed'); }
}
export function selfTest(src=normalized(source)) {
  const root='D:\\AgentFusionBuild\\go-migration-20270101-2222\\go-migration-installer-qa-aB1234';
  const token='01'.repeat(16);
  const out=qaScript(src,root,token);
  assert(out.includes('ReadEnvStr $R9 "AF_INSTALL_FS_QA_TOKEN"'));
  assert.throws(()=>qaScript(src,root+'\\..\\outside',token));
  assert.throws(()=>qaScript(src,root,token+'!'));
  assert.throws(()=>qaScript(src+'\n; unreviewed draft',root,token));
  assert.equal(digest(normalized(builder)),builderHash);
}
if(path.resolve(process.argv[1]||'')===here) {
  const args=process.argv.slice(2);
  if(args.length!==1 || !['--audit','--run'].includes(args[0]))throw Error('Use exactly --audit (static) or --run (isolated Windows); no path overrides.');
  selfTest();
  if(args[0]==='--run')rehearse();else console.log('PASS: source, builder, compiled-path and drift policy (static; installer not run)');
}
