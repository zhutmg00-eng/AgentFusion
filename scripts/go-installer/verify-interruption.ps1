# Real retail setup process, no in-product fault switch. Only kill the Process
# object started by this invocation, after observing the old EXE inside staging.
[CmdletBinding()]
param([Parameter(Mandatory)][string]$PreviousSetup,[Parameter(Mandatory)][string]$NewSetup,[Parameter(Mandatory)][string]$TestRoot)
$ErrorActionPreference='Stop'
if ($TestRoot -notmatch '^[D-Z]:[\\/]' -or (Test-Path -LiteralPath $TestRoot)) {throw 'New isolated non-C directory required.'}
$previous=(Resolve-Path -LiteralPath $PreviousSetup).Path
$next=(Resolve-Path -LiteralPath $NewSetup).Path
$pd=(Get-FileHash -LiteralPath $previous).Hash
$nd=(Get-FileHash -LiteralPath $next).Hash
if($pd -eq $nd){throw 'Two distinct setup files required'}
[IO.Directory]::CreateDirectory($TestRoot)|Out-Null
$target=Join-Path $TestRoot 'app'
$oldPath=$env:PATH
try{
 $env:PATH=''
 & $previous install -dir $target
 if($LASTEXITCODE -ne 0){throw 'Old install failed'}
 $app=Join-Path $target 'AgentFusion.exe'
 $prior=(Get-FileHash -LiteralPath $app).Hash
 $sample=Join-Path $target 'unmanaged-file.txt'
 [IO.File]::WriteAllText($sample,'Unmanaged content. Never a release target.')
 $sampleBefore=(Get-FileHash -LiteralPath $sample).Hash
 $backup=Join-Path $target '.agentfusion-go-install.pending\old-AgentFusion.exe'
 $p=Start-Process -FilePath $next -ArgumentList ('upgrade -dir "{0}"' -f $target) -PassThru -WindowStyle Hidden
 $timer=[Diagnostics.Stopwatch]::StartNew();$killed=$false
 try{
   while(-not $p.HasExited -and $timer.Elapsed.TotalSeconds -lt 60){
     if([IO.File]::Exists($backup)){
       $p.Kill();$killed=$true;break
     }
     [Threading.Thread]::Sleep(1)
   }
   if(!$p.WaitForExit(10000)){throw 'Setup did not exit'}
 }finally{if(!$p.HasExited){$p.Kill();$p.WaitForExit()};$p.Dispose()}
 if(!$killed -or !(Test-Path -LiteralPath $backup)){throw 'Did not observe a precommit crash; do not count this trial'}
 & $previous recover -dir $target 2>&1 | Out-Host
 if($LASTEXITCODE -eq 0){throw 'Wrong payload installer unexpectedly recovered'}
 & $next recover -dir $target
 if($LASTEXITCODE -ne 0){throw 'Recovery failed'}
 & $previous verify -dir $target
 if($LASTEXITCODE -ne 0 -or (Get-FileHash -LiteralPath $app).Hash -ne $prior){throw 'Wrong post-crash release'}
 & $next upgrade -dir $target
 if($LASTEXITCODE -ne 0){throw 'Retry failed'}
 & $next verify -dir $target
 if($LASTEXITCODE -ne 0){throw 'Final verify failed'}
 if((Get-FileHash -LiteralPath $sample).Hash -ne $sampleBefore){throw 'Unmanaged content changed'}
 [ordered]@{setup_old=$pd;setup_new=$nd;cut='precommit-old-exe-moved';killed_own_process=$true;restored=$prior;retry_installed=(Get-FileHash -LiteralPath $app).Hash;unmanaged_unchanged=$true;empty_path=$true} | ConvertTo-Json | Tee-Object -FilePath "$TestRoot\report.json"
}finally{$env:PATH=$oldPath}
