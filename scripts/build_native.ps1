# Rebuild root AgentFusion.exe using pure Go + MyGo (standalone build, zero Node).
[CmdletBinding()]
param(
    [string]$OutFile = ''
)
$ErrorActionPreference = 'Stop'
$root = Split-Path -Parent $PSScriptRoot
if (-not $OutFile) {
    $OutFile = Join-Path $root 'AgentFusion.exe'
}
$tmp = Join-Path $env:TEMP ('af-native-build-' + [guid]::NewGuid().ToString('N'))
New-Item -ItemType Directory -Force -Path $tmp | Out-Null
$oldFlags = $env:GOFLAGS
Push-Location $root
try {
    $env:GOFLAGS = '-tags=standalone'
    go -C native tool mygo build -platform windows/amd64 -skip-installer -o $tmp
    if ($LASTEXITCODE -ne 0) { throw 'MyGo 构建失败' }
    $built = Join-Path $tmp 'windows-amd64\AgentFusion.exe'
    $info = go version -m $built
    if ($LASTEXITCODE -ne 0 -or -not ($info -match 'tags=.*standalone')) {
        throw '构建产物缺少 standalone 标志'
    }
    $staging = "$OutFile.$([guid]::NewGuid().ToString('N')).tmp"
    Copy-Item -LiteralPath $built -Destination $staging -Force
    Move-Item -LiteralPath $staging -Destination $OutFile -Force
    Get-FileHash -LiteralPath $OutFile -Algorithm SHA256
} finally {
    $env:GOFLAGS = $oldFlags
    Pop-Location
    if (Test-Path -LiteralPath $tmp) {
        Remove-Item -LiteralPath $tmp -Recurse -Force -ErrorAction SilentlyContinue
    }
}
