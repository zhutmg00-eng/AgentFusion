import assert from 'node:assert/strict';
import test from 'node:test';
import { readFileSync } from 'node:fs';
import { selfTest, qaScript } from '../scripts/probe_installer_lifecycle.mjs';

const src = readFileSync(new URL('../scripts/installer/agentfusion.nsi',import.meta.url),'utf8').replaceAll('\r\n','\n');
const q = 'D:\\AgentFusionBuild\\go-migration-20270101-2222\\go-migration-installer-qa-A123Bc';
const token = 'a2'.repeat(16);
test('FS-only rehearsal: no real shell, registry, launch-after-setup or new unreviewed upstream instructions',()=>{
  selfTest(src);
  const s=qaScript(src,q,token);
  assert(!/HKCU|CreateShortcut|ExecShell|MUI_FINISHPAGE_RUN|LOCALAPPDATA/.test(s));
  assert(s.includes('WriteUninstaller "$INSTDIR\\Uninstall.exe"'));
  assert(s.includes('Call un.CheckPath') && s.includes('Call CheckPath'));
  const altered=src.replace('SetOverwrite on','SetOverwrite off');
  assert.throws(()=>qaScript(altered,q,token));
});
test('FS-only rehearsal: no arbitrary root, argument substitution or unbound duplicate gate',()=>{
  for(const r of ['D:\\AgentFusion',q+'\\sub','C:'+q.slice(2),q+'$0',q+'\\..\\outside'])
    assert.throws(()=>qaScript(src,r,token));
  assert.throws(()=>qaScript(src,q,''));
  const s=qaScript(src,q,token);
  assert.equal(s.match(/ReadEnvStr \$R9 "AF_INSTALL_FS_QA_TOKEN"/g).length,2);
  assert.equal(s.match(/IfFileExists ".*?\\armed" \+3/g).length,2);
  assert.equal(s.match(/IfSilent \+3/g).length,2);
});
