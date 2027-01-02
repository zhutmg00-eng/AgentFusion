"""Finite smoke: launch the candidate portable EXE on a non-active Windows desktop. Only a fresh proof data root (or this fixture's own rollback root) and local model discovery are used."""
import ctypes as c, ctypes.wintypes as W, subprocess, time, json, sys, os, threading, hashlib
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
assert len(sys.argv)==5
exe, proof, data=map(lambda s:Path(s).resolve(),sys.argv[1:4]);mode=sys.argv[4]
native=mode in ('go','reopen')
dbfile=data/'data'/('go-pilot.db' if native else 'fusion.db')
assert exe.name=='AgentFusion.exe'
if native:assert not (exe.parent/'node').exists() and not (exe.parent/'node_modules').exists() and not (exe.parent/'src').exists()
else:assert mode in ('default','rollback') and (exe.parent/'build-info.json').is_file() and (exe.parent/'node/node.exe').is_file()
assert proof.is_dir() and proof.drive.lower()=='d:' and data.parent==proof and data.name.startswith('session-execution-window-')
mark=proof/(data.name+'.owns-fixture')
if mode in ('default','go'):
 assert not data.exists() and not mark.exists()
 with mark.open('x',encoding='utf8') as f:f.write(str(data))
else:assert mark.read_text(encoding='utf8')==str(data) and dbfile.is_file()
model_calls=[]
class Mock(BaseHTTPRequestHandler):
 def log_message(self,*x): pass
 def do_GET(self):
  model_calls.append(['GET',self.path])
  if self.path!='/v1/models': self.send_error(404);return
  raw=b'{"data":[{"id":"pilot-chat"}]}'
  self.send_response(200);self.send_header('X-AgentFusion-Pilot-Fixture','1');self.send_header('Content-Length',str(len(raw)));self.end_headers();self.wfile.write(raw)
 def do_POST(self):
  model_calls.append(['POST',self.path]);self.send_error(400)
srv=ThreadingHTTPServer(('127.0.0.1',0),Mock);threading.Thread(target=srv.serve_forever,daemon=True).start()
u=c.WinDLL('user32',use_last_error=True);k=c.WinDLL('kernel32',use_last_error=True)
class SI(c.Structure):
 _fields_=[('cb',W.DWORD),('lpReserved',W.LPWSTR),('lpDesktop',W.LPWSTR),('lpTitle',W.LPWSTR),('dwX',W.DWORD),('dwY',W.DWORD),('dwXSize',W.DWORD),('dwYSize',W.DWORD),('dwXCountChars',W.DWORD),('dwYCountChars',W.DWORD),('dwFillAttribute',W.DWORD),('dwFlags',W.DWORD),('wShowWindow',W.WORD),('cbReserved2',W.WORD),('lpReserved2',c.c_void_p),('hStdInput',W.HANDLE),('hStdOutput',W.HANDLE),('hStdError',W.HANDLE)]
class PI(c.Structure):
 _fields_=[('hProcess',W.HANDLE),('hThread',W.HANDLE),('pid',W.DWORD),('tid',W.DWORD)]
class PE(c.Structure):
 _fields_=[('size',W.DWORD),('usage',W.DWORD),('pid',W.DWORD),('heap',c.c_size_t),('module',W.DWORD),('threads',W.DWORD),('parent',W.DWORD),('priority',W.LONG),('flags',W.DWORD),('name',W.WCHAR*260)]
def proto(lib,name,ret,*params):
 f=getattr(lib,name);f.argtypes=params;f.restype=ret;return f
snap=proto(k,'CreateToolhelp32Snapshot',W.HANDLE,W.DWORD,W.DWORD)
first=proto(k,'Process32FirstW',W.BOOL,W.HANDLE,c.POINTER(PE));nxt=proto(k,'Process32NextW',W.BOOL,W.HANDLE,c.POINTER(PE))
close=proto(k,'CloseHandle',W.BOOL,W.HANDLE)
def existing_app():
 h=snap(2,0);e=PE();e.size=c.sizeof(PE);ok=first(h,c.byref(e));busy=False
 try:
  while ok:
   name=e.name.lower()
   if name.startswith('agentfusion') and name.endswith('.exe') and not name.endswith('.test.exe'):busy=True;break
   ok=nxt(h,c.byref(e))
 finally:close(h)
 return busy
if existing_app():srv.shutdown();srv.server_close();raise RuntimeError('An AgentFusion application is already running; not touching an existing window.')
def children(parent):
 h=snap(2,0);e=PE();e.size=c.sizeof(PE);out={};ok=first(h,c.byref(e))
 while ok:
  out[e.pid]=(e.parent,e.name);ok=nxt(h,c.byref(e))
 close(h);by={parent};names={}
 while True:
  add={pid:n for pid,(pp,n) in out.items() if pp in by and pid not in by}
  if not add:break
  names.update(add);by.update(add)
 return names
