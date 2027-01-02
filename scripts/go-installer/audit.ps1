# Runtime audit of precisely one standalone portable; development trees are not payload.
[CmdletBinding()]
param([Parameter(Mandatory)][string]$PortableDir,[Parameter(Mandatory)][string]$Out)
$ErrorActionPreference='Stop'
$dir=(Resolve-Path -LiteralPath $PortableDir).Path
if ($Out -notmatch '^[D-Z]:[\\/]' -or (Test-Path -LiteralPath $Out)) {throw 'New D: proof output required.'}
$files=@(Get-ChildItem -Force -LiteralPath $dir)
$allowed=@('AgentFusion.exe','LICENSE','LICENSE-THIRD-PARTY.txt','README.md')
if ($files.Count -ne 4) {throw 'Extra or missing payload'}
foreach($f in $files){if ($f.PSIsContainer -or ($f.Attributes -band [IO.FileAttributes]::ReparsePoint) -or $f.Name -cnotin $allowed){throw 'Unapproved payload entry'}}
$exe=Join-Path $dir 'AgentFusion.exe'
$info=@(go version -m $exe)
if ($LASTEXITCODE -ne 0 -or -not ($info -match 'path\s+agentfusion/native/cmd/agentfusion$') -or -not ($info -match 'GOOS=windows') -or -not ($info -match 'GOARCH=amd64') -or -not ($info -match '\-tags=standalone')){throw 'Unexpected Go build metadata'}
$goModules=@($info | Where-Object {$_ -match '^\s+dep\s+'} | ForEach-Object {$_.Trim().Split("`t")[1]})
$sha=[ordered]@{}
foreach($f in $files){$sha[$f.Name]=(Get-FileHash -LiteralPath $f.FullName).Hash}
$doc=[ordered]@{os='windows';arch='amd64';build_tag='standalone';files=$sha;node_runtime_payload=$false;node_modules_payload=$false;go_modules=$goModules;scope='Static payload and Go build metadata; dynamic behavior is verified separately using the installed EXE.'}
$json=$doc|ConvertTo-Json -Depth 4
[IO.File]::WriteAllText($Out,$json,[Text.UTF8Encoding]::new($false))
Write-Output ('Validated '+$files.Count+' files; no Node runtime or JavaScript payload.')
