# Exercise two genuine standalone builds; no registry, network or user data.
[CmdletBinding()]
param(
    [Parameter(Mandatory=$true)][string]$EarlierPortable,
    [Parameter(Mandatory=$true)][string]$NewPortable,
    [Parameter(Mandatory=$true)][string]$TestRoot,[switch]$DesktopSmoke
)
$ErrorActionPreference='Stop'
if ($TestRoot -notmatch '^[D-Z]:\\' -or (Test-Path -LiteralPath $TestRoot)) {throw 'A new isolated non-C path is required.'}
New-Item -ItemType Directory -Path $TestRoot | Out-Null
$older = Join-Path $TestRoot 'earlier'
$newer = Join-Path $TestRoot 'new'
& "$PSScriptRoot\build.ps1" -PortableDir $EarlierPortable -OutputDir $older
& "$PSScriptRoot\build.ps1" -PortableDir $NewPortable -OutputDir $newer
$setup1 = Join-Path $older 'AgentFusion-Go-setup.exe'
$setup2 = Join-Path $newer 'AgentFusion-Go-setup.exe'
$dir = Join-Path $TestRoot 'AgentFusion Go'
$exe = Join-Path $dir 'AgentFusion.exe'
$userdata = Join-Path $dir 'AgentFusion-GoData'
$sample = Join-Path $userdata 'retained.txt'
$unknown = Join-Path $dir 'keep.txt'
function Assert-InstallerResult([string]$Setup,[string]$Action,[string]$Location,[bool]$ExpectSuccess=$true) {
    & $Setup $Action -dir $Location 2>&1 | ForEach-Object { Write-Output "$_" }
    if (($LASTEXITCODE -eq 0) -ne $ExpectSuccess) {throw "Unexpected $Action status $LASTEXITCODE."}
}
function Get-SampleHash([string]$File) { (Get-FileHash -LiteralPath $File -Algorithm SHA256).Hash }
$firstHash=Get-SampleHash (Join-Path $EarlierPortable 'AgentFusion.exe')
$lastHash=Get-SampleHash (Join-Path $NewPortable 'AgentFusion.exe')
if ($firstHash -eq $lastHash) { throw 'The two builds must be distinct.' }
$smoke=(Resolve-Path -LiteralPath "$PSScriptRoot\..\..\native\cmd\agentfusion\testdata\phase2_window_smoke.py").Path
if($DesktopSmoke){$python=(Get-Command python -CommandType Application | Select-Object -First 1).Source}
& "$PSScriptRoot\audit.ps1" -PortableDir $NewPortable -Out "$TestRoot\runtime-inventory.json"
$oldPath=$env:PATH
try {
    $env:PATH=''
    Assert-InstallerResult $setup1 install $dir
    Assert-InstallerResult $setup1 verify $dir
    if ((Get-SampleHash $exe) -ne $firstHash) {throw 'First payload differs.'}
    if($DesktopSmoke){
        $guiProof=Join-Path $dir 'installer-fixture'
        New-Item -ItemType Directory -Path $guiProof | Out-Null
        $guiData=Join-Path $guiProof 'session-execution-window-installed'
        & $python $smoke $exe $guiProof $guiData go
        if($LASTEXITCODE -ne 0){throw 'First installed EXE failed its own isolated desktop startup'}
    }
    New-Item -ItemType Directory -Path $userdata | Out-Null
    [IO.File]::WriteAllText($sample,'synthetic session')
    [IO.File]::WriteAllText($unknown,'synthetic note')
    $sampleHash=Get-SampleHash $sample
    $unknownHash=Get-SampleHash $unknown
    Assert-InstallerResult $setup2 install $dir $false
    Assert-InstallerResult $setup2 uninstall $dir $false
    $alias=Join-Path $TestRoot 'alias'
    New-Item -ItemType Junction -Path $alias -Target $dir | Out-Null
    Assert-InstallerResult $setup2 upgrade $alias $false
    # A read share prevents renaming the third file after the first two
    # were moved. The installer must restore the entire preceding package.
    $held=[IO.File]::Open((Join-Path $dir 'LICENSE-THIRD-PARTY.txt'),'Open','Read','Read')
    try { Assert-InstallerResult $setup2 upgrade $dir $false } finally { $held.Dispose() }
    Assert-InstallerResult $setup1 verify $dir
    Assert-InstallerResult $setup2 upgrade $dir
    Assert-InstallerResult $setup2 verify $dir
    if ((Get-SampleHash $exe) -ne $lastHash) {throw 'Upgrade payload differs.'}
    if($DesktopSmoke){
        & $python $smoke $exe $guiProof $guiData reopen
        if($LASTEXITCODE -ne 0){throw 'Upgraded installed EXE failed to reopen the same database'}
        $before=@(Get-ChildItem -LiteralPath "$guiData\data" -File -Filter '*.db' | ForEach-Object {@($_.Name,(Get-SampleHash $_.FullName))})
        if($before.Count -lt 2){throw 'No application database to retain'}
    }
    Assert-InstallerResult $setup2 uninstall $dir
    if($DesktopSmoke){
        $after=@(Get-ChildItem -LiteralPath "$guiData\data" -File -Filter '*.db' | ForEach-Object {@($_.Name,(Get-SampleHash $_.FullName))})
        if(($before -join ';') -ne ($after -join ';')){throw 'Uninstall changed the actual application databases'}
    }
    foreach($name in 'AgentFusion.exe','LICENSE','LICENSE-THIRD-PARTY.txt','README.md','.agentfusion-go-install-v1.json','.agentfusion-go-install.pending'){
        if(Test-Path -LiteralPath (Join-Path $dir $name)){throw "Leftover file $name"}
    }
    if ((Get-SampleHash $sample) -ne $sampleHash -or (Get-SampleHash $unknown) -ne $unknownHash) { throw 'Data or unowned file changed.' }
    [ordered]@{earlier=$firstHash;upgraded=$lastHash;data_retained=$true;other_files_retained=$true;locked_file_rollback=$true;junction_refused=$true;empty_path=$true;real_installed_window=[bool]$DesktopSmoke;actual_database_retention=[bool]$DesktopSmoke} | ConvertTo-Json | Tee-Object -FilePath "$TestRoot\report.json"
} finally { $env:PATH=$oldPath }