deskname='AgentFusionGoPilotAcceptance'+str(os.getpid())
desk=proto(u,'CreateDesktopW',W.HANDLE,W.LPCWSTR,W.LPCWSTR,c.c_void_p,W.DWORD,W.DWORD,c.c_void_p)(deskname,None,None,0,0x01ff,None)
if not desk:raise c.WinError(c.get_last_error())
si=SI();si.cb=c.sizeof(SI);si.lpDesktop=deskname;si.dwFlags=1;si.wShowWindow=0;pi=PI()
cmd=c.create_unicode_buffer(subprocess.list2cmdline([str(exe),'--packaged','--data-root',str(data)]+(['--session-compute=node'] if mode=='rollback' else [])))
spawn=proto(k,'CreateProcessW',W.BOOL,W.LPCWSTR,W.LPWSTR,c.c_void_p,c.c_void_p,W.BOOL,W.DWORD,c.c_void_p,W.LPCWSTR,c.POINTER(SI),c.POINTER(PI));wait=proto(k,'WaitForSingleObject',W.DWORD,W.HANDLE,W.DWORD)
cbtype=c.WINFUNCTYPE(W.BOOL,W.HWND,W.LPARAM);enum=proto(u,'EnumDesktopWindows',W.BOOL,W.HANDLE,cbtype,W.LPARAM)
owner=proto(u,'GetWindowThreadProcessId',W.DWORD,W.HWND,c.POINTER(W.DWORD));title=proto(u,'GetWindowTextW',c.c_int,W.HWND,W.LPWSTR,c.c_int)
post=proto(u,'PostMessageW',W.BOOL,W.HWND,W.UINT,W.WPARAM,W.LPARAM);end=proto(k,'TerminateProcess',W.BOOL,W.HANDLE,W.UINT);closedesk=proto(u,'CloseDesktop',W.BOOL,W.HANDLE)
profile=proof/'disposable-profile'
for item in ['Roaming','Local','Temp']: (profile/item).mkdir(parents=True,exist_ok=True)
env={k:v for k,v in os.environ.items() if k.upper() in ['SYSTEMROOT','WINDIR','COMSPEC','PROCESSOR_ARCHITECTURE','NUMBER_OF_PROCESSORS','OS','SYSTEMDRIVE']}
env.update({'PATH':('' if native else str(Path(os.environ['SystemRoot'])/'System32')),'TEMP':str(profile/'Temp'),'TMP':str(profile/'Temp'),'USERPROFILE':str(profile),'APPDATA':str(profile/'Roaming'),'LOCALAPPDATA':str(profile/'Local'),'FUSION_GATEWAY':'http://127.0.0.1:'+str(srv.server_port)+'/v1'})
block=c.create_unicode_buffer('\0'.join(k+'='+v for k,v in sorted(env.items(),key=lambda x:x[0].upper()))+'\0\0')
found={};nodes={};started=False;report={'desktop_switched':False,'empty_path':env['PATH']=='','mode':mode,'bundled_node_present':not native,'sha256':hashlib.sha256(exe.read_bytes()).hexdigest()}
try:
 if not spawn(str(exe),cmd,None,None,False,0x00000400,block,str(exe.parent),c.byref(si),c.byref(pi)):raise c.WinError(c.get_last_error())
 started=True
 @cbtype
 def visit(hwnd,lp):
  pid=W.DWORD();owner(hwnd,c.byref(pid))
  if pid.value==pi.pid:
   s=c.create_unicode_buffer(256);title(hwnd,s,256)
   if s.value==('AgentFusion Go' if native else 'AgentFusion'):found[hwnd]=s.value
  return True
 since=time.monotonic();until=since+35;steady=None;samples=0
 while time.monotonic()<until:
  if wait(pi.hProcess,0)==0:break
  enum(desk,visit,0);nodes.update(children(pi.pid));samples+=1
  if found and ((data/'data'/'go-events.db').is_file() and (data/'data'/'go-pilot-children.db').is_file() if native else any(n.lower()=='node.exe' for n in nodes.values())) and dbfile.is_file() and (data/'.agentfusion.lock').is_file():
   if steady is None:steady=time.monotonic()
   if time.monotonic()-steady>1.2:break
  time.sleep(.1)
 report.update(window=list(found.values()),host_pid=pi.pid,samples=samples,children_seen=sorted(set(nodes.values())),model_calls=model_calls,readiness_ms=int(1000*(steady-since)) if steady is not None else None,db_present=dbfile.is_file())
 if steady is None or any(r[0]=='POST' for r in model_calls):raise RuntimeError('No matching startup window, service, lock, or DB / unexpected model POST')
 if (native and nodes) or sum(n.lower()=='node.exe' for n in nodes.values())!=int(not native):raise RuntimeError('Incorrect number of Node business hosts')
 for hwnd in found:post(hwnd,0x10,0,0)
 report['graceful_exit']=wait(pi.hProcess,12000)==0
 if not report['graceful_exit']:raise RuntimeError('Own candidate did not close gracefully')
 time.sleep(.2);report['children_after_exit']=len(children(pi.pid));assert report['children_after_exit']==0
 import sqlite3
 with sqlite3.connect(dbfile.as_uri()+'?mode=ro',uri=True) as db:report['db_integrity']=db.execute('pragma integrity_check').fetchone()[0]
 assert report['db_integrity']=='ok'
finally:
 if started:
  if wait(pi.hProcess,0)!=0:end(pi.hProcess,1);wait(pi.hProcess,4000)
  close(pi.hThread);close(pi.hProcess)
 closedesk(desk);srv.shutdown();srv.server_close()
 (proof/('window-'+data.name+'-'+str(os.getpid())+'.json')).write_text(json.dumps(report,ensure_ascii=False,indent=2),encoding='utf8');print(json.dumps(report,ensure_ascii=False))
